package java

import (
	"aem/internal/platform"
	"aem/pkg/logger"
	"archive/zip"
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
)

// fakeAzul serves a metadata endpoint at /packages/ and archives below
// /files/. respond decides the metadata body for each query.
type fakeAzul struct {
	t         *testing.T
	server    *httptest.Server
	respond   func(query url.Values) []map[string]any
	mu        sync.Mutex
	queries   []url.Values
	downloads map[string]int
	files     map[string][]byte
}

func newFakeAzul(t *testing.T, respond func(query url.Values) []map[string]any) *fakeAzul {
	t.Helper()
	f := &fakeAzul{t: t, respond: respond, downloads: map[string]int{}, files: map[string][]byte{}}
	f.server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		f.mu.Lock()
		defer f.mu.Unlock()
		switch {
		case r.URL.Path == "/packages/":
			f.queries = append(f.queries, r.URL.Query())
			_ = json.NewEncoder(w).Encode(f.respond(r.URL.Query()))
		case strings.HasPrefix(r.URL.Path, "/files/"):
			name := strings.TrimPrefix(r.URL.Path, "/files/")
			data, ok := f.files[name]
			if !ok {
				http.NotFound(w, r)
				return
			}
			f.downloads[name]++
			_, _ = w.Write(data)
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(f.server.Close)
	return f
}

func (f *fakeAzul) pkg(name string, version []int, hash string, extra map[string]any) map[string]any {
	entry := map[string]any{
		"name":         name,
		"download_url": f.server.URL + "/files/" + name,
		"java_version": version,
		"sha256_hash":  hash,
	}
	for k, v := range extra {
		entry[k] = v
	}
	return entry
}

func installEnv(t *testing.T) (aemHome, installDir string) {
	t.Helper()
	aemHome = t.TempDir()
	t.Setenv("AEM_HOME", aemHome)
	t.Setenv("AEM_JAVA_SYMLINK", "")
	return aemHome, filepath.Join(aemHome, "sys_installed")
}

func assertNoStaging(t *testing.T, aemHome string) {
	t.Helper()
	entries, err := os.ReadDir(filepath.Join(aemHome, "tmp"))
	if err != nil && !os.IsNotExist(err) {
		t.Fatal(err)
	}
	if len(entries) != 0 {
		t.Fatalf("staging left behind in tmp: %v", entries)
	}
}

func TestInstallSelectsNewestMatchingGlibcNonCracPackage(t *testing.T) {
	aemHome, installDir := installEnv(t)
	good := jdkTarGz(t, "zulu17.0.1/bin/java", []byte("good"))
	var fake *fakeAzul
	fake = newFakeAzul(t, func(q url.Values) []map[string]any {
		if q.Get("crac_supported") != "false" {
			t.Errorf("crac_supported = %q, want false", q.Get("crac_supported"))
		}
		return []map[string]any{
			// Unsorted on purpose; none of these must win.
			fake.pkg("old.tar.gz", []int{17, 0, 1}, sha256Hex(good), map[string]any{"lib_c_type": "glibc"}),
			fake.pkg("tenth.tar.gz", []int{17, 0, 10}, sha256Hex(good), map[string]any{"lib_c_type": "glibc"}),
			fake.pkg("crac.tar.gz", []int{17, 0, 1, 1, 1}, sha256Hex(good), map[string]any{"lib_c_type": "glibc", "crac_supported": true}),
			fake.pkg("musl.tar.gz", []int{17, 0, 1, 9}, sha256Hex(good), map[string]any{"lib_c_type": "musl"}),
			fake.pkg("zulu-linux_musl_x64.tar.gz", []int{17, 0, 1, 8}, sha256Hex(good), nil),
			fake.pkg("new.tar.gz", []int{17, 0, 1, 2}, sha256Hex(good), map[string]any{"lib_c_type": "glibc"}),
		}
	})
	fake.files["new.tar.gz"] = good

	service := newService(logger.New(false), installDir, fake.server.URL+"/packages/", platform.Info{OS: "linux", Arch: "amd64", Libc: platform.LibcGNU})
	got, err := service.Install("17.0.1")
	if err != nil || got != "v17.0.1.2" {
		t.Fatalf("Install(17.0.1) = %q, %v; want v17.0.1.2", got, err)
	}
	if fake.downloads["new.tar.gz"] != 1 || len(fake.downloads) != 1 {
		t.Fatalf("downloads = %v, want only new.tar.gz", fake.downloads)
	}
	if _, err := os.Stat(filepath.Join(installDir, "java", "v17.0.1.2", "bin", "java")); err != nil {
		t.Fatalf("installed JDK missing: %v", err)
	}
	assertNoStaging(t, aemHome)
}

func TestInstallMuslArm64Query(t *testing.T) {
	_, installDir := installEnv(t)
	archive := jdkTarGz(t, "zulu/bin/java", []byte("java"))
	var fake *fakeAzul
	fake = newFakeAzul(t, func(q url.Values) []map[string]any {
		for key, want := range map[string]string{"os": "linux_musl", "arch": "aarch64", "archive_type": "tar.gz", "java_version": "21"} {
			if got := q.Get(key); got != want {
				t.Errorf("%s = %q, want %q", key, got, want)
			}
		}
		return []map[string]any{
			fake.pkg("glibc.tar.gz", []int{21, 0, 9}, sha256Hex(archive), map[string]any{"lib_c_type": "glibc"}),
			fake.pkg("musl.tar.gz", []int{21, 0, 5}, sha256Hex(archive), map[string]any{"lib_c_type": "musl"}),
		}
	})
	fake.files["musl.tar.gz"] = archive
	service := newService(logger.New(false), installDir, fake.server.URL+"/packages/", platform.Info{OS: "linux", Arch: "arm64", Libc: platform.LibcMusl})
	got, err := service.Install("21")
	if err != nil || got != "v21.0.5" {
		t.Fatalf("Install(21) = %q, %v; want v21.0.5", got, err)
	}
}

func TestInstallFallsBackWhenLatestHasNoMatch(t *testing.T) {
	_, installDir := installEnv(t)
	archive := jdkZip(t, "zulu/bin/java.exe", []byte("java"))
	var fake *fakeAzul
	fake = newFakeAzul(t, func(q url.Values) []map[string]any {
		if q.Get("archive_type") != "zip" || q.Get("os") != "windows" || q.Get("arch") != "x64" {
			t.Errorf("windows query = %v", q)
		}
		if q.Get("latest") == "true" {
			return []map[string]any{}
		}
		return []map[string]any{fake.pkg("pinned.zip", []int{17, 0, 12}, sha256Hex(archive), nil)}
	})
	fake.files["pinned.zip"] = archive
	service := newService(logger.New(false), installDir, fake.server.URL+"/packages/", platform.Info{OS: "windows", Arch: "amd64"})
	got, err := service.Install("17.0.12")
	if err != nil || got != "v17.0.12" {
		t.Fatalf("Install(17.0.12) = %q, %v; want v17.0.12", got, err)
	}
	if len(fake.queries) != 2 || fake.queries[0].Get("latest") != "true" || fake.queries[1].Get("latest") != "" {
		t.Fatalf("queries = %v, want latest=true then no latest", fake.queries)
	}
}

func TestInstallRejectsChecksumMismatch(t *testing.T) {
	aemHome, installDir := installEnv(t)
	archive := jdkTarGz(t, "zulu/bin/java", []byte("java"))
	var fake *fakeAzul
	fake = newFakeAzul(t, func(q url.Values) []map[string]any {
		return []map[string]any{fake.pkg("zulu.tar.gz", []int{17, 0, 12}, strings.Repeat("ab", 32), nil)}
	})
	fake.files["zulu.tar.gz"] = archive
	service := newService(logger.New(false), installDir, fake.server.URL+"/packages/", platform.Info{OS: "linux", Arch: "amd64"})
	_, err := service.Install("17")
	if err == nil || !strings.Contains(err.Error(), "verification") {
		t.Fatalf("Install() error = %v, want checksum verification error", err)
	}
	if _, err := os.Stat(filepath.Join(installDir, "java", "v17.0.12")); !os.IsNotExist(err) {
		t.Fatalf("unverified JDK was installed: %v", err)
	}
	assertNoStaging(t, aemHome)
}

func TestInstallRejectsMissingHashAndUnsafeNames(t *testing.T) {
	archive := jdkTarGz(t, "zulu/bin/java", []byte("java"))
	for name, entry := range map[string]func(f *fakeAzul) map[string]any{
		"missing hash": func(f *fakeAzul) map[string]any { return f.pkg("zulu.tar.gz", []int{17, 0, 12}, "", nil) },
		"traversal": func(f *fakeAzul) map[string]any {
			return f.pkg("../../evil.tar.gz", []int{17, 0, 12}, sha256Hex(archive), nil)
		},
		"empty name": func(f *fakeAzul) map[string]any { return f.pkg("", []int{17, 0, 12}, sha256Hex(archive), nil) },
		"bad suffix": func(f *fakeAzul) map[string]any { return f.pkg("zulu.msi", []int{17, 0, 12}, sha256Hex(archive), nil) },
	} {
		t.Run(name, func(t *testing.T) {
			aemHome, installDir := installEnv(t)
			var fake *fakeAzul
			fake = newFakeAzul(t, func(url.Values) []map[string]any { return []map[string]any{entry(fake)} })
			fake.files["zulu.tar.gz"] = archive
			service := newService(logger.New(false), installDir, fake.server.URL+"/packages/", platform.Info{OS: "linux", Arch: "amd64"})
			if _, err := service.Install("17"); err == nil {
				t.Fatal("Install() succeeded, want error")
			}
			if len(fake.downloads) != 0 {
				t.Fatalf("archive downloaded before metadata validation: %v", fake.downloads)
			}
			if _, err := os.Stat(filepath.Join(aemHome, "tmp")); err == nil {
				assertNoStaging(t, aemHome)
			}
		})
	}
}

func TestInstallRejectsInvalidSpec(t *testing.T) {
	_, installDir := installEnv(t)
	service := newService(logger.New(false), installDir, "http://127.0.0.1:1/packages/", platform.Info{OS: "linux", Arch: "amd64"})
	for _, spec := range []string{"", "../..", "17-ea", "latest"} {
		if _, err := service.Install(spec); err == nil {
			t.Errorf("Install(%q) succeeded, want error", spec)
		}
	}
}

func TestInstallReusesInstalledMatchOnComponentBoundary(t *testing.T) {
	_, installDir := installEnv(t)
	makeInstalled(t, installDir, "v17.0.10")
	archive := jdkTarGz(t, "zulu/bin/java", []byte("java"))
	var fake *fakeAzul
	fake = newFakeAzul(t, func(url.Values) []map[string]any {
		return []map[string]any{fake.pkg("one.tar.gz", []int{17, 0, 1}, sha256Hex(archive), nil)}
	})
	fake.files["one.tar.gz"] = archive
	service := newService(logger.New(false), installDir, fake.server.URL+"/packages/", platform.Info{OS: "linux", Arch: "amd64"})
	got, err := service.Install("17.0.1")
	if err != nil || got != "v17.0.1" {
		t.Fatalf("Install(17.0.1) with v17.0.10 installed = %q, %v; want fresh v17.0.1", got, err)
	}
	if fake.downloads["one.tar.gz"] != 1 {
		t.Fatalf("downloads = %v", fake.downloads)
	}
}

func jdkZip(t *testing.T, name string, contents []byte) []byte {
	t.Helper()
	var buffer bytes.Buffer
	writer := zip.NewWriter(&buffer)
	file, err := writer.Create(name)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := file.Write(contents); err != nil {
		t.Fatal(err)
	}
	if err := writer.Close(); err != nil {
		t.Fatal(err)
	}
	return buffer.Bytes()
}
