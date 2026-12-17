package encrypt

import (
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"strings"
	"testing"
)

// No hard-coded key material in this package: package-level variables and
// constants must not be initialised as []byte from a string literal
// (for example var Key = []byte("...")).
func TestNoHardcodedKeyMaterial(t *testing.T) {
	entries, err := os.ReadDir(".")
	if err != nil {
		t.Fatal(err)
	}

	fset := token.NewFileSet()

	for _, e := range entries {
		name := e.Name()
		if e.IsDir() || !strings.HasSuffix(name, ".go") || strings.HasSuffix(name, "_test.go") {
			continue
		}

		f, err := parser.ParseFile(fset, name, nil, 0)
		if err != nil {
			t.Fatal(err)
		}

		for _, decl := range f.Decls {
			gen, ok := decl.(*ast.GenDecl)
			if !ok || (gen.Tok != token.VAR && gen.Tok != token.CONST) {
				continue
			}

			for _, spec := range gen.Specs {
				vs, ok := spec.(*ast.ValueSpec)
				if !ok {
					continue
				}

				for _, v := range vs.Values {
					if isByteSliceFromStringLiteral(v) {
						t.Errorf("%s: package-level %s initialised from a string literal (hard-coded key material?)", fset.Position(v.Pos()), vs.Names[0].Name)
					}
				}
			}
		}
	}
}

func isByteSliceFromStringLiteral(e ast.Expr) bool {
	call, ok := e.(*ast.CallExpr)
	if !ok || len(call.Args) != 1 {
		return false
	}

	arr, ok := call.Fun.(*ast.ArrayType)
	if !ok || arr.Len != nil {
		return false
	}

	if ident, ok := arr.Elt.(*ast.Ident); !ok || ident.Name != "byte" {
		return false
	}

	lit, ok := call.Args[0].(*ast.BasicLit)

	return ok && lit.Kind == token.STRING
}
