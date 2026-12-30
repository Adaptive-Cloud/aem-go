package selfupdate

import (
	"aem/pkg/lock"
	"os"
	"path/filepath"
	"testing"
	"time"
)

// symlinkOrSkip creates link -> target, skipping where symlinks need
// privileges the test process lacks (Windows without developer mode).
func symlinkOrSkip(t *testing.T, target, link string) {
	t.Helper()
	if err := os.Symlink(target, link); err != nil {
		t.Skipf("symlinks unavailable: %v", err)
	}
}

// An update that starts while another updater (from a different AEM_HOME) has
// moved the executable aside but not yet renamed the new one into place must
// wait for that updater's lock instead of failing to resolve the missing path.
func TestReplaceExecutableDuringAnotherSwap(t *testing.T) {
	for _, viaSymlink := range []bool{false, true} {
		name := "direct"
		if viaSymlink {
			name = "symlink"
		}
		t.Run(name, func(t *testing.T) {
			server := newTestServer(t, "v1.2.3", "v1.1.0", buildTestArchive(t))
			service := newHomeService(t, t.TempDir(), server.URL)
			exe := writeFakeExecutable(t)
			resolved, err := filepath.EvalSymlinks(exe)
			if err != nil {
				t.Fatal(err)
			}
			target := exe
			if viaSymlink {
				target = filepath.Join(t.TempDir(), "aem-link")
				symlinkOrSkip(t, exe, target)
			}

			// Play the other updater: hold the executable lock and leave the
			// swap half done, with the binary moved aside.
			held, err := lock.Acquire(executableLockPath(resolved), nil)
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(held.Release)
			if err := os.Rename(resolved, resolved+".update-old"); err != nil {
				t.Fatal(err)
			}

			done := make(chan error, 1)
			go func() {
				_, err := service.Update("1.1.0", "", target, false)
				done <- err
			}()
			select {
			case err := <-done:
				t.Fatalf("Update finished mid-swap instead of waiting for the lock (err = %v)", err)
			case <-time.After(500 * time.Millisecond):
			}

			// Finish the other swap, then release its lock.
			if err := os.Rename(resolved+".update-old", resolved); err != nil {
				t.Fatal(err)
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
			if installed, _ := os.ReadFile(resolved); string(installed) != testBinaryContent {
				t.Fatalf("executable content = %q, want the new release binary", installed)
			}
			if viaSymlink {
				if info, err := os.Lstat(target); err != nil || info.Mode()&os.ModeSymlink == 0 {
					t.Fatalf("the symlink was replaced instead of its target (err = %v)", err)
				}
			}
		})
	}
}

func TestResolveSwapTarget(t *testing.T) {
	exe := writeFakeExecutable(t)
	want, err := filepath.EvalSymlinks(exe)
	if err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(t.TempDir(), "aem-link")
	symlinkOrSkip(t, exe, link)
	relLink := filepath.Join(filepath.Dir(exe), "aem-rel")
	symlinkOrSkip(t, filepath.Base(exe), relLink)
	chain := filepath.Join(t.TempDir(), "aem-chain")
	symlinkOrSkip(t, link, chain)

	check := func(label string) {
		t.Helper()
		for _, path := range []string{exe, link, relLink, chain} {
			got, err := resolveSwapTarget(path)
			if err != nil {
				t.Fatalf("%s: resolveSwapTarget(%s) error = %v", label, path, err)
			}
			if got != want {
				t.Fatalf("%s: resolveSwapTarget(%s) = %q, want %q", label, path, got, want)
			}
		}
	}
	check("present")
	if err := os.Remove(exe); err != nil {
		t.Fatal(err)
	}
	check("missing")

	loop := filepath.Join(t.TempDir(), "loop")
	symlinkOrSkip(t, loop, loop)
	if _, err := resolveSwapTarget(loop); err == nil {
		t.Fatal("resolveSwapTarget followed a symlink loop without error")
	}
}
