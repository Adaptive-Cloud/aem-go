package android

import (
	"os"
	"path/filepath"
	"runtime"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"aem/internal/config"
	"aem/pkg/lock"
	"aem/pkg/logger"
)

// Two setups racing on an SDK whose cmdline-tools/latest is incomplete must
// both succeed, and only one of them downloads and swaps the tree.
func TestEnsureCommandLineToolsConcurrentRunsAreSerialized(t *testing.T) {
	archive := cmdlineToolsZip(t, "fresh")
	repo := newFakeRepository(t, map[string][]byte{"tools.zip": archive})
	repo.manifest = repositoryManifest(repoArchive{major: 1, file: "tools.zip", checksum: sha1Hex(archive)})
	first, sdkRoot, aemHome := newTestService(t, repo)
	second := NewService(logger.New(false), first.installDir)
	second.repositoryURL = first.repositoryURL
	second.hostOS = first.hostOS

	stale := filepath.Join(sdkRoot, "cmdline-tools", "latest", "stale.txt")
	if err := os.MkdirAll(filepath.Dir(stale), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(stale, []byte("stale"), 0o644); err != nil {
		t.Fatal(err)
	}

	var wg sync.WaitGroup
	errs := make([]error, 2)
	for i, s := range []*Service{first, second} {
		wg.Add(1)
		go func(i int, s *Service) {
			defer wg.Done()
			errs[i] = s.ensureCommandLineTools(sdkRoot)
		}(i, s)
	}
	wg.Wait()
	for i, err := range errs {
		if err != nil {
			t.Fatalf("ensureCommandLineTools #%d error = %v", i, err)
		}
	}
	if !first.fs.Exists(first.sdkManagerPath(sdkRoot)) {
		t.Fatal("sdkmanager was not installed")
	}
	if first.fs.Exists(stale) {
		t.Error("stale command-line tools content was kept")
	}
	if got := repo.hits["tools.zip"].Load(); got != 1 {
		t.Errorf("archive downloaded %d times, want 1", got)
	}
	assertNoLeftovers(t, aemHome, sdkRoot)
}

// Staging trees abandoned by a killed run are removed by the next install:
// all of them inside the locked SDK, only old ones in the shared AEM_HOME/tmp.
func TestEnsureCommandLineToolsRemovesAbandonedStaging(t *testing.T) {
	archive := cmdlineToolsZip(t, "fresh")
	repo := newFakeRepository(t, map[string][]byte{"tools.zip": archive})
	repo.manifest = repositoryManifest(repoArchive{major: 1, file: "tools.zip", checksum: sha1Hex(archive)})
	service, sdkRoot, aemHome := newTestService(t, repo)

	old := time.Now().Add(-48 * time.Hour)
	abandonedSDK := filepath.Join(sdkRoot, "cmdline-tools", ".aem-staging-123")
	oldDownload := filepath.Join(aemHome, "tmp", "android-cmdline-tools-123")
	recentDownload := filepath.Join(aemHome, "tmp", "android-cmdline-tools-456")
	unrelated := filepath.Join(aemHome, "tmp", "other")
	for _, dir := range []string{abandonedSDK, oldDownload, recentDownload, unrelated} {
		if err := os.MkdirAll(filepath.Join(dir, "extract"), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	for _, dir := range []string{oldDownload, unrelated} {
		if err := os.Chtimes(dir, old, old); err != nil {
			t.Fatal(err)
		}
	}

	if err := service.ensureCommandLineTools(sdkRoot); err != nil {
		t.Fatalf("ensureCommandLineTools() error = %v", err)
	}
	for path, wantExists := range map[string]bool{abandonedSDK: false, oldDownload: false, recentDownload: true, unrelated: true} {
		_, err := os.Stat(path)
		if exists := err == nil; exists != wantExists {
			t.Errorf("%s exists = %v, want %v", path, exists, wantExists)
		}
	}
}

// fakeSDKManager records sdkmanager runs, fails the test if two overlap, and
// creates the directories of the packages it is asked to install.
type fakeSDKManager struct {
	t        *testing.T
	sdkRoot  string
	running  atomic.Int32
	installs atomic.Int32
	licenses atomic.Int32
}

func (f *fakeSDKManager) run(root, javaHome string, args ...string) ([]byte, error) {
	if f.running.Add(1) != 1 {
		f.t.Error("two sdkmanager runs overlapped on one SDK")
	}
	defer f.running.Add(-1)
	// Give a concurrent run the chance to overlap if the lock were missing.
	time.Sleep(50 * time.Millisecond)
	if len(args) == 2 && args[1] == "--licenses" {
		f.licenses.Add(1)
		return nil, nil
	}
	f.installs.Add(1)
	for _, pkg := range args[1:] {
		path, ok := androidPackagePath(f.sdkRoot, pkg)
		if !ok {
			f.t.Errorf("unexpected package %q", pkg)
			continue
		}
		if err := os.MkdirAll(path, 0o755); err != nil {
			return nil, err
		}
	}
	return nil, nil
}

// Install takes the SDK lock and then, through ensureCommandLineTools, the
// cmdline-tools lock. Bootstrapping missing tools must not deadlock.
func TestInstallWithMissingCommandLineToolsDoesNotDeadlock(t *testing.T) {
	archive := cmdlineToolsZip(t, "fresh")
	repo := newFakeRepository(t, map[string][]byte{"tools.zip": archive})
	repo.manifest = repositoryManifest(repoArchive{major: 1, file: "tools.zip", checksum: sha1Hex(archive)})
	service, sdkRoot, aemHome := newTestService(t, repo)
	fake := &fakeSDKManager{t: t, sdkRoot: sdkRoot}
	service.runCommand = fake.run

	done := make(chan error, 1)
	go func() { done <- service.Install("platforms;android-35", "") }()
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("Install() error = %v", err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("Install() with missing command-line tools deadlocked")
	}
	if !service.fs.Exists(service.sdkManagerPath(sdkRoot)) {
		t.Error("sdkmanager was not installed")
	}
	if got := fake.installs.Load(); got != 1 {
		t.Errorf("sdkmanager installs = %d, want 1", got)
	}
	for _, path := range []string{
		filepath.Join(sdkRoot, sdkLockName),
		filepath.Join(sdkRoot, "cmdline-tools", cmdlineToolsLockName),
	} {
		if _, err := os.Stat(path); err != nil {
			t.Errorf("lock file %s missing: %v", path, err)
		}
	}
	assertNoLeftovers(t, aemHome, sdkRoot)

	// Setup takes the same locks in the same order.
	fake2 := &fakeSDKManager{t: t, sdkRoot: sdkRoot}
	service.runCommand = fake2.run
	go func() { done <- service.Setup(config.AndroidConfig{Platforms: config.StringList{"34"}}, "") }()
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("Setup() error = %v", err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("Setup() deadlocked")
	}
}

// Two aem processes installing the same package into one SDK run sdkmanager
// one after the other, and the second sees the first's install.
func TestConcurrentInstallsSerializeSDKManager(t *testing.T) {
	archive := cmdlineToolsZip(t, "fresh")
	repo := newFakeRepository(t, map[string][]byte{"tools.zip": archive})
	repo.manifest = repositoryManifest(repoArchive{major: 1, file: "tools.zip", checksum: sha1Hex(archive)})
	first, sdkRoot, _ := newTestService(t, repo)
	second := NewService(logger.New(false), first.installDir)
	second.repositoryURL = first.repositoryURL
	second.hostOS = first.hostOS
	fake := &fakeSDKManager{t: t, sdkRoot: sdkRoot}
	first.runCommand = fake.run
	second.runCommand = fake.run

	var wg sync.WaitGroup
	errs := make([]error, 2)
	for i, s := range []*Service{first, second} {
		wg.Add(1)
		go func(i int, s *Service) {
			defer wg.Done()
			errs[i] = s.Install("build-tools;35.0.0", "")
		}(i, s)
	}
	wg.Wait()
	for i, err := range errs {
		if err != nil {
			t.Fatalf("Install #%d error = %v", i, err)
		}
	}
	if got := fake.installs.Load(); got != 1 {
		t.Errorf("sdkmanager installs = %d, want 1", got)
	}
	if got := repo.hits["tools.zip"].Load(); got != 1 {
		t.Errorf("command-line tools downloaded %d times, want 1", got)
	}
}

func TestUninstallWaitsForSDKLock(t *testing.T) {
	service := NewService(logger.New(false), t.TempDir())
	t.Setenv("ANDROID_HOME", "")
	t.Setenv("ANDROID_SDK_ROOT", "")
	sdkRoot := service.SDKRoot()
	packageID := "platforms;android-35"
	packagePath, _ := androidPackagePath(sdkRoot, packageID)
	for _, dir := range []string{packagePath, filepath.Dir(service.sdkManagerPath(sdkRoot))} {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(service.sdkManagerPath(sdkRoot), []byte("placeholder"), 0o755); err != nil {
		t.Fatal(err)
	}
	var calls atomic.Int32
	service.runCommand = func(root, javaHome string, args ...string) ([]byte, error) {
		calls.Add(1)
		return nil, os.RemoveAll(packagePath)
	}

	holder, err := lock.Acquire(filepath.Join(sdkRoot, sdkLockName), nil)
	if err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() { done <- service.Uninstall(packageID, "") }()
	select {
	case err := <-done:
		t.Fatalf("Uninstall() returned while the SDK was locked: %v", err)
	case <-time.After(300 * time.Millisecond):
	}
	if calls.Load() != 0 {
		t.Fatal("sdkmanager ran while another holder had the SDK lock")
	}
	holder.Release()
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("Uninstall() error = %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("Uninstall() did not finish after the lock was released")
	}
	if calls.Load() != 1 {
		t.Errorf("sdkmanager calls = %d, want 1", calls.Load())
	}
}

// Uninstall from an SDK that does not exist is a no-op and does not create
// the SDK directory just to lock it.
func TestUninstallMissingSDKDoesNotCreateIt(t *testing.T) {
	sdkRoot := filepath.Join(t.TempDir(), "missing-sdk")
	t.Setenv("ANDROID_HOME", sdkRoot)
	service := NewService(logger.New(false), t.TempDir())
	if err := service.Uninstall("platforms;android-35", ""); err != nil {
		t.Fatalf("Uninstall() error = %v", err)
	}
	if _, err := os.Stat(sdkRoot); !os.IsNotExist(err) {
		t.Errorf("Uninstall created %s (stat err %v)", sdkRoot, err)
	}
}

// newPreinstalledSDK returns a service whose SDK already has sdkmanager and
// the platforms;android-35 and platform-tools packages, plus a runCommand
// that fails the test.
func newPreinstalledSDK(t *testing.T) (*Service, string) {
	t.Helper()
	sdkRoot := filepath.Join(t.TempDir(), "sdk")
	t.Setenv("ANDROID_HOME", sdkRoot)
	t.Setenv("ANDROID_SDK_ROOT", "")
	service := NewService(logger.New(false), t.TempDir())
	platformPath, _ := androidPackagePath(sdkRoot, "platforms;android-35")
	toolsPath, _ := androidPackagePath(sdkRoot, "platform-tools")
	for _, dir := range []string{platformPath, toolsPath, filepath.Dir(service.sdkManagerPath(sdkRoot))} {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(service.sdkManagerPath(sdkRoot), []byte("placeholder"), 0o755); err != nil {
		t.Fatal(err)
	}
	service.runCommand = func(root, javaHome string, args ...string) ([]byte, error) {
		t.Errorf("sdkmanager ran with %v although there was nothing to do", args)
		return nil, nil
	}
	return service, sdkRoot
}

// When every requested package is already installed, Setup, Install and a
// no-op Uninstall neither create the SDK lock file nor wait for the lock, so
// a preinstalled SDK the user cannot write to keeps working.
func TestNoOpOperationsDoNotTakeSDKLock(t *testing.T) {
	service, sdkRoot := newPreinstalledSDK(t)
	cfg := config.AndroidConfig{Platforms: config.StringList{"35"}}
	ops := map[string]func() error{
		"Setup":     func() error { return service.Setup(cfg, "") },
		"Install":   func() error { return service.Install("platforms;android-35", "") },
		"Uninstall": func() error { return service.Uninstall("platforms;android-34", "") },
	}
	lockPath := filepath.Join(sdkRoot, sdkLockName)
	for name, op := range ops {
		if err := op(); err != nil {
			t.Fatalf("%s() error = %v", name, err)
		}
		if _, err := os.Stat(lockPath); !os.IsNotExist(err) {
			t.Fatalf("%s() created the SDK lock file (stat err %v)", name, err)
		}
	}

	holder, err := lock.Acquire(lockPath, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer holder.Release()
	for name, op := range ops {
		done := make(chan error, 1)
		go func() { done <- op() }()
		select {
		case err := <-done:
			if err != nil {
				t.Fatalf("%s() error = %v", name, err)
			}
		case <-time.After(5 * time.Second):
			t.Fatalf("%s() waited for the SDK lock although there was nothing to do", name)
		}
	}
}

// The scenario behind TestNoOpOperationsDoNotTakeSDKLock: an SDK root the
// current user cannot write to.
func TestSetupOnReadOnlySDKWithEverythingInstalled(t *testing.T) {
	if runtime.GOOS == "windows" || os.Geteuid() == 0 {
		t.Skip("needs POSIX permissions enforced for the current user")
	}
	service, sdkRoot := newPreinstalledSDK(t)
	if err := os.Chmod(sdkRoot, 0o555); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(sdkRoot, 0o755) })
	if err := service.Setup(config.AndroidConfig{Platforms: config.StringList{"35"}}, ""); err != nil {
		t.Fatalf("Setup() on a read-only SDK error = %v", err)
	}
	if err := service.Install("platforms;android-35", ""); err != nil {
		t.Fatalf("Install() on a read-only SDK error = %v", err)
	}
}
