package node

import (
	"aem/pkg/lock"
	"aem/pkg/logger"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"
)

func TestLockPathIsBelowAEMHome(t *testing.T) {
	service, _, home := newTestService(t, nil, linuxX64)
	if got, want := service.lockPath(), filepath.Join(home, "locks", "node.lock"); got != want {
		t.Fatalf("lockPath() = %q, want %q", got, want)
	}
}

// Two aem processes (separate services, separate lock file descriptions)
// installing the same version are serialised: the second waits, then finds
// the first's install and does not download again.
func TestConcurrentInstallsDownloadOnce(t *testing.T) {
	dist := newFakeDist(t, "v20.19.4")
	service, installDir, home := newTestService(t, dist, linuxX64)
	other := newService(logger.New(false), installDir, service.distURL, linuxX64)

	// Start both while a third holder has the lock, so they really contend.
	held := holdLock(t, service)
	var wg sync.WaitGroup
	results := make([]string, 2)
	errs := make([]error, 2)
	for i, s := range []*Service{service, other} {
		wg.Add(1)
		go func(i int, s *Service) {
			defer wg.Done()
			results[i], errs[i] = s.Install("20")
		}(i, s)
	}
	time.Sleep(200 * time.Millisecond)
	if got := dist.downloadCount("v20.19.4"); got != 0 {
		t.Fatalf("downloaded %d times while the lock was held", got)
	}
	held.Release()
	wg.Wait()
	for i, err := range errs {
		if err != nil {
			t.Fatalf("Install #%d error = %v", i, err)
		}
		if results[i] != "20.19.4" {
			t.Errorf("Install #%d = %q, want 20.19.4", i, results[i])
		}
	}
	if got := dist.downloadCount("v20.19.4"); got != 1 {
		t.Errorf("archive downloaded %d times, want 1", got)
	}
	if _, err := os.Stat(service.lockPath()); err != nil {
		t.Errorf("lock file missing: %v", err)
	}
	assertTmpEmpty(t, home)
}

// holdLock takes the Node.js lock the way another aem process would.
func holdLock(t *testing.T, s *Service) *lock.Lock {
	t.Helper()
	held, err := lock.Acquire(s.lockPath(), nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(held.Release)
	return held
}

// waitBlocked runs op and checks that it does not finish until release is
// called, then that it finishes.
func waitBlocked(t *testing.T, name string, release func(), op func() error) {
	t.Helper()
	done := make(chan error, 1)
	go func() { done <- op() }()
	select {
	case err := <-done:
		t.Fatalf("%s returned while another holder had the lock: %v", name, err)
	case <-time.After(300 * time.Millisecond):
	}
	release()
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("%s error = %v", name, err)
		}
	case <-time.After(5 * time.Second):
		t.Fatalf("%s did not finish after the lock was released", name)
	}
}

func TestUninstallWaitsForLock(t *testing.T) {
	service, installDir, _ := newTestService(t, nil, linuxX64)
	mkInstalled(t, installDir, "v18.20.0")
	held := holdLock(t, service)

	waitBlocked(t, "Uninstall", held.Release, func() error { return service.Uninstall("18.20.0") })
	if dirs := installedDirs(t, installDir); len(dirs) != 0 {
		t.Errorf("installed after Uninstall = %v, want none", dirs)
	}
}

func TestUseWaitsForLock(t *testing.T) {
	service, installDir, home := newTestService(t, nil, linuxX64)
	mkInstalled(t, installDir, "v18.20.0")
	held := holdLock(t, service)
	link := filepath.Join(home, "current", "node")

	waitBlocked(t, "Use", held.Release, func() error { return service.Use("18", link) })
	if got, err := service.CurrentAt(link); err != nil || got != "18.20.0" {
		t.Errorf("CurrentAt() = %q, %v; want 18.20.0", got, err)
	}
}

// Read-only operations never wait for the lock.
func TestReadOnlyOperationsDoNotLock(t *testing.T) {
	service, installDir, _ := newTestService(t, nil, linuxX64)
	mkInstalled(t, installDir, "v18.20.0")
	holdLock(t, service)

	done := make(chan struct{})
	go func() {
		defer close(done)
		if _, err := service.ResolveInstalled("18"); err != nil {
			t.Error(err)
		}
		if _, err := service.ResolveUninstall("18"); err != nil {
			t.Error(err)
		}
		if _, err := service.List(); err != nil {
			t.Error(err)
		}
		if _, err := service.CurrentAt(""); err != nil {
			t.Error(err)
		}
	}()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("a read-only operation waited for the lock")
	}
}

// InstallAndUse installs and links under one hold of the lock: it waits for
// another holder, then downloads and links without releasing in between.
func TestInstallAndUseWaitsForLockAndLinks(t *testing.T) {
	dist := newFakeDist(t, "v20.19.4")
	service, _, home := newTestService(t, dist, linuxX64)
	held := holdLock(t, service)
	link := filepath.Join(home, "current", "node")

	var version string
	waitBlocked(t, "InstallAndUse", held.Release, func() (err error) {
		version, err = service.InstallAndUse("20", link)
		return err
	})
	if version != "20.19.4" {
		t.Errorf("InstallAndUse() = %q, want 20.19.4", version)
	}
	if got, err := service.CurrentAt(link); err != nil || got != "20.19.4" {
		t.Errorf("CurrentAt() = %q, %v; want 20.19.4", got, err)
	}
	if got := dist.downloadCount("v20.19.4"); got != 1 {
		t.Errorf("archive downloaded %d times, want 1", got)
	}
}

// An empty symlink path is rejected before the lock is taken or anything is
// installed.
func TestInstallAndUseRejectsEmptySymlinkWithoutLocking(t *testing.T) {
	service, _, _ := newTestService(t, nil, linuxX64)
	holdLock(t, service)
	done := make(chan error, 1)
	go func() {
		_, err := service.InstallAndUse("20", "")
		done <- err
	}()
	select {
	case err := <-done:
		if err == nil {
			t.Fatal("InstallAndUse accepted an empty symlink path")
		}
	case <-time.After(5 * time.Second):
		t.Fatal("InstallAndUse waited for the lock with an empty symlink path")
	}
}
