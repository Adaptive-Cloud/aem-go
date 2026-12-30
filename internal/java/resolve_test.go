package java

import (
	"aem/internal/platform"
	"aem/pkg/logger"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func newTestService(t *testing.T, installDir string, target platform.Info) *Service {
	t.Helper()
	return newService(logger.New(false), installDir, "https://example.invalid/", target)
}

func makeInstalled(t *testing.T, installDir string, versions ...string) {
	t.Helper()
	for _, version := range versions {
		if err := os.MkdirAll(filepath.Join(installDir, "java", version), 0o755); err != nil {
			t.Fatal(err)
		}
	}
}

func TestResolveInstalledMatchesComponentBoundaries(t *testing.T) {
	installDir := t.TempDir()
	makeInstalled(t, installDir, "v17.0.1", "v17.0.10", "v17.0.12", "v17.0.21.1", "v21.0.4", "v1.0.0", "notes")
	if err := os.WriteFile(filepath.Join(installDir, "java", "v17.0.99"), nil, 0o644); err != nil {
		t.Fatal(err)
	}
	service := newTestService(t, installDir, platform.Info{OS: "linux", Arch: "amd64"})

	for spec, want := range map[string]string{
		"17.0.1":     "v17.0.1",
		"v17.0.1":    "v17.0.1",
		"17.0.10":    "v17.0.10",
		"17":         "v17.0.21.1",
		"v17.0":      "v17.0.21.1",
		" 17.0.12 ":  "v17.0.12",
		"17.0.21":    "v17.0.21.1",
		"17.0.21.1":  "v17.0.21.1",
		"21":         "v21.0.4",
		"1":          "v1.0.0",
		"v21.0.4":    "v21.0.4",
		"17.0.12.0":  "",
		"2":          "",
		"17.0.2":     "",
		"11":         "",
		"17.0.99":    "", // a file, not a directory
		"../..":      "!",
		"v../../..":  "!",
		"17/../21":   "!",
		"17-ea":      "!",
		"":           "!",
		"v":          "!",
		"/abs/path":  "!",
		`..\..`:      "!",
		"17.0.1.":    "!",
		"notes":      "!",
		"17.0.1 ../": "!",
	} {
		got, err := service.ResolveInstalled(spec)
		switch want {
		case "!":
			if err == nil || !strings.Contains(err.Error(), "JDK version") {
				t.Errorf("ResolveInstalled(%q) = %q, %v; want validation error", spec, got, err)
			}
		case "":
			if err == nil || !strings.Contains(err.Error(), "not installed") {
				t.Errorf("ResolveInstalled(%q) = %q, %v; want not-installed error", spec, got, err)
			}
		default:
			if err != nil || got != want {
				t.Errorf("ResolveInstalled(%q) = %q, %v; want %q", spec, got, err, want)
			}
		}
	}
}

func TestResolveInstalledWithoutJavaDirectory(t *testing.T) {
	service := newTestService(t, t.TempDir(), platform.Info{OS: "linux", Arch: "amd64"})
	if _, err := service.ResolveInstalled("17"); err == nil || !strings.Contains(err.Error(), "not installed") {
		t.Fatalf("ResolveInstalled() error = %v, want not-installed error", err)
	}
}

func TestUseResolvesMajorVersion(t *testing.T) {
	root := t.TempDir()
	installDir := filepath.Join(root, "installs")
	makeInstalled(t, installDir, "v17.0.12", "v17.0.9", "v21.0.4")
	service := newTestService(t, installDir, platform.Info{OS: "linux", Arch: "amd64"})
	link := filepath.Join(root, "current", "java")

	if err := service.Use("17", link); err != nil {
		t.Fatalf("Use(17) error = %v", err)
	}
	got, err := os.Readlink(link)
	if err != nil {
		t.Fatal(err)
	}
	if want := filepath.Join(installDir, "java", "v17.0.12"); got != want {
		t.Fatalf("Use(17) target = %q, want %q", got, want)
	}
	current, err := service.CurrentAt(link)
	if err != nil || current != "17.0.12" {
		t.Fatalf("CurrentAt() = %q, %v; want 17.0.12", current, err)
	}

	for _, spec := range []string{"11", "../..", "17.0.1"} {
		if err := service.Use(spec, link); err == nil {
			t.Errorf("Use(%q) succeeded, want error", spec)
		}
	}
	// A failed Use must not move the active link.
	if got, _ := os.Readlink(link); got != filepath.Join(installDir, "java", "v17.0.12") {
		t.Fatalf("link changed after failed Use: %q", got)
	}
}

func TestUninstallResolvesAndRejectsUnsafeOrMissingVersions(t *testing.T) {
	aemHome := t.TempDir()
	t.Setenv("AEM_HOME", aemHome)
	t.Setenv("AEM_JAVA_SYMLINK", "")
	installDir := filepath.Join(aemHome, "sys_installed")
	makeInstalled(t, installDir, "v17.0.1", "v17.0.10", "v21.0.4")
	sentinel := filepath.Join(aemHome, "keep.txt")
	if err := os.WriteFile(sentinel, []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	service := newTestService(t, installDir, platform.Info{OS: "linux", Arch: "amd64"})

	for _, spec := range []string{"../..", "v../../..", "..", "", "11", "17.0.2", "17.0.1/.."} {
		if err := service.Uninstall(spec); err == nil {
			t.Errorf("Uninstall(%q) = nil, want error", spec)
		}
	}
	for _, path := range []string{sentinel, filepath.Join(installDir, "java", "v17.0.1"), filepath.Join(installDir, "java", "v17.0.10")} {
		if _, err := os.Stat(path); err != nil {
			t.Fatalf("%s removed by rejected uninstall: %v", path, err)
		}
	}

	if err := service.Uninstall("17.0.1"); err != nil {
		t.Fatalf("Uninstall(17.0.1) error = %v", err)
	}
	if _, err := os.Stat(filepath.Join(installDir, "java", "v17.0.1")); !os.IsNotExist(err) {
		t.Fatalf("v17.0.1 still present: %v", err)
	}
	if _, err := os.Stat(filepath.Join(installDir, "java", "v17.0.10")); err != nil {
		t.Fatalf("Uninstall(17.0.1) removed v17.0.10: %v", err)
	}
	// A second uninstall of the same spec reports that nothing is installed.
	if err := service.Uninstall("17.0.1"); err == nil || !strings.Contains(err.Error(), "not installed") {
		t.Fatalf("second Uninstall(17.0.1) error = %v, want not-installed error", err)
	}
}

func TestUninstallRefusesActiveVersionResolvedFromMajor(t *testing.T) {
	aemHome := t.TempDir()
	t.Setenv("AEM_HOME", aemHome)
	t.Setenv("AEM_JAVA_SYMLINK", "")
	installDir := filepath.Join(aemHome, "sys_installed")
	makeInstalled(t, installDir, "v17.0.12")
	service := newTestService(t, installDir, platform.Info{OS: "linux", Arch: "amd64"})
	if err := service.Use("17", filepath.Join(aemHome, "current", "java")); err != nil {
		t.Fatal(err)
	}
	current, err := service.CurrentAt("")
	if err != nil || current != "17.0.12" {
		t.Fatalf("CurrentAt(\"\") = %q, %v; want 17.0.12", current, err)
	}
	if got, err := service.GetCurrentJDKVersion(); err != nil || got != "17.0.12" {
		t.Fatalf("GetCurrentJDKVersion() = %q, %v; want 17.0.12", got, err)
	}
	if err := service.Uninstall("17"); err == nil {
		t.Fatal("Uninstall(17) removed the active JDK")
	}
	if _, err := os.Stat(filepath.Join(installDir, "java", "v17.0.12")); err != nil {
		t.Fatalf("active JDK removed: %v", err)
	}
}

func TestCurrentAtMissingLink(t *testing.T) {
	service := newTestService(t, t.TempDir(), platform.Info{OS: "linux", Arch: "amd64"})
	got, err := service.CurrentAt(filepath.Join(t.TempDir(), "missing"))
	if err != nil || got != "" {
		t.Fatalf("CurrentAt(missing) = %q, %v; want empty, nil", got, err)
	}
}

func TestListSortsMultiComponentVersionsNumerically(t *testing.T) {
	aemHome := t.TempDir()
	t.Setenv("AEM_HOME", aemHome)
	t.Setenv("AEM_JAVA_SYMLINK", "")
	installDir := filepath.Join(aemHome, "sys_installed")
	makeInstalled(t, installDir, "v17.0.21.1", "v17.0.9", "v17.0.10", "v8.0.452")
	service := newTestService(t, installDir, platform.Info{OS: "linux", Arch: "amd64"})
	got, err := service.List()
	if err != nil {
		t.Fatal(err)
	}
	want := []string{"   v8.0.452", "   v17.0.9", "   v17.0.10", "   v17.0.21.1"}
	if strings.Join(got, ",") != strings.Join(want, ",") {
		t.Fatalf("List() = %q, want %q", got, want)
	}
}

func TestVersionHelpers(t *testing.T) {
	if compareVersionParts([]int{17, 0, 21, 1}, []int{17, 0, 21}) <= 0 {
		t.Error("17.0.21.1 should sort above 17.0.21")
	}
	if compareVersionParts([]int{17, 0, 9}, []int{17, 0, 10}) >= 0 {
		t.Error("17.0.9 should sort below 17.0.10")
	}
	if compareVersionParts([]int{8}, []int{8}) != 0 {
		t.Error("equal versions should compare equal")
	}
	for _, name := range []string{"zulu17.tar.gz", "zulu17-linux_x64.TAR.GZ", "zulu8.zip"} {
		if err := validateArchiveName(name); err != nil {
			t.Errorf("validateArchiveName(%q) = %v", name, err)
		}
	}
	for _, name := range []string{"", ".", "..", "../evil.tar.gz", "a/b.zip", `a\b.zip`, "C:evil.zip", "evil..tar.gz", "zulu.tgz", "zulu.msi", "zulu"} {
		if err := validateArchiveName(name); err == nil {
			t.Errorf("validateArchiveName(%q) = nil, want error", name)
		}
	}
}
