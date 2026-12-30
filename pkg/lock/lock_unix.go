//go:build darwin || dragonfly || freebsd || linux || netbsd || openbsd

package lock

import (
	"os"

	"golang.org/x/sys/unix"
)

// tryLock takes an exclusive flock on file without blocking. It returns
// false, nil when another open file description holds the lock.
func tryLock(file *os.File) (bool, error) {
	for {
		err := unix.Flock(int(file.Fd()), unix.LOCK_EX|unix.LOCK_NB)
		switch err {
		case nil:
			return true, nil
		case unix.EINTR:
			continue
		case unix.EWOULDBLOCK:
			return false, nil
		default:
			return false, err
		}
	}
}

func unlock(file *os.File) error {
	return unix.Flock(int(file.Fd()), unix.LOCK_UN)
}
