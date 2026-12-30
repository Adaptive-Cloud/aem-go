package node

import (
	"aem/internal/platform"
	"aem/pkg/logger"
	"archive/tar"
	"bytes"
	"compress/gzip"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"testing"
)

// fakeDist serves a minimal nodejs.org/dist layout for the given versions.
// Each archive contains node-<version>-linux-x64/bin/node.
type fakeDist struct {
	versions []string
	archives map[string][]byte
	// sums overrides the SHASUMS256.txt body per version when set.
	sums map[string][]byte

	mu        sync.Mutex
	requests  []string
	downloads map[string]int
}

func newFakeDist(t *testing.T, versions ...string) *fakeDist {
	d := &fakeDist{
		versions:  versions,
		archives:  map[string][]byte{},
		sums:      map[string][]byte{},
		downloads: map[string]int{},
	}
	for _, v := range versions {
		d.archives[v] = tarGz(t, "node-"+v+"-linux-x64/bin/node", []byte("node "+v))
	}
	return d
}

func (d *fakeDist) archiveName(v string) string { return "node-" + v + "-linux-x64.tar.gz" }

func (d *fakeDist) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	d.mu.Lock()
	d.requests = append(d.requests, r.URL.Path)
	d.mu.Unlock()

	if r.URL.Path == "/dist/" {
		for _, v := range d.versions {
			fmt.Fprintf(w, `<a href="%s/">%s/</a>`+"\n", v, v)
		}
		return
	}
	for _, v := range d.versions {
		switch r.URL.Path {
		case "/dist/" + v:
			fmt.Fprintf(w, `<a href="/dist/%s/%s">archive</a>`, v, d.archiveName(v))
			return
		case "/dist/" + v + "/SHASUMS256.txt":
			if body, ok := d.sums[v]; ok {
				_, _ = w.Write(body)
				return
			}
			_, _ = w.Write(shasums(d.archiveName(v), d.archives[v]))
			return
		case "/dist/" + v + "/" + d.archiveName(v):
			d.mu.Lock()
			d.downloads[v]++
			d.mu.Unlock()
			_, _ = w.Write(d.archives[v])
			return
		}
	}
	http.NotFound(w, r)
}

func (d *fakeDist) downloadCount(v string) int {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.downloads[v]
}

// newTestService returns a service rooted in a fresh AEM_HOME, talking to h.
func newTestService(t *testing.T, h http.Handler, target platform.Info) (*Service, string, string) {
	t.Helper()
	home := t.TempDir()
	t.Setenv("AEM_HOME", home)
	t.Setenv("AEM_NODE_SYMLINK", "")
	installDir := filepath.Join(home, "sys_installed")
	distURL := "http://127.0.0.1:1/dist"
	if h != nil {
		server := httptest.NewServer(h)
		t.Cleanup(server.Close)
		distURL = server.URL + "/dist"
	}
	return newService(logger.New(false), installDir, distURL, target), installDir, home
}

var linuxX64 = platform.Info{OS: "linux", Arch: "amd64"}

func mkInstalled(t *testing.T, installDir string, dirs ...string) {
	t.Helper()
	for _, d := range dirs {
		if err := os.MkdirAll(filepath.Join(installDir, "node", d, "bin"), 0o755); err != nil {
			t.Fatal(err)
		}
	}
}

func installedDirs(t *testing.T, installDir string) []string {
	t.Helper()
	entries, err := os.ReadDir(filepath.Join(installDir, "node"))
	if os.IsNotExist(err) {
		return nil
	}
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, e := range entries {
		names = append(names, e.Name())
	}
	sort.Strings(names)
	return names
}

func assertTmpEmpty(t *testing.T, home string) {
	t.Helper()
	entries, err := os.ReadDir(filepath.Join(home, "tmp"))
	if err != nil && !os.IsNotExist(err) {
		t.Fatal(err)
	}
	if len(entries) != 0 {
		var names []string
		for _, e := range entries {
			names = append(names, e.Name())
		}
		t.Fatalf("staging left behind in tmp: %v", names)
	}
}

func TestInstallMatchesWholeVersionComponents(t *testing.T) {
	remote := []string{"v2.0.0", "v18.2.0", "v18.2.1", "v18.20.8", "v20.1.0", "v20.19.4", "v25.0.0"}
	cases := []struct{ spec, want string }{
		{"18.2", "18.2.1"},
		{"2", "2.0.0"},
		{"20.1", "20.1.0"},
		{"v20", "20.19.4"},
		{"18.20", "18.20.8"},
		{"18.2.0", "18.2.0"},
	}
	for _, tc := range cases {
		t.Run(tc.spec, func(t *testing.T) {
			dist := newFakeDist(t, remote...)
			service, installDir, _ := newTestService(t, dist, linuxX64)
			got, err := service.Install(tc.spec)
			if err != nil || got != tc.want {
				t.Fatalf("Install(%q) = %q, %v; want %q", tc.spec, got, err, tc.want)
			}
			if dirs := installedDirs(t, installDir); len(dirs) != 1 || dirs[0] != "v"+tc.want {
				t.Fatalf("installed dirs = %v, want [v%s]", dirs, tc.want)
			}
		})
	}

	t.Run("no match", func(t *testing.T) {
		dist := newFakeDist(t, remote...)
		service, _, _ := newTestService(t, dist, linuxX64)
		if got, err := service.Install("18.3"); err == nil {
			t.Fatalf("Install(18.3) = %q, want error", got)
		}
	})
}

func TestInstallReusesInstalledVersionWithoutNetwork(t *testing.T) {
	failing := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		t.Errorf("unexpected network request %s", r.URL.Path)
		http.Error(w, "offline", http.StatusNotFound)
	})
	service, installDir, _ := newTestService(t, failing, linuxX64)
	mkInstalled(t, installDir, "v20.9.0", "v20.18.0", "v18.20.8")

	for spec, want := range map[string]string{"20": "20.18.0", "v20.9": "20.9.0", "18": "18.20.8", "20.18.0": "20.18.0"} {
		got, err := service.Install(spec)
		if err != nil || got != want {
			t.Fatalf("Install(%q) = %q, %v; want %q from the local install", spec, got, err, want)
		}
	}
}

func TestInstallDoesNotReuseInstallAcrossComponentBoundary(t *testing.T) {
	dist := newFakeDist(t, "v2.1.0", "v20.18.0")
	service, installDir, _ := newTestService(t, dist, linuxX64)
	mkInstalled(t, installDir, "v20.18.0")

	got, err := service.Install("2")
	if err != nil || got != "2.1.0" {
		t.Fatalf("Install(2) = %q, %v; want 2.1.0", got, err)
	}
	if dist.downloadCount("v2.1.0") != 1 {
		t.Fatalf("v2.1.0 downloads = %d, want 1", dist.downloadCount("v2.1.0"))
	}
}

func TestInstallRejectsChecksumMismatch(t *testing.T) {
	dist := newFakeDist(t, "v20.19.4")
	dist.sums["v20.19.4"] = shasums(dist.archiveName("v20.19.4"), []byte("something else"))
	service, installDir, home := newTestService(t, dist, linuxX64)

	_, err := service.Install("20")
	if err == nil || !strings.Contains(err.Error(), "checksum") {
		t.Fatalf("Install() error = %v, want checksum error", err)
	}
	if dirs := installedDirs(t, installDir); len(dirs) != 0 {
		t.Fatalf("installed dirs after mismatch = %v, want none", dirs)
	}
	assertTmpEmpty(t, home)
}

func TestInstallRejectsMissingChecksumEntry(t *testing.T) {
	for name, body := range map[string][]byte{
		"other file only": shasums("node-v20.19.4-linux-arm64.tar.gz", []byte("x")),
		"empty":           {},
	} {
		t.Run(name, func(t *testing.T) {
			dist := newFakeDist(t, "v20.19.4")
			dist.sums["v20.19.4"] = body
			service, installDir, home := newTestService(t, dist, linuxX64)

			if _, err := service.Install("20"); err == nil {
				t.Fatal("Install() succeeded without a checksum entry for the archive")
			}
			if n := dist.downloadCount("v20.19.4"); n != 0 {
				t.Fatalf("archive downloaded %d times before the checksum lookup failed", n)
			}
			if dirs := installedDirs(t, installDir); len(dirs) != 0 {
				t.Fatalf("installed dirs = %v, want none", dirs)
			}
			assertTmpEmpty(t, home)
		})
	}
}

func TestInstallFailsWhenChecksumListIsUnavailable(t *testing.T) {
	dist := newFakeDist(t, "v20.19.4")
	handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "/SHASUMS256.txt") {
			http.NotFound(w, r)
			return
		}
		dist.ServeHTTP(w, r)
	})
	service, installDir, _ := newTestService(t, handler, linuxX64)
	if _, err := service.Install("20"); err == nil {
		t.Fatal("Install() succeeded without SHASUMS256.txt")
	}
	if dirs := installedDirs(t, installDir); len(dirs) != 0 {
		t.Fatalf("installed dirs = %v, want none", dirs)
	}
}

func TestInstallLeavesNoPartialVersionDirOnExtractionFailure(t *testing.T) {
	dist := newFakeDist(t, "v20.19.4")
	// Two top-level entries: extraction succeeds but the layout is rejected.
	dist.archives["v20.19.4"] = tarGzEntries(t, map[string]string{"a/bin/node": "x", "b/bin/node": "y"})
	service, installDir, home := newTestService(t, dist, linuxX64)

	if _, err := service.Install("20"); err == nil {
		t.Fatal("Install() accepted an archive with two root directories")
	}
	if dirs := installedDirs(t, installDir); len(dirs) != 0 {
		t.Fatalf("installed dirs = %v, want none", dirs)
	}
	assertTmpEmpty(t, home)
}

func TestConcurrentInstallsOfSameVersionBothSucceed(t *testing.T) {
	dist := newFakeDist(t, "v20.19.4")
	service, installDir, home := newTestService(t, dist, linuxX64)
	other := newService(logger.New(false), installDir, service.distURL, linuxX64)

	var wg sync.WaitGroup
	errs := make([]error, 2)
	for i, s := range []*Service{service, other} {
		wg.Add(1)
		go func(i int, s *Service) {
			defer wg.Done()
			_, errs[i] = s.Install("20")
		}(i, s)
	}
	wg.Wait()
	for i, err := range errs {
		if err != nil {
			t.Fatalf("Install #%d error = %v", i, err)
		}
	}
	if _, err := os.Stat(filepath.Join(installDir, "node", "v20.19.4", "bin", "node")); err != nil {
		t.Fatalf("installed executable missing: %v", err)
	}
	assertTmpEmpty(t, home)
}

func TestInstallOnMuslReportsUnsupportedPlatform(t *testing.T) {
	dist := newFakeDist(t, "v20.19.4")
	service, installDir, _ := newTestService(t, dist, platform.Info{OS: "linux", Arch: "amd64", Libc: platform.LibcMusl})
	_, err := service.Install("20")
	if err == nil || !strings.Contains(err.Error(), "musl") {
		t.Fatalf("Install() on musl error = %v, want a musl error", err)
	}
	if n := dist.downloadCount("v20.19.4"); n != 0 {
		t.Fatalf("glibc archive downloaded %d times on musl", n)
	}
	if dirs := installedDirs(t, installDir); len(dirs) != 0 {
		t.Fatalf("installed dirs = %v, want none", dirs)
	}
}

func TestResolveInstalled(t *testing.T) {
	service, installDir, _ := newTestService(t, nil, linuxX64)
	mkInstalled(t, installDir, "v18.2.0", "v18.20.8", "v20.9.0", "v20.19.4", "21.0.0", "not-a-version")
	if err := os.WriteFile(filepath.Join(installDir, "node", "v22.0.0"), nil, 0o644); err != nil {
		t.Fatal(err)
	}

	cases := []struct{ spec, want string }{
		{"18.2", "18.2.0"},
		{"18", "18.20.8"},
		{"v18.20", "18.20.8"},
		{"20", "20.19.4"},
		{"v20.9.0", "20.9.0"},
		{"21", "21.0.0"},
		{"v21.0.0", "21.0.0"},
	}
	for _, tc := range cases {
		got, err := service.ResolveInstalled(tc.spec)
		if err != nil || got != tc.want {
			t.Errorf("ResolveInstalled(%q) = %q, %v; want %q", tc.spec, got, err, tc.want)
		}
	}
	for _, spec := range []string{"2", "1", "18.3", "20.1", "22", "19"} {
		if got, err := service.ResolveInstalled(spec); err == nil {
			t.Errorf("ResolveInstalled(%q) = %q, want not-installed error", spec, got)
		}
	}
	for _, spec := range []string{"", "v", "..", "../..", "20/../..", "lts", "20.x", "/tmp", "not-a-version", "20.", ".20"} {
		if got, err := service.ResolveInstalled(spec); err == nil {
			t.Errorf("ResolveInstalled(%q) = %q, want invalid-version error", spec, got)
		}
	}
}

func TestUseResolvesInstalledVersionPrefix(t *testing.T) {
	service, installDir, home := newTestService(t, nil, linuxX64)
	mkInstalled(t, installDir, "v20.9.0", "v20.19.4")
	link := filepath.Join(home, "links", "node")

	if err := service.Use("20", link); err != nil {
		t.Fatalf("Use(20) error = %v", err)
	}
	target, err := os.Readlink(link)
	if err != nil {
		t.Fatal(err)
	}
	if want := filepath.Join(installDir, "node", "v20.19.4"); target != want {
		t.Fatalf("link target = %q, want %q", target, want)
	}
	for _, spec := range []string{"2", "../..", "21"} {
		if err := service.Use(spec, link); err == nil {
			t.Fatalf("Use(%q) succeeded", spec)
		}
	}
	if current, err := service.CurrentAt(link); err != nil || current != "20.19.4" {
		t.Fatalf("CurrentAt() = %q, %v after failed Use; want 20.19.4", current, err)
	}
}

func TestUninstallRejectsTraversalAndKeepsAEMHome(t *testing.T) {
	service, installDir, home := newTestService(t, nil, linuxX64)
	mkInstalled(t, installDir, "v20.19.4")

	for _, spec := range []string{"..", "../..", "../../..", "v../../..", "20/../../..", "/"} {
		if err := service.Uninstall(spec); err == nil {
			t.Fatalf("Uninstall(%q) returned nil", spec)
		}
	}
	if _, err := os.Stat(filepath.Join(installDir, "node", "v20.19.4")); err != nil {
		t.Fatalf("installed version removed: %v", err)
	}
	if _, err := os.Stat(home); err != nil {
		t.Fatalf("AEM_HOME removed: %v", err)
	}
}

func TestUninstallResolvesPrefixAndErrorsWhenNothingInstalled(t *testing.T) {
	service, installDir, _ := newTestService(t, nil, linuxX64)
	mkInstalled(t, installDir, "v18.2.0", "v18.20.8")

	if err := service.Uninstall("19"); err == nil {
		t.Fatal("Uninstall(19) returned nil with nothing installed for it")
	}
	if err := service.Uninstall("18.2"); err != nil {
		t.Fatalf("Uninstall(18.2) error = %v", err)
	}
	if dirs := installedDirs(t, installDir); len(dirs) != 1 || dirs[0] != "v18.20.8" {
		t.Fatalf("installed dirs = %v, want [v18.20.8]", dirs)
	}
	if err := service.Uninstall("18.2"); err == nil {
		t.Fatal("second Uninstall(18.2) returned nil")
	}
}

func TestUninstallRefusesActiveVersionResolvedFromPrefix(t *testing.T) {
	service, installDir, home := newTestService(t, nil, linuxX64)
	mkInstalled(t, installDir, "v20.19.4")
	link := filepath.Join(home, "current", "node")
	if err := service.Use("20.19.4", link); err != nil {
		t.Fatal(err)
	}
	if err := service.Uninstall("20"); err == nil {
		t.Fatal("Uninstall(20) removed the active version")
	}
	if _, err := os.Stat(filepath.Join(installDir, "node", "v20.19.4")); err != nil {
		t.Fatalf("active version removed: %v", err)
	}
}

func TestCurrentAt(t *testing.T) {
	service, installDir, home := newTestService(t, nil, linuxX64)
	mkInstalled(t, installDir, "v20.19.4", "v18.20.8")

	if got, err := service.CurrentAt(""); err != nil || got != "" {
		t.Fatalf("CurrentAt(\"\") with no link = %q, %v; want empty", got, err)
	}
	if err := service.Use("20", filepath.Join(home, "current", "node")); err != nil {
		t.Fatal(err)
	}
	custom := filepath.Join(home, "custom", "node")
	if err := service.Use("18", custom); err != nil {
		t.Fatal(err)
	}
	if got, err := service.CurrentAt(""); err != nil || got != "20.19.4" {
		t.Fatalf("CurrentAt(default) = %q, %v; want 20.19.4", got, err)
	}
	if got, err := service.CurrentAt(custom); err != nil || got != "18.20.8" {
		t.Fatalf("CurrentAt(custom) = %q, %v; want 18.20.8", got, err)
	}
	if got, err := service.GetCurrentNodeVersion(); err != nil || got != "20.19.4" {
		t.Fatalf("GetCurrentNodeVersion() = %q, %v; want 20.19.4", got, err)
	}
	t.Setenv("AEM_NODE_SYMLINK", custom)
	if got, err := service.GetCurrentNodeVersion(); err != nil || got != "18.20.8" {
		t.Fatalf("GetCurrentNodeVersion() with AEM_NODE_SYMLINK = %q, %v; want 18.20.8", got, err)
	}
}

func TestArchiveFileName(t *testing.T) {
	cases := map[string]string{
		"https://nodejs.org/dist/v20.19.4/node-v20.19.4-linux-x64.tar.gz":     "node-v20.19.4-linux-x64.tar.gz",
		"https://nodejs.org/dist/v20.19.4/node-v20.19.4-win-x64.zip?download": "node-v20.19.4-win-x64.zip",
		"https://nodejs.org/": "",
	}
	for in, want := range cases {
		if got := archiveFileName(in); got != want {
			t.Errorf("archiveFileName(%q) = %q, want %q", in, got, want)
		}
	}
}

func tarGzEntries(t *testing.T, files map[string]string) []byte {
	t.Helper()
	var buffer bytes.Buffer
	gzipWriter := gzip.NewWriter(&buffer)
	writer := tar.NewWriter(gzipWriter)
	names := make([]string, 0, len(files))
	for name := range files {
		names = append(names, name)
	}
	sort.Strings(names)
	for _, name := range names {
		body := files[name]
		if err := writer.WriteHeader(&tar.Header{Name: name, Mode: 0o755, Size: int64(len(body))}); err != nil {
			t.Fatal(err)
		}
		if _, err := writer.Write([]byte(body)); err != nil {
			t.Fatal(err)
		}
	}
	if err := writer.Close(); err != nil {
		t.Fatal(err)
	}
	if err := gzipWriter.Close(); err != nil {
		t.Fatal(err)
	}
	return buffer.Bytes()
}
