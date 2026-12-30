// Package lock provides an exclusive, cross-process advisory lock on a file.
//
// aem uses it to serialise operations that mutate shared state (installing,
// activating or removing a runtime, running sdkmanager) when several aem
// processes share one AEM_HOME or Android SDK: two terminals, an IDE task
// next to a shell, or parallel CI steps.
//
// The lock is advisory: only code that calls Acquire on the same path is
// excluded. It is held through an open file, so the operating system drops
// it when the process exits, and a killed aem never leaves a path locked.
//
// A Lock is NOT re-entrant. Each Acquire opens its own file description, and
// both flock (unix) and LockFileEx (windows) make two descriptions of one
// file conflict even inside one process. A second Acquire of a path the
// calling process already holds therefore waits until the first Lock is
// released; doing that from the goroutine that holds the first Lock
// deadlocks (until the context is cancelled). Callers that nest locked
// operations must take the lock once at the outer entry point, or use
// distinct paths acquired in a fixed order. The flip side is that separate
// goroutines (or separate service instances) in one process are serialised
// exactly like separate processes.
//
// On platforms without flock or LockFileEx locking is a no-op.
package lock

import (
	"context"
	"os"
	"path/filepath"
	"time"

	"aem/pkg/errors"
	"aem/pkg/process"
)

// Backoff bounds for polling a lock held by someone else. Polling instead of
// a blocking lock call keeps a waiting aem responsive to Ctrl-C.
const (
	minPollInterval = 50 * time.Millisecond
	maxPollInterval = 500 * time.Millisecond
)

// Lock is an exclusive lock held on a file. The zero value and a nil *Lock
// are valid, released locks.
type Lock struct {
	file *os.File
	path string
}

// Acquire takes an exclusive lock on the file at path, creating the file
// (mode 0666 less the umask; see lockFileMode) and its parent directories if
// needed. An existing file this user may only read is locked through a
// read-only handle (see openLockFile). When another holder has
// the lock, onWait (if non-nil) is called once and Acquire then polls until
// the lock is free or process.Context() is cancelled; cancellation returns a
// FILESYSTEM_ERROR whose cause is the context error. See the package
// documentation: the lock is not re-entrant.
func Acquire(path string, onWait func()) (*Lock, error) {
	return AcquireContext(process.Context(), path, onWait)
}

// AcquireContext is Acquire with an explicit context instead of
// process.Context().
func AcquireContext(ctx context.Context, path string, onWait func()) (*Lock, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if err := ctx.Err(); err != nil {
		return nil, errors.NewFileSystemError("interrupted before acquiring lock "+path, err)
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return nil, errors.NewFileSystemError("failed to create lock directory for "+path, err)
	}
	file, err := openLockFile(path)
	if err != nil {
		return nil, errors.NewFileSystemError("failed to open lock file "+path, err)
	}

	locked, err := tryLock(file)
	if err == nil && !locked {
		if onWait != nil {
			onWait()
		}
		locked, err = poll(ctx, file, path)
	}
	if err != nil || !locked {
		_ = file.Close()
		if aemErr, ok := err.(*errors.AEMError); ok {
			return nil, aemErr
		}
		return nil, errors.NewFileSystemError("failed to lock "+path, err)
	}
	return &Lock{file: file, path: path}, nil
}

// openFile is os.OpenFile, replaceable by tests.
var openFile = os.OpenFile

// lockFileMode is the mode a new lock file is created with, before the
// umask. It leaves group and other write to the umask so that on a shared
// directory (a group-writable Android SDK or AEM_HOME, umask 002) every
// member of the group can open the file the first of them created.
const lockFileMode os.FileMode = 0o666

// openLockFile opens path for locking, creating it if needed. When the file
// cannot be opened read-write (it was created by another user without group
// write, or it is on a read-only file system) but it exists, it is opened
// read-only instead: flock and LockFileEx lock read-only handles just as
// well, and the lock never writes to the file. The read-write error is
// returned when the read-only open fails too.
func openLockFile(path string) (*os.File, error) {
	file, err := openFile(path, os.O_RDWR|os.O_CREATE, lockFileMode)
	if err == nil {
		return file, nil
	}
	if readOnly, roErr := openFile(path, os.O_RDONLY, 0); roErr == nil {
		return readOnly, nil
	}
	return nil, err
}

// poll retries tryLock with a growing interval until it succeeds, fails, or
// ctx is done.
func poll(ctx context.Context, file *os.File, path string) (bool, error) {
	interval := minPollInterval
	timer := time.NewTimer(interval)
	defer timer.Stop()
	for {
		select {
		case <-ctx.Done():
			return false, errors.NewFileSystemError("interrupted while waiting for lock "+path, ctx.Err())
		case <-timer.C:
		}
		locked, err := tryLock(file)
		if err != nil || locked {
			return locked, err
		}
		if interval *= 2; interval > maxPollInterval {
			interval = maxPollInterval
		}
		timer.Reset(interval)
	}
}

// Path returns the lock file path, or "" for a nil Lock.
func (l *Lock) Path() string {
	if l == nil {
		return ""
	}
	return l.path
}

// Release unlocks and closes the lock file. It is safe to call more than once
// and on a nil Lock. The file itself is kept: removing it would let a waiting
// process lock an unlinked inode while a new process locks a fresh file at
// the same path.
func (l *Lock) Release() {
	if l == nil || l.file == nil {
		return
	}
	_ = unlock(l.file)
	_ = l.file.Close()
	l.file = nil
}
