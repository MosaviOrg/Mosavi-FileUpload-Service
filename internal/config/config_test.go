package config

import (
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/spf13/viper"
)

// testSigningKey is a random key generated for each test run (no key-shaped literal in the source).
var testSigningKey = randomHex(32)

func randomHex(n int) string {
	b := make([]byte, n)
	if _, err := rand.Read(b); err != nil {
		panic(err)
	}
	return hex.EncodeToString(b)
}

func TestValidateSigningKey(t *testing.T) {
	if err := ValidateSigningKey(testSigningKey); err != nil {
		t.Fatalf("valid key refused: %v", err)
	}

	if err := ValidateSigningKey(strings.Repeat("k", MinSigningKeyLength)); err != nil {
		t.Fatalf("key of the minimum length refused: %v", err)
	}

	for _, bad := range []string{
		"",
		"   ",
		"<your-signing-key>", // the sample placeholder
		"<signing-key>",      // the self-hosting guide placeholder
		"<" + testSigningKey,
		testSigningKey + ">",
		"test-signing-key",
		strings.Repeat("k", MinSigningKeyLength-1),
	} {
		err := ValidateSigningKey(bad)
		if err == nil {
			t.Fatalf("key %q accepted", bad)
		}

		if strings.TrimSpace(bad) != "" && strings.Contains(err.Error(), strings.TrimSpace(bad)) {
			t.Fatalf("error contains the key: %v", err)
		}
	}
}

// NewEnv refuses to start with the sample placeholder and accepts a generated key.
func TestNewEnvValidatesSigningKey(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "env.toml")

	// Start-up failures end the process with one FATAL line; here they panic so that the test can observe them.
	origFatalf := fatalf
	fatalf = func(template string, args ...interface{}) { panic(fmt.Sprintf(template, args...)) }

	t.Cleanup(func() {
		fatalf = origFatalf
		viper.Reset()
		viper.SetConfigName("env")
		viper.SetConfigType("toml")
		viper.AddConfigPath(".")
		EnvConfig = Env{}
	})

	load := func(key string) (env Env, panicked bool) {
		t.Helper()

		if err := os.WriteFile(path, []byte("[Basic]\nSigningKey = \""+key+"\"\n"), 0o600); err != nil {
			t.Fatal(err)
		}

		viper.Reset()
		viper.SetConfigFile(path)

		EnvConfig = Env{}

		defer func() {
			if recover() != nil {
				panicked = true
			}
		}()

		return NewEnv(), false
	}

	if _, panicked := load("<your-signing-key>"); !panicked {
		t.Fatal("start-up with the placeholder signing key must fail")
	}

	if _, panicked := load(""); !panicked {
		t.Fatal("start-up with an empty signing key must fail")
	}

	env, panicked := load(testSigningKey)
	if panicked || env.Basic.SigningKey != testSigningKey {
		t.Fatalf("generated key refused: panicked=%v", panicked)
	}
}

// The sample configuration listens on loopback only: the service trusts the Pubkey header, so only the gateway may
// reach it.
func TestSampleConfigListensOnLoopback(t *testing.T) {
	v := viper.New()
	v.SetConfigFile("../../env.example.toml")

	if err := v.ReadInConfig(); err != nil {
		t.Fatal(err)
	}

	addr := v.GetString("Basic.HttpAddress")

	host, _, err := net.SplitHostPort(addr)
	if err != nil {
		t.Fatalf("Basic.HttpAddress %q: %v", addr, err)
	}

	if ip := net.ParseIP(host); ip == nil || !ip.IsLoopback() {
		t.Fatalf("sample Basic.HttpAddress = %q, want a loopback address", addr)
	}

	// The sample signing key is a placeholder that start-up refuses
	if ValidateSigningKey(v.GetString("Basic.SigningKey")) == nil {
		t.Fatal("the sample signing key must not be usable as is")
	}

	// Cross-user deduplication lets the first uploader of a file decide what others receive: off in the sample
	if !v.IsSet("PresignedUpload.CrossUserDedup") || v.GetBool("PresignedUpload.CrossUserDedup") {
		t.Fatal("the sample must list PresignedUpload.CrossUserDedup = false")
	}
}

func TestLogSettings(t *testing.T) {
	t.Setenv("LOG_LEVEL", "")
	b := Basic{Env: "release"}
	if level, format := b.LogSettings(); level != "info" || format != "json" {
		t.Errorf("defaults = %q, %q; want info, json", level, format)
	}
	b = Basic{Env: "debug", LogLevel: "warn"}
	if level, format := b.LogSettings(); level != "warn" || format != "console" {
		t.Errorf("config = %q, %q; want warn, console", level, format)
	}
	t.Setenv("LOG_LEVEL", "debug")
	if level, _ := b.LogSettings(); level != "debug" {
		t.Errorf("LOG_LEVEL must override Basic.LogLevel, got %q", level)
	}
}
