//go:build windows

package setup

import (
	"aem/internal/config"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// TestRunHooksPreservesQuotesOnWindows checks that a hook with a quoted path
// reaches cmd.exe unchanged instead of with backslash-escaped quotes.
func TestRunHooksPreservesQuotesOnWindows(t *testing.T) {
	dir := t.TempDir()
	if err := os.MkdirAll(filepath.Join(dir, "sub dir"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "sub dir", "in.txt"), []byte("quoted-ok"), 0o644); err != nil {
		t.Fatal(err)
	}

	hooks := config.StringList{`type "sub dir\in.txt" > "out file.txt"`}
	if err := runHooks(hooks, dir, "postSetup", os.Environ()); err != nil {
		t.Fatalf("runHooks() error = %v", err)
	}
	data, err := os.ReadFile(filepath.Join(dir, "out file.txt"))
	if err != nil {
		t.Fatal(err)
	}
	if got := strings.TrimSpace(string(data)); got != "quoted-ok" {
		t.Fatalf("hook output = %q, want %q", got, "quoted-ok")
	}
}
