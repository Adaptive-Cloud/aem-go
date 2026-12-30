package java

import (
	"aem/internal/platform"
	"aem/pkg/logger"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestValidateVersionSpecNormalizesLegacyJava8Names(t *testing.T) {
	for input, want := range map[string]string{
		"1.8":         "8",
		"v1.8":        "8",
		" 1.8 ":       "8",
		"1.8.0":       "8.0",
		"1.8.0_392":   "8.0.392",
		"v1.8.0_392":  "8.0.392",
		"1.7.0_80":    "7.0.80",
		"8":           "8",
		"17.0.12":     "17.0.12",
		"11":          "11",
		"1":           "1",
		"1.9":         "1.9",
		"21.0.4.1":    "21.0.4.1",
		"v17.0.21.1 ": "17.0.21.1",
	} {
		got, err := validateVersionSpec(input)
		if err != nil || got != want {
			t.Errorf("validateVersionSpec(%q) = %q, %v; want %q", input, got, err, want)
		}
	}
	for _, input := range []string{"1.8_392", "1.8.0_", "17_1", "vv17", "v", "1.8.0_392/..", "../1.8"} {
		if got, err := validateVersionSpec(input); err == nil {
			t.Errorf("validateVersionSpec(%q) = %q, nil; want error", input, got)
		}
	}
}

// Azul accepts java_version=1.8 but reports java_version [8, 0, 514]; a
// "1.8" spec must still select and install that package.
func TestInstallLegacyJava8Spec(t *testing.T) {
	for _, spec := range []string{"1.8", "1.8.0_514"} {
		t.Run(spec, func(t *testing.T) {
			aemHome, installDir := installEnv(t)
			archive := jdkTarGz(t, "zulu8/bin/java", []byte("java8"))
			var fake *fakeAzul
			fake = newFakeAzul(t, func(q url.Values) []map[string]any {
				return []map[string]any{
					fake.pkg("zulu8.tar.gz", []int{8, 0, 514}, sha256Hex(archive), map[string]any{"lib_c_type": "glibc"}),
					fake.pkg("zulu17.tar.gz", []int{17, 0, 12}, sha256Hex(archive), map[string]any{"lib_c_type": "glibc"}),
				}
			})
			fake.files["zulu8.tar.gz"] = archive
			service := newService(logger.New(false), installDir, fake.server.URL+"/packages/", platform.Info{OS: "linux", Arch: "amd64", Libc: platform.LibcGNU})

			got, err := service.Install(spec)
			if err != nil || got != "v8.0.514" {
				t.Fatalf("Install(%q) = %q, %v; want v8.0.514", spec, got, err)
			}
			if _, err := os.Stat(filepath.Join(installDir, "java", "v8.0.514", "bin", "java")); err != nil {
				t.Fatalf("installed JDK missing: %v", err)
			}
			assertNoStaging(t, aemHome)

			// The installed JDK is found again without the network.
			fake.server.Close()
			if got, err := service.Install(spec); err != nil || got != "v8.0.514" {
				t.Fatalf("second Install(%q) = %q, %v; want v8.0.514", spec, got, err)
			}
			if got, err := service.ResolveInstalled(spec); err != nil || got != "v8.0.514" {
				t.Fatalf("ResolveInstalled(%q) = %q, %v; want v8.0.514", spec, got, err)
			}
		})
	}
}

func TestUninstallRejectsAmbiguousPrefix(t *testing.T) {
	aemHome := t.TempDir()
	t.Setenv("AEM_HOME", aemHome)
	t.Setenv("AEM_JAVA_SYMLINK", "")
	installDir := filepath.Join(aemHome, "sys_installed")
	makeInstalled(t, installDir, "v17.0.10", "v17.0.12", "v17.0.12.1", "v21.0.4")
	service := newTestService(t, installDir, platform.Info{OS: "linux", Arch: "amd64"})

	for _, spec := range []string{"17", "17.0", "v17"} {
		_, err := service.ResolveUninstall(spec)
		if err == nil || !strings.Contains(err.Error(), "17.0.12.1, 17.0.12, 17.0.10") {
			t.Errorf("ResolveUninstall(%q) error = %v, want ambiguity listing candidates", spec, err)
		}
		if err := service.Uninstall(spec); err == nil {
			t.Errorf("Uninstall(%q) = nil with several matches", spec)
		}
	}
	for _, dir := range []string{"v17.0.10", "v17.0.12", "v17.0.12.1"} {
		if _, err := os.Stat(filepath.Join(installDir, "java", dir)); err != nil {
			t.Fatalf("%s removed by ambiguous uninstall: %v", dir, err)
		}
	}

	// An exact version wins even when it is also a prefix of another.
	if got, err := service.ResolveUninstall("17.0.12"); err != nil || got != "v17.0.12" {
		t.Fatalf("ResolveUninstall(17.0.12) = %q, %v; want v17.0.12", got, err)
	}
	// A unique prefix still resolves.
	if got, err := service.ResolveUninstall("21"); err != nil || got != "v21.0.4" {
		t.Fatalf("ResolveUninstall(21) = %q, %v; want v21.0.4", got, err)
	}
	if err := service.Uninstall("17.0.12"); err != nil {
		t.Fatalf("Uninstall(17.0.12) error = %v", err)
	}
	if _, err := os.Stat(filepath.Join(installDir, "java", "v17.0.12.1")); err != nil {
		t.Fatalf("Uninstall(17.0.12) removed v17.0.12.1: %v", err)
	}
	// Use keeps newest-wins.
	if got, err := service.ResolveInstalled("17"); err != nil || got != "v17.0.12.1" {
		t.Fatalf("ResolveInstalled(17) = %q, %v; want v17.0.12.1", got, err)
	}
}

func TestRemoveStaleStagingKeepsRecentAndUnrelatedEntries(t *testing.T) {
	dir := t.TempDir()
	old := time.Now().Add(-48 * time.Hour)
	for _, name := range []string{"jdk-old", "jdk-recent", "node-v20-old", "other"} {
		if err := os.MkdirAll(filepath.Join(dir, name, "extract"), 0o755); err != nil {
			t.Fatal(err)
		}
		if name != "jdk-recent" {
			if err := os.Chtimes(filepath.Join(dir, name), old, old); err != nil {
				t.Fatal(err)
			}
		}
	}
	removeStaleStaging(logger.New(false), dir, jdkStagingPrefix, staleStagingAge, time.Now())
	for name, wantExists := range map[string]bool{"jdk-old": false, "jdk-recent": true, "node-v20-old": true, "other": true} {
		_, err := os.Stat(filepath.Join(dir, name))
		if exists := err == nil; exists != wantExists {
			t.Errorf("%s exists = %v, want %v", name, exists, wantExists)
		}
	}
}

// An install sweeps staging directories abandoned by killed runs.
func TestInstallRemovesAbandonedStaging(t *testing.T) {
	aemHome, installDir := installEnv(t)
	abandoned := filepath.Join(aemHome, "tmp", "jdk-123456")
	if err := os.MkdirAll(filepath.Join(abandoned, "extract"), 0o755); err != nil {
		t.Fatal(err)
	}
	old := time.Now().Add(-48 * time.Hour)
	if err := os.Chtimes(abandoned, old, old); err != nil {
		t.Fatal(err)
	}
	archive := jdkTarGz(t, "zulu/bin/java", []byte("java"))
	var fake *fakeAzul
	fake = newFakeAzul(t, func(q url.Values) []map[string]any {
		return []map[string]any{fake.pkg("zulu21.tar.gz", []int{21, 0, 5}, sha256Hex(archive), map[string]any{"lib_c_type": "glibc"})}
	})
	fake.files["zulu21.tar.gz"] = archive
	service := newService(logger.New(false), installDir, fake.server.URL+"/packages/", platform.Info{OS: "linux", Arch: "amd64", Libc: platform.LibcGNU})
	if _, err := service.Install("21"); err != nil {
		t.Fatal(err)
	}
	assertNoStaging(t, aemHome)
}
