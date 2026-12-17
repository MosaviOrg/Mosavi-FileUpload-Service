package log_test

import (
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"path/filepath"
	"strings"
	"testing"

	"github.com/MosaviOrg/Mosavi-FileUpload-Service/internal/pkg/log"
)

// These identifiers (variables / fields / method names, case-insensitive) must not appear directly in the arguments of log calls.
// s3Key / fileName must be wrapped by log.RedactKey; the others (connection strings, passwords, credentials, response headers) must not be output in any form.
var forbiddenIdents = map[string]bool{
	"s3key": true, "filename": true,
	"dsn": true, "password": true, "passwd": true, "secret": true, "token": true,
	"apikey": true, "accesskey": true, "secretkey": true, "headers": true,
}

// Identifiers that are allowed once wrapped by RedactKey or KeyTag (both one-way).
var redactable = map[string]bool{"s3key": true, "filename": true}

// redactors are the log package functions whose result may be logged for a redactable identifier.
var redactors = map[string]bool{"RedactKey": true, "KeyTag": true}

func isLogCall(call *ast.CallExpr) bool {
	sel, ok := call.Fun.(*ast.SelectorExpr)
	if !ok {
		return false
	}
	x, ok := sel.X.(*ast.Ident)
	if !ok {
		return false
	}
	if redactors[sel.Sel.Name] {
		return false
	}
	return x.Name == "log" || x.Name == "logger" || x.Name == "zapLogger" || x.Name == "zap"
}

func isRedactCall(n ast.Node) bool {
	call, ok := n.(*ast.CallExpr)
	if !ok {
		return false
	}
	sel, ok := call.Fun.(*ast.SelectorExpr)
	return ok && redactors[sel.Sel.Name]
}

// scan returns the offending identifiers in arg; redactable identifiers inside RedactKey(...) are allowed.
func scan(n ast.Node, inRedact bool, out *[]string) {
	if n == nil {
		return
	}
	if isRedactCall(n) {
		inRedact = true
	}
	switch v := n.(type) {
	case *ast.Ident:
		l := strings.ToLower(v.Name)
		if forbiddenIdents[l] && !(inRedact && redactable[l]) {
			*out = append(*out, v.Name)
		}
	case *ast.SelectorExpr:
		l := strings.ToLower(v.Sel.Name)
		if forbiddenIdents[l] && !(inRedact && redactable[l]) {
			*out = append(*out, v.Sel.Name)
		}
		scan(v.X, inRedact, out)
		return
	}
	ast.Inspect(n, func(c ast.Node) bool {
		if c == n || c == nil {
			return true
		}
		scan(c, inRedact, out)
		return false
	})
}

func TestNoSecretsInLogCalls(t *testing.T) {
	root := filepath.Join("..", "..", "..")
	fset := token.NewFileSet()
	err := filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			if d.Name() == "ent" || d.Name() == ".git" {
				return fs.SkipDir
			}
			return nil
		}
		if !strings.HasSuffix(p, ".go") || strings.HasSuffix(p, "_test.go") {
			return nil
		}
		f, err := parser.ParseFile(fset, p, nil, 0)
		if err != nil {
			return err
		}
		ast.Inspect(f, func(n ast.Node) bool {
			call, ok := n.(*ast.CallExpr)
			if !ok || !isLogCall(call) {
				return true
			}
			var bad []string
			for _, a := range call.Args {
				scan(a, false, &bad)
			}
			if len(bad) > 0 {
				t.Errorf("%s: log arguments contain a sensitive identifier %v (use log.RedactKey for s3Key / file names; the others must not be output)", fset.Position(call.Pos()), bad)
			}
			return true
		})
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}

func TestRedactKey(t *testing.T) {
	cases := map[string]string{
		"files/very-private-abc123.pdf": "*.pdf",
		"noext":                         "*",
		"a.b/c":                         "*",
		"x.":                            "*",
		"":                              "*",
	}
	for in, want := range cases {
		got := log.RedactKey(in)
		if got != want {
			t.Errorf("RedactKey(%q)=%q want %q", in, got, want)
		}
		if strings.Contains(got, "private") || strings.Contains(got, "abc123") {
			t.Errorf("leak: %q", got)
		}
	}
}
