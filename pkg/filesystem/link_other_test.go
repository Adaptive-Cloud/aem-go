//go:build !windows

package filesystem

import (
	"errors"
	"os"
	"path/filepath"
	"testing"

	"aem/pkg/logger"
)

func TestCreateSymlinkFailureKeepsPreviousLink(t *testing.T) {
	root := t.TempDir()
	fs := New(logger.New(false))
	first := filepath.Join(root, "first")
	second := filepath.Join(root, "second")
	for _, dir := range []string{first, second} {
		if err := os.Mkdir(dir, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	link := filepath.Join(root, "current", "java")
	if err := fs.CreateSymlink(link, first); err != nil {
		t.Fatal(err)
	}

	original := osSymlink
	t.Cleanup(func() { osSymlink = original })
	osSymlink = func(string, string) error { return errors.New("injected failure") }

	if err := fs.CreateSymlink(link, second); err == nil {
		t.Fatal("CreateSymlink() succeeded despite injected failure")
	}
	assertSameDir(t, link, first)
}
