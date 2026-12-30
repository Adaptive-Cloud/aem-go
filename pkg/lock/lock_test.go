package lock

import (
	"bufio"
	"context"
	stderrors "errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"aem/pkg/errors"
)

// helperEnv makes the test binary act as a lock holder instead of running the
// tests: it acquires the path in the variable, prints "locked", and releases
// when its stdin is closed (or simply exits when killed).
const helperEnv = "AEM_LOCK_TEST_HELPER_PATH"

func TestMain(m *testing.M) {
	if path := os.Getenv(helperEnv); path != "" {
		os.Exit(runHelper(path))
	}
	os.Exit(m.Run())
}

func runHelper(path string) int {
	l, err := Acquire(path, nil)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	fmt.Println("locked")
	_, _ = io.Copy(io.Discard, os.Stdin)
	l.Release()
	return 0
}

func skipWithoutLocking(t *testing.T) {
	t.Helper()
	switch runtime.GOOS {
	case "darwin", "dragonfly", "freebsd", "linux", "netbsd", "openbsd", "windows":
	default:
		t.Skipf("file locking is a no-op on %s", runtime.GOOS)
	}
}

func mustAcquire(t *testing.T, path string) *Lock {
	t.Helper()
	l, err := Acquire(path, func() { t.Errorf("Acquire(%s) waited for a free lock", path) })
	if err != nil {
		t.Fatal(err)
	}
	return l
}

func TestAcquireCreatesParentsAndKeepsFile(t *testing.T) {
	path := filepath.Join(t.TempDir(), "a", "b", "x.lock")
	l := mustAcquire(t, path)
	if l.Path() != path {
		t.Errorf("Path() = %q, want %q", l.Path(), path)
	}
	l.Release()
	if _, err := os.Stat(path); err != nil {
		t.Errorf("lock file removed on release: %v", err)
	}
	// The path can be locked again after release.
	mustAcquire(t, path).Release()
}

func TestAcquireWaitsForHolder(t *testing.T) {
	skipWithoutLocking(t)
	path := filepath.Join(t.TempDir(), "x.lock")
	first := mustAcquire(t, path)

	var waits atomic.Int32
	waited := make(chan struct{})
	acquired := make(chan *Lock, 1)
	go func() {
		second, err := Acquire(path, func() {
			if waits.Add(1) == 1 {
				close(waited)
			}
		})
		if err != nil {
			t.Error(err)
		}
		acquired <- second
	}()

	select {
	case <-waited:
	case <-time.After(5 * time.Second):
		t.Fatal("second Acquire did not report waiting")
	}
	select {
	case <-acquired:
		t.Fatal("second Acquire succeeded while the lock was held")
	case <-time.After(300 * time.Millisecond):
	}
	first.Release()
	select {
	case second := <-acquired:
		second.Release()
	case <-time.After(5 * time.Second):
		t.Fatal("second Acquire did not succeed after release")
	}
	if got := waits.Load(); got != 1 {
		t.Errorf("onWait called %d times, want 1", got)
	}
}

func TestAcquireCancelledWhileWaiting(t *testing.T) {
	skipWithoutLocking(t)
	path := filepath.Join(t.TempDir(), "x.lock")
	holder := mustAcquire(t, path)
	defer holder.Release()

	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() {
		l, err := AcquireContext(ctx, path, cancel)
		l.Release()
		done <- err
	}()
	select {
	case err := <-done:
		if !stderrors.Is(causeOf(err), context.Canceled) {
			t.Fatalf("AcquireContext() error = %v, want a context.Canceled cause", err)
		}
		var aemErr *errors.AEMError
		if !stderrors.As(err, &aemErr) || aemErr.Type != "FILESYSTEM_ERROR" {
			t.Errorf("AcquireContext() error = %#v, want a FILESYSTEM_ERROR", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("AcquireContext did not return promptly after cancellation")
	}
}

func TestAcquireAlreadyCancelled(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	path := filepath.Join(t.TempDir(), "x.lock")
	if _, err := AcquireContext(ctx, path, nil); !stderrors.Is(causeOf(err), context.Canceled) {
		t.Fatalf("AcquireContext() error = %v, want a context.Canceled cause", err)
	}
}

func causeOf(err error) error {
	var aemErr *errors.AEMError
	if stderrors.As(err, &aemErr) {
		return aemErr.Cause
	}
	return err
}

func TestDifferentPathsDoNotBlock(t *testing.T) {
	dir := t.TempDir()
	a := mustAcquire(t, filepath.Join(dir, "node.lock"))
	defer a.Release()
	b := mustAcquire(t, filepath.Join(dir, "java.lock"))
	defer b.Release()
}

func TestReleaseIsIdempotentAndNilSafe(t *testing.T) {
	l := mustAcquire(t, filepath.Join(t.TempDir(), "x.lock"))
	l.Release()
	l.Release()
	var nilLock *Lock
	nilLock.Release()
	if nilLock.Path() != "" {
		t.Error("nil Lock has a path")
	}
	(&Lock{}).Release()
}

// startHolder runs the test binary as a separate process that holds path.
// Closing the returned stdin makes it release and exit.
func startHolder(t *testing.T, path string) (*exec.Cmd, io.WriteCloser) {
	t.Helper()
	cmd := exec.Command(os.Args[0], "-test.run=^$")
	cmd.Env = append(os.Environ(), helperEnv+"="+path)
	cmd.Stderr = os.Stderr
	stdin, err := cmd.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_ = stdin.Close()
		_ = cmd.Process.Kill()
		_ = cmd.Wait()
	})
	line, err := bufio.NewReader(stdout).ReadString('\n')
	if err != nil || strings.TrimSpace(line) != "locked" {
		t.Fatalf("helper did not acquire the lock: %q, %v", line, err)
	}
	return cmd, stdin
}

func TestAcquireAcrossProcesses(t *testing.T) {
	skipWithoutLocking(t)
	path := filepath.Join(t.TempDir(), "x.lock")
	cmd, stdin := startHolder(t, path)

	waited := make(chan struct{})
	acquired := make(chan *Lock, 1)
	go func() {
		l, err := Acquire(path, func() { close(waited) })
		if err != nil {
			t.Error(err)
		}
		acquired <- l
	}()
	select {
	case <-waited:
	case <-time.After(5 * time.Second):
		t.Fatal("Acquire did not wait for the other process")
	}
	select {
	case <-acquired:
		t.Fatal("Acquire succeeded while another process held the lock")
	case <-time.After(300 * time.Millisecond):
	}

	_ = stdin.Close()
	if err := cmd.Wait(); err != nil {
		t.Fatalf("helper exited with %v", err)
	}
	select {
	case l := <-acquired:
		l.Release()
	case <-time.After(5 * time.Second):
		t.Fatal("Acquire did not succeed after the other process released")
	}
}

func TestKilledHolderReleasesLock(t *testing.T) {
	skipWithoutLocking(t)
	path := filepath.Join(t.TempDir(), "x.lock")
	cmd, _ := startHolder(t, path)
	if err := cmd.Process.Kill(); err != nil {
		t.Fatal(err)
	}
	_ = cmd.Wait()

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	l, err := AcquireContext(ctx, path, nil)
	if err != nil {
		t.Fatalf("lock still held after its holder was killed: %v", err)
	}
	l.Release()
}

// denyReadWrite makes read-write opens fail with a permission error, the way
// they do for a lock file another user created without group write.
func denyReadWrite(t *testing.T) {
	t.Helper()
	t.Cleanup(func() { openFile = os.OpenFile })
	openFile = func(name string, flag int, perm os.FileMode) (*os.File, error) {
		if flag&(os.O_RDWR|os.O_WRONLY) != 0 {
			return nil, &os.PathError{Op: "open", Path: name, Err: os.ErrPermission}
		}
		return os.OpenFile(name, flag, perm)
	}
}

// An existing lock file the user may only read is still locked, through a
// read-only handle, and that lock still excludes other holders.
func TestAcquireFallsBackToReadOnlyHandle(t *testing.T) {
	path := filepath.Join(t.TempDir(), "x.lock")
	if err := os.WriteFile(path, nil, 0o644); err != nil {
		t.Fatal(err)
	}
	denyReadWrite(t)
	first := mustAcquire(t, path)
	defer first.Release()

	if skipsLocking() {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 300*time.Millisecond)
	defer cancel()
	waited := false
	second, err := AcquireContext(ctx, path, func() { waited = true })
	if err == nil {
		second.Release()
		t.Fatal("a second read-only Acquire succeeded while the first held the lock")
	}
	if !waited {
		t.Error("the second Acquire did not wait for the read-only holder")
	}
}

// With no file to fall back to, the read-write error is reported.
func TestAcquireReportsReadWriteErrorWhenFileMissing(t *testing.T) {
	path := filepath.Join(t.TempDir(), "x.lock")
	denyReadWrite(t)
	_, err := Acquire(path, nil)
	if !stderrors.Is(causeOf(err), os.ErrPermission) {
		t.Fatalf("Acquire() error = %v, want a permission error cause", err)
	}
}

func skipsLocking() bool {
	switch runtime.GOOS {
	case "darwin", "dragonfly", "freebsd", "linux", "netbsd", "openbsd", "windows":
		return false
	}
	return true
}
