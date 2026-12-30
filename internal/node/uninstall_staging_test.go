package node

import (
	"aem/pkg/logger"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestUninstallRejectsAmbiguousPrefix(t *testing.T) {
	service, installDir, home := newTestService(t, nil, linuxX64)
	mkInstalled(t, installDir, "v20.1.0", "v20.19.4", "v22.3.0")
	if err := service.Use("20.1.0", filepath.Join(home, "current", "node")); err != nil {
		t.Fatal(err)
	}

	for _, spec := range []string{"20", "v20"} {
		_, err := service.ResolveUninstall(spec)
		if err == nil || !strings.Contains(err.Error(), "20.19.4, 20.1.0") {
			t.Errorf("ResolveUninstall(%q) error = %v, want ambiguity listing candidates", spec, err)
		}
		if err := service.Uninstall(spec); err == nil {
			t.Errorf("Uninstall(%q) = nil with several matches", spec)
		}
	}
	if dirs := installedDirs(t, installDir); strings.Join(dirs, ",") != "v20.1.0,v20.19.4,v22.3.0" {
		t.Fatalf("installed dirs = %v after ambiguous uninstall", dirs)
	}

	// A unique prefix or an exact version still resolves.
	if got, err := service.ResolveUninstall("20.19"); err != nil || got != "20.19.4" {
		t.Fatalf("ResolveUninstall(20.19) = %q, %v; want 20.19.4", got, err)
	}
	if got, err := service.ResolveUninstall("22"); err != nil || got != "22.3.0" {
		t.Fatalf("ResolveUninstall(22) = %q, %v; want 22.3.0", got, err)
	}
	if err := service.Uninstall("20.19.4"); err != nil {
		t.Fatalf("Uninstall(20.19.4) error = %v", err)
	}
	if dirs := installedDirs(t, installDir); strings.Join(dirs, ",") != "v20.1.0,v22.3.0" {
		t.Fatalf("installed dirs = %v, want [v20.1.0 v22.3.0]", dirs)
	}
	// Use keeps newest-wins resolution.
	mkInstalled(t, installDir, "v20.19.4")
	if got, err := service.ResolveInstalled("20"); err != nil || got != "20.19.4" {
		t.Fatalf("ResolveInstalled(20) = %q, %v; want 20.19.4", got, err)
	}
}

func TestUninstallPrefersExactMatchAcrossLayouts(t *testing.T) {
	service, installDir, _ := newTestService(t, nil, linuxX64)
	mkInstalled(t, installDir, "v18.2.0", "18.2.0")
	got, err := service.ResolveUninstall("18.2.0")
	if err != nil || got != "18.2.0" {
		t.Fatalf("ResolveUninstall(18.2.0) = %q, %v; want 18.2.0", got, err)
	}
	if err := service.Uninstall("18.2.0"); err != nil {
		t.Fatal(err)
	}
	if dirs := installedDirs(t, installDir); strings.Join(dirs, ",") != "18.2.0" {
		t.Fatalf("installed dirs = %v, want the v-prefixed one removed first", dirs)
	}
}

func TestRemoveStaleStagingKeepsRecentAndUnrelatedEntries(t *testing.T) {
	dir := t.TempDir()
	old := time.Now().Add(-48 * time.Hour)
	for _, name := range []string{"node-v20.19.4-1", "node-v20.19.4-2", "jdk-1", "other"} {
		if err := os.MkdirAll(filepath.Join(dir, name, "extract"), 0o755); err != nil {
			t.Fatal(err)
		}
		if name != "node-v20.19.4-2" {
			if err := os.Chtimes(filepath.Join(dir, name), old, old); err != nil {
				t.Fatal(err)
			}
		}
	}
	removeStaleStaging(logger.New(false), dir, nodeStagingPrefix, staleStagingAge, time.Now())
	for name, wantExists := range map[string]bool{"node-v20.19.4-1": false, "node-v20.19.4-2": true, "jdk-1": true, "other": true} {
		_, err := os.Stat(filepath.Join(dir, name))
		if exists := err == nil; exists != wantExists {
			t.Errorf("%s exists = %v, want %v", name, exists, wantExists)
		}
	}
}

// An install sweeps staging directories abandoned by killed runs.
func TestInstallRemovesAbandonedStaging(t *testing.T) {
	dist := newFakeDist(t, "v20.19.4")
	service, _, home := newTestService(t, dist, linuxX64)
	abandoned := filepath.Join(home, "tmp", "node-v18.0.0-999")
	if err := os.MkdirAll(filepath.Join(abandoned, "extract"), 0o755); err != nil {
		t.Fatal(err)
	}
	old := time.Now().Add(-48 * time.Hour)
	if err := os.Chtimes(abandoned, old, old); err != nil {
		t.Fatal(err)
	}
	if _, err := service.Install("20"); err != nil {
		t.Fatal(err)
	}
	assertTmpEmpty(t, home)
}
