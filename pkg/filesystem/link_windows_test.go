//go:build windows

package filesystem

import (
	"aem/pkg/logger"
	"os"
	"path/filepath"
	"testing"
)

func TestCreateSymlinkReplacesWindowsJunction(t *testing.T) {
	root := t.TempDir()
	firstTarget := filepath.Join(root, "first")
	secondTarget := filepath.Join(root, "second")
	for _, target := range []string{firstTarget, secondTarget} {
		if err := os.Mkdir(target, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	link := filepath.Join(root, "current", "node")
	if err := os.MkdirAll(filepath.Dir(link), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := createWindowsJunction(link, firstTarget); err != nil {
		t.Fatalf("createWindowsJunction() error = %v", err)
	}

	fs := New(logger.New(false))
	if err := fs.CreateSymlink(link, secondTarget); err != nil {
		t.Fatalf("CreateSymlink() error = %v", err)
	}

	info, err := os.Stat(link)
	if err != nil {
		t.Fatal(err)
	}
	want, err := os.Stat(secondTarget)
	if err != nil {
		t.Fatal(err)
	}
	if !os.SameFile(info, want) {
		t.Fatalf("link %q does not target %q", link, secondTarget)
	}
}

func TestCreateWindowsJunctionWithCmdMetacharacters(t *testing.T) {
	root := filepath.Join(t.TempDir(), "R&D (x) ^%PATH%!")
	target := filepath.Join(root, "target")
	if err := os.MkdirAll(target, 0o755); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(root, "link")
	if err := createWindowsJunction(link, target); err != nil {
		t.Fatalf("createWindowsJunction() error = %v", err)
	}
	if err := os.WriteFile(filepath.Join(target, "marker"), []byte("ok"), 0o644); err != nil {
		t.Fatal(err)
	}
	if data, err := os.ReadFile(filepath.Join(link, "marker")); err != nil || string(data) != "ok" {
		t.Fatalf("junction does not resolve to target: %q, %v", data, err)
	}
	info, err := os.Lstat(link)
	if err != nil {
		t.Fatal(err)
	}
	if !isReplaceableLink(link, info) {
		t.Fatal("junction is not reported as a replaceable link")
	}
}
