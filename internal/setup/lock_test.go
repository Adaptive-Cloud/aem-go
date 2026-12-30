package setup

import (
	"aem/internal/config"
	"aem/pkg/lock"
	"os"
	"path/filepath"
	"runtime"
	"sync"
	"testing"
	"time"
)

// setupRuntimesEnv prepares an AEM_HOME with Node.js 20.19.4 and JDK 17.0.12
// installed and returns it with its install directory and a config asking
// for both.
func setupRuntimesEnv(t *testing.T) (home, installDir string, cfg *config.ProjectConfig) {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("uses POSIX executables as fake runtimes")
	}
	home = t.TempDir()
	t.Setenv("AEM_HOME", home)
	t.Setenv("AEM_NODE_SYMLINK", filepath.Join(home, "links", "node"))
	t.Setenv("AEM_JAVA_SYMLINK", filepath.Join(home, "links", "java"))
	if err := os.MkdirAll(filepath.Join(home, "links"), 0o755); err != nil {
		t.Fatal(err)
	}
	installDir = filepath.Join(home, "sys_installed")
	writeExecutable(t, filepath.Join(installDir, "node", "v20.19.4", "bin", "node"), "#!/bin/sh\n")
	writeExecutable(t, fakeJavaExecutable(filepath.Join(installDir, "java", "v17.0.12")), "#!/bin/sh\n")
	cfg = &config.ProjectConfig{}
	cfg.Runtime.Node = "20"
	cfg.Runtime.Java = "17"
	return home, installDir, cfg
}

// Node.js and Java use separate locks, so while another process holds the
// Node.js lock setup still activates Java, and finishes once Node.js is free.
func TestSetupRuntimesUsePerRuntimeLocks(t *testing.T) {
	home, installDir, cfg := setupRuntimesEnv(t)
	nodeLock, err := lock.Acquire(filepath.Join(home, "locks", "node.lock"), nil)
	if err != nil {
		t.Fatal(err)
	}
	defer nodeLock.Release()

	done := make(chan error, 1)
	go func() {
		_, err := NewService(testLogger(), installDir).setupCoreRuntimes(cfg)
		done <- err
	}()

	javaLink := filepath.Join(home, "links", "java")
	deadline := time.Now().Add(5 * time.Second)
	for {
		if _, err := os.Lstat(javaLink); err == nil {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("Java was not activated while the Node.js lock was held")
		}
		time.Sleep(20 * time.Millisecond)
	}
	select {
	case err := <-done:
		t.Fatalf("setup finished while the Node.js lock was held: %v", err)
	default:
	}

	nodeLock.Release()
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("setupCoreRuntimes() error = %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("setup did not finish after the Node.js lock was released")
	}
	if _, err := os.Lstat(filepath.Join(home, "links", "node")); err != nil {
		t.Errorf("Node.js link missing: %v", err)
	}
}

// Concurrent setups sharing AEM_HOME, each running Node.js and Java in
// parallel, all finish without deadlock.
func TestConcurrentSetupsDoNotDeadlock(t *testing.T) {
	_, installDir, cfg := setupRuntimesEnv(t)

	const runs = 4
	var wg sync.WaitGroup
	errs := make([]error, runs)
	for i := 0; i < runs; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			active, err := NewService(testLogger(), installDir).setupCoreRuntimes(cfg)
			if err == nil && (active.nodeBin == "" || active.javaHome == "") {
				t.Errorf("setup #%d activated %+v", i, active)
			}
			errs[i] = err
		}(i)
	}
	finished := make(chan struct{})
	go func() { wg.Wait(); close(finished) }()
	select {
	case <-finished:
	case <-time.After(20 * time.Second):
		t.Fatal("concurrent setups deadlocked")
	}
	for i, err := range errs {
		if err != nil {
			t.Errorf("setup #%d error = %v", i, err)
		}
	}
}
