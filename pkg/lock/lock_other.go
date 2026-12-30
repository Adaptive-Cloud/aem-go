//go:build !(darwin || dragonfly || freebsd || linux || netbsd || openbsd || windows)

package lock

import "os"

// tryLock is a no-op on platforms without flock or LockFileEx; callers there
// rely on their own rename semantics alone.
func tryLock(file *os.File) (bool, error) { return true, nil }

func unlock(file *os.File) error { return nil }
