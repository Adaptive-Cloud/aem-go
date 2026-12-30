package selfupdate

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
	home := t.TempDir()
	service := NewService(logger.New(false), filepath.Join(home, "tmp"))
	if got, want := service.lockPath(), filepath.Join(home, "locks", "selfupdate.lock"); got != want {
		t.Fatalf("lockPath() = %q, want %q", got, want)
	}
}

// newHomeService returns a test service whose tempDir is home/tmp, so every
// service built for the same home shares $AEM_HOME/locks/selfupdate.lock the
// way separate aem processes would.
func newHomeService(t *testing.T, home, apiURL string) *Service {
	t.Helper()
	service := NewService(logger.New(false), filepath.Join(home, "tmp"),
		WithAPIBaseURL(apiURL), WithRepository("aem/aem"))
	service.trustedKeys = []string{testPublicKey(testSigningKey)}
	return service
}

// An update waits while another aem process holds the self-update lock: it
// downloads nothing and leaves the executable alone until the lock is
// released, then completes.
func TestUpdateWaitsForAnotherUpdate(t *testing.T) {
	server := newTestServer(t, "v1.2.3", "v1.1.0", buildTestArchive(t))
	handler := server.Config.Handler.(*testArchiveServer)
	home := t.TempDir()
	service := newHomeService(t, home, server.URL)
	exe := writeFakeExecutable(t)

	held, err := lock.Acquire(service.lockPath(), nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(held.Release)

	done := make(chan error, 1)
	go func() {
		_, err := service.Update("1.1.0", "", exe, false)
		done <- err
	}()

	select {
	case err := <-done:
		t.Fatalf("Update finished while the lock was held (err = %v)", err)
	case <-time.After(300 * time.Millisecond):
	}
	if n := handler.archiveRequests.Load(); n != 0 {
		t.Fatalf("the archive was downloaded %d times while the lock was held", n)
	}
	if installed, _ := os.ReadFile(exe); string(installed) != "old aem build" {
		t.Fatal("the executable was replaced while another update held the lock")
	}
	if entries, _ := os.ReadDir(filepath.Join(home, "tmp", "selfupdate")); len(entries) != 0 {
		t.Fatalf("a waiting update touched the staging directory: %v", entries)
	}

	held.Release()
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("Update error = %v", err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("Update did not finish after the lock was released")
	}
	if installed, _ := os.ReadFile(exe); string(installed) != testBinaryContent {
		t.Fatalf("executable content = %q, want the new release binary", installed)
	}
	if _, err := os.Stat(service.lockPath()); err != nil {
		t.Errorf("lock file missing after the update: %v", err)
	}
}

// Concurrent updates of one executable from separate services sharing an
// AEM_HOME (as separate aem processes would) all succeed, never share a
// staging directory, and leave a single intact binary with no swap leftovers.
func TestConcurrentUpdatesDoNotInterleave(t *testing.T) {
	server := newTestServer(t, "v1.2.3", "v1.1.0", buildTestArchive(t))
	handler := server.Config.Handler.(*testArchiveServer)
	home := t.TempDir()
	exe := writeFakeExecutable(t)

	const updates = 4
	var wg sync.WaitGroup
	errs := make([]error, updates)
	for i := 0; i < updates; i++ {
		service := newHomeService(t, home, server.URL)
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			_, errs[i] = service.Update("1.1.0", "", exe, false)
		}(i)
	}
	wg.Wait()

	for i, err := range errs {
		if err != nil {
			t.Errorf("Update #%d error = %v", i, err)
		}
	}
	if n := handler.archiveRequests.Load(); n != updates {
		t.Errorf("archive downloaded %d times, want %d (one per update)", n, updates)
	}
	if installed, _ := os.ReadFile(exe); string(installed) != testBinaryContent {
		t.Fatalf("executable content = %q, want the new release binary", installed)
	}
	for _, leftover := range []string{exe + ".update-new", exe + ".update-old"} {
		if _, err := os.Stat(leftover); !os.IsNotExist(err) {
			t.Errorf("swap leftover %s exists (err = %v)", leftover, err)
		}
	}
}

// A refused release (here: unsigned, without the escape hatch) fails without
// waiting for the lock, because validation runs before it is taken.
func TestRefusedUpdateDoesNotWaitForLock(t *testing.T) {
	t.Setenv(AllowUnsignedEnv, "")
	server := newTestServer(t, "v1.2.3", "v1.1.0", buildTestArchive(t))
	server.Config.Handler.(*testArchiveServer).omitSignature = true
	home := t.TempDir()
	service := newHomeService(t, home, server.URL)

	held, err := lock.Acquire(service.lockPath(), nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(held.Release)

	exe := writeFakeExecutable(t)
	done := make(chan error, 1)
	go func() {
		_, err := service.Update("1.1.0", "", exe, false)
		done <- err
	}()
	select {
	case err := <-done:
		if err == nil {
			t.Fatal("an unsigned release was accepted")
		}
	case <-time.After(5 * time.Second):
		t.Fatal("a refused update waited for the self-update lock")
	}
}

// Updates of one executable from different AEM_HOMEs (separate CI jobs on one
// runner) do not share the AEM_HOME lock, so the executable lock is what
// serialises their swaps: all succeed and leave one intact binary.
func TestConcurrentUpdatesFromDifferentHomesDoNotInterleave(t *testing.T) {
	server := newTestServer(t, "v1.2.3", "v1.1.0", buildTestArchive(t))
	exe := writeFakeExecutable(t)

	const updates = 4
	var wg sync.WaitGroup
	errs := make([]error, updates)
	for i := 0; i < updates; i++ {
		service := newHomeService(t, t.TempDir(), server.URL)
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			_, errs[i] = service.Update("1.1.0", "", exe, false)
		}(i)
	}
	wg.Wait()

	for i, err := range errs {
		if err != nil {
			t.Errorf("Update #%d error = %v", i, err)
		}
	}
	if installed, _ := os.ReadFile(exe); string(installed) != testBinaryContent {
		t.Fatalf("executable content = %q, want the new release binary", installed)
	}
	for _, leftover := range []string{exe + ".update-new", exe + ".update-old"} {
		if _, err := os.Stat(leftover); !os.IsNotExist(err) {
			t.Errorf("swap leftover %s exists (err = %v)", leftover, err)
		}
	}
}

// The swap waits for the executable lock even when the AEM_HOME lock is free,
// as it is for an update running from another AEM_HOME.
func TestReplaceExecutableWaitsForExecutableLock(t *testing.T) {
	server := newTestServer(t, "v1.2.3", "v1.1.0", buildTestArchive(t))
	service := newHomeService(t, t.TempDir(), server.URL)
	exe := writeFakeExecutable(t)
	resolved, err := filepath.EvalSymlinks(exe)
	if err != nil {
		t.Fatal(err)
	}
	if got, want := executableLockPath(resolved), filepath.Join(filepath.Dir(resolved), "."+filepath.Base(resolved)+".update.lock"); got != want {
		t.Fatalf("executableLockPath() = %q, want %q", got, want)
	}

	held, err := lock.Acquire(executableLockPath(resolved), nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(held.Release)

	done := make(chan error, 1)
	go func() {
		_, err := service.Update("1.1.0", "", exe, false)
		done <- err
	}()
	select {
	case err := <-done:
		t.Fatalf("Update finished while the executable lock was held (err = %v)", err)
	case <-time.After(500 * time.Millisecond):
	}
	if installed, _ := os.ReadFile(exe); string(installed) != "old aem build" {
		t.Fatal("the executable was replaced while another update held its lock")
	}
	if _, err := os.Stat(exe + ".update-new"); !os.IsNotExist(err) {
		t.Fatalf("the waiting update staged a binary before taking the lock (err = %v)", err)
	}

	held.Release()
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("Update error = %v", err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("Update did not finish after the executable lock was released")
	}
	if installed, _ := os.ReadFile(exe); string(installed) != testBinaryContent {
		t.Fatalf("executable content = %q, want the new release binary", installed)
	}
}
