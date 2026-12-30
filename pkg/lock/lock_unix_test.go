//go:build darwin || dragonfly || freebsd || linux || netbsd || openbsd

package lock

import (
	"os"
	"path/filepath"
	"testing"

	"golang.org/x/sys/unix"
)

// A new lock file leaves group write to the umask, so on a group-shared SDK
// (umask 002) other members of the group can open it read-write.
func TestAcquireCreatesFileWithUmaskMode(t *testing.T) {
	old := unix.Umask(0o002)
	defer unix.Umask(old)

	path := filepath.Join(t.TempDir(), "x.lock")
	mustAcquire(t, path).Release()
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if got := info.Mode().Perm(); got != 0o664 {
		t.Errorf("lock file mode = %o, want 664", got)
	}
}

// The real-permission version of TestAcquireFallsBackToReadOnlyHandle: a
// lock file this user cannot write is still lockable.
func TestAcquireReadOnlyLockFile(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root bypasses file permissions")
	}
	path := filepath.Join(t.TempDir(), "x.lock")
	if err := os.WriteFile(path, nil, 0o444); err != nil {
		t.Fatal(err)
	}
	mustAcquire(t, path).Release()
}
