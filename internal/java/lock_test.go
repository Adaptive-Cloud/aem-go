package java

import (
	"aem/internal/platform"
	"aem/pkg/lock"
	"aem/pkg/logger"
	"net/url"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"
)

var linuxAMD64 = platform.Info{OS: "linux", Arch: "amd64"}

func TestLockPathIsBelowAEMHome(t *testing.T) {
	aemHome, installDir := installEnv(t)
	service := newTestService(t, installDir, linuxAMD64)
	if got, want := service.lockPath(), filepath.Join(aemHome, "locks", "java.lock"); got != want {
		t.Fatalf("lockPath() = %q, want %q", got, want)
	}
}

// Two aem processes (separate services, separate lock file descriptions)
// installing the same JDK are serialised: the second waits, then finds the
// first's install and does not download again.
func TestConcurrentInstallsDownloadOnce(t *testing.T) {
	aemHome, installDir := installEnv(t)
	archive := jdkTarGz(t, "zulu/bin/java", []byte("java"))
	var fake *fakeAzul
	fake = newFakeAzul(t, func(url.Values) []map[string]any {
		return []map[string]any{fake.pkg("jdk.tar.gz", []int{17, 0, 12}, sha256Hex(archive), nil)}
	})
	fake.files["jdk.tar.gz"] = archive
	apiURL := fake.server.URL + "/packages/"
	services := []*Service{
		newService(logger.New(false), installDir, apiURL, linuxAMD64),
		newService(logger.New(false), installDir, apiURL, linuxAMD64),
	}

	// Start both while a third holder has the lock, so they really contend.
	held := holdLock(t, services[0])
	var wg sync.WaitGroup
	results := make([]string, 2)
	errs := make([]error, 2)
	for i, s := range services {
		wg.Add(1)
		go func(i int, s *Service) {
			defer wg.Done()
			results[i], errs[i] = s.Install("17")
		}(i, s)
	}
	time.Sleep(200 * time.Millisecond)
	if got := fake.downloadCount("jdk.tar.gz"); got != 0 {
		t.Fatalf("downloaded %d times while the lock was held", got)
	}
	held.Release()
	wg.Wait()
	for i, err := range errs {
		if err != nil {
			t.Fatalf("Install #%d error = %v", i, err)
		}
		if results[i] != "v17.0.12" {
			t.Errorf("Install #%d = %q, want v17.0.12", i, results[i])
		}
	}
	if got := fake.downloadCount("jdk.tar.gz"); got != 1 {
		t.Errorf("archive downloaded %d times, want 1", got)
	}
	if _, err := os.Stat(services[0].lockPath()); err != nil {
		t.Errorf("lock file missing: %v", err)
	}
	assertNoStaging(t, aemHome)
}

// holdLock takes the Java lock the way another aem process would.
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
	_, installDir := installEnv(t)
	makeInstalled(t, installDir, "v17.0.12")
	service := newTestService(t, installDir, linuxAMD64)
	held := holdLock(t, service)

	waitBlocked(t, "Uninstall", held.Release, func() error { return service.Uninstall("17.0.12") })
	if _, err := os.Stat(filepath.Join(installDir, "java", "v17.0.12")); !os.IsNotExist(err) {
		t.Errorf("JDK still installed after Uninstall (stat err %v)", err)
	}
}

func TestUseWaitsForLock(t *testing.T) {
	aemHome, installDir := installEnv(t)
	makeInstalled(t, installDir, "v17.0.12")
	service := newTestService(t, installDir, linuxAMD64)
	held := holdLock(t, service)
	link := filepath.Join(aemHome, "current", "java")

	waitBlocked(t, "Use", held.Release, func() error { return service.Use("17", link) })
	if got, err := service.CurrentAt(link); err != nil || got != "17.0.12" {
		t.Errorf("CurrentAt() = %q, %v; want 17.0.12", got, err)
	}
}

// A Node.js lock holder never blocks Java: locks are per runtime.
func TestJavaDoesNotWaitForNodeLock(t *testing.T) {
	aemHome, installDir := installEnv(t)
	makeInstalled(t, installDir, "v17.0.12")
	service := newTestService(t, installDir, linuxAMD64)
	nodeLock, err := lock.Acquire(filepath.Join(aemHome, "locks", "node.lock"), nil)
	if err != nil {
		t.Fatal(err)
	}
	defer nodeLock.Release()

	done := make(chan error, 1)
	go func() { done <- service.Use("17", filepath.Join(aemHome, "current", "java")) }()
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("Java Use waited for the Node.js lock")
	}
}

func (f *fakeAzul) downloadCount(name string) int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.downloads[name]
}

// InstallAndUse reuses an installed JDK and links it under one hold of the
// lock, waiting for another holder first.
func TestInstallAndUseWaitsForLockAndLinks(t *testing.T) {
	aemHome, installDir := installEnv(t)
	makeInstalled(t, installDir, "v17.0.12")
	service := newTestService(t, installDir, linuxAMD64)
	held := holdLock(t, service)
	link := filepath.Join(aemHome, "current", "java")

	var version string
	waitBlocked(t, "InstallAndUse", held.Release, func() (err error) {
		version, err = service.InstallAndUse("17", link)
		return err
	})
	if version != "v17.0.12" {
		t.Errorf("InstallAndUse() = %q, want v17.0.12 (as Install returns it)", version)
	}
	if got, err := service.CurrentAt(link); err != nil || got != "17.0.12" {
		t.Errorf("CurrentAt() = %q, %v; want 17.0.12", got, err)
	}
}

// An invalid spec or an empty symlink path is rejected before the lock is
// taken.
func TestInstallAndUseValidatesWithoutLocking(t *testing.T) {
	_, installDir := installEnv(t)
	service := newTestService(t, installDir, linuxAMD64)
	holdLock(t, service)
	for name, call := range map[string]func() error{
		"empty symlink": func() error { _, err := service.InstallAndUse("17", ""); return err },
		"invalid spec":  func() error { _, err := service.InstallAndUse("../17", "link"); return err },
	} {
		done := make(chan error, 1)
		go func() { done <- call() }()
		select {
		case err := <-done:
			if err == nil {
				t.Errorf("%s: InstallAndUse succeeded", name)
			}
		case <-time.After(5 * time.Second):
			t.Fatalf("%s: InstallAndUse waited for the lock", name)
		}
	}
}
