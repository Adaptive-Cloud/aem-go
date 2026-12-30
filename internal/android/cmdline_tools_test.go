package android

import (
	"archive/zip"
	"bytes"
	"crypto/sha1" // #nosec G505 -- matches the digest type Google publishes.
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync/atomic"
	"testing"

	"aem/pkg/logger"
)

// cmdlineToolsZip builds a minimal command-line tools archive with the
// layout Google ships (cmdline-tools/bin/sdkmanager).
func cmdlineToolsZip(t *testing.T, marker string) []byte {
	t.Helper()
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	for name, content := range map[string]string{
		"cmdline-tools/bin/sdkmanager":     "#!/bin/sh\necho " + marker + "\n",
		"cmdline-tools/bin/sdkmanager.bat": "@echo " + marker + "\r\n",
		"cmdline-tools/source.properties":  "Pkg.Revision=" + marker + "\n",
	} {
		w, err := zw.Create(name)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := w.Write([]byte(content)); err != nil {
			t.Fatal(err)
		}
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

type repoArchive struct {
	major        int
	file         string
	checksumAttr string // e.g. ` type="sha1"`; empty for repository2-1.xml style
	checksum     string // omitted from the XML when empty
}

func repositoryManifest(archives ...repoArchive) string {
	var b strings.Builder
	b.WriteString(`<?xml version="1.0" encoding="UTF-8"?>
<sdk:sdk-repository xmlns:sdk="http://schemas.android.com/sdk/android/repo/repository2/01">
`)
	for _, a := range archives {
		checksumElem := ""
		if a.checksum != "" {
			checksumElem = fmt.Sprintf("<checksum%s>%s</checksum>", a.checksumAttr, a.checksum)
		}
		fmt.Fprintf(&b, `  <remotePackage path="cmdline-tools;latest">
    <revision><major>%d</major><minor>0</minor></revision>
    <display-name>Android SDK Command-line Tools (latest)</display-name>
    <archives>
      <archive>
        <complete>
          <size>1</size>
          %s
          <url>%s</url>
        </complete>
        <host-os>linux</host-os>
      </archive>
    </archives>
  </remotePackage>
`, a.major, checksumElem, a.file)
	}
	b.WriteString("</sdk:sdk-repository>\n")
	return b.String()
}

type fakeRepository struct {
	server   *httptest.Server
	manifest string
	files    map[string][]byte
	hits     map[string]*atomic.Int32
}

func newFakeRepository(t *testing.T, files map[string][]byte) *fakeRepository {
	t.Helper()
	repo := &fakeRepository{files: files, hits: map[string]*atomic.Int32{}}
	for name := range files {
		repo.hits[name] = &atomic.Int32{}
	}
	repo.server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		name := strings.TrimPrefix(r.URL.Path, "/android/repository/")
		if name == "repository2-1.xml" {
			_, _ = w.Write([]byte(repo.manifest))
			return
		}
		data, ok := repo.files[name]
		if !ok {
			http.NotFound(w, r)
			return
		}
		repo.hits[name].Add(1)
		_, _ = w.Write(data)
	}))
	t.Cleanup(repo.server.Close)
	return repo
}

func (r *fakeRepository) manifestURL() string {
	return r.server.URL + "/android/repository/repository2-1.xml"
}

func newTestService(t *testing.T, repo *fakeRepository) (*Service, string, string) {
	t.Helper()
	aemHome := t.TempDir()
	t.Setenv("AEM_HOME", aemHome)
	sdkRoot := filepath.Join(t.TempDir(), "sdk")
	t.Setenv("ANDROID_HOME", sdkRoot)
	t.Setenv("ANDROID_SDK_ROOT", "")
	service := NewService(logger.New(false), filepath.Join(aemHome, "sys_installed"))
	service.repositoryURL = repo.manifestURL()
	service.hostOS = "linux"
	return service, sdkRoot, aemHome
}

func sha1Hex(data []byte) string {
	sum := sha1.Sum(data) // #nosec G401 -- test fixture digest.
	return hex.EncodeToString(sum[:])
}

func sha256Hex(data []byte) string {
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}

func assertNoLeftovers(t *testing.T, aemHome, sdkRoot string) {
	t.Helper()
	entries, err := os.ReadDir(filepath.Join(aemHome, "tmp"))
	if err != nil && !os.IsNotExist(err) {
		t.Fatal(err)
	}
	if len(entries) != 0 {
		t.Errorf("temporary directory not cleaned up: %v", entries)
	}
	matches, err := filepath.Glob(filepath.Join(sdkRoot, "cmdline-tools", ".aem-staging-*"))
	if err != nil {
		t.Fatal(err)
	}
	if len(matches) != 0 {
		t.Errorf("staging directories left behind: %v", matches)
	}
}

func TestEnsureCommandLineToolsVerifiesBareSHA1Checksum(t *testing.T) {
	archive := cmdlineToolsZip(t, "new")
	old := cmdlineToolsZip(t, "old")
	repo := newFakeRepository(t, map[string][]byte{
		"commandlinetools-linux-2_latest.zip": archive,
		"commandlinetools-linux-1_latest.zip": old,
	})
	repo.manifest = repositoryManifest(
		repoArchive{major: 1, file: "commandlinetools-linux-1_latest.zip", checksum: sha1Hex(old)},
		repoArchive{major: 2, file: "commandlinetools-linux-2_latest.zip", checksum: strings.ToUpper(sha1Hex(archive))},
	)
	service, sdkRoot, aemHome := newTestService(t, repo)

	if err := service.ensureCommandLineTools(sdkRoot); err != nil {
		t.Fatalf("ensureCommandLineTools() error = %v", err)
	}
	if got := repo.hits["commandlinetools-linux-2_latest.zip"].Load(); got != 1 {
		t.Fatalf("newest archive downloaded %d times, want 1", got)
	}
	if got := repo.hits["commandlinetools-linux-1_latest.zip"].Load(); got != 0 {
		t.Fatalf("older archive downloaded %d times, want 0", got)
	}
	data, err := os.ReadFile(filepath.Join(sdkRoot, "cmdline-tools", "latest", "source.properties"))
	if err != nil || !strings.Contains(string(data), "new") {
		t.Fatalf("installed tools = %q, %v; want the newest revision", data, err)
	}
	info, err := os.Stat(service.sdkManagerPath(sdkRoot))
	if err != nil {
		t.Fatalf("sdkmanager missing: %v", err)
	}
	if runtime.GOOS != "windows" && info.Mode().Perm()&0o100 == 0 {
		t.Errorf("sdkmanager mode = %v, want executable", info.Mode())
	}
	assertNoLeftovers(t, aemHome, sdkRoot)
}

func TestEnsureCommandLineToolsVerifiesTypedSHA256Checksum(t *testing.T) {
	archive := cmdlineToolsZip(t, "sha256")
	repo := newFakeRepository(t, map[string][]byte{"tools.zip": archive})
	repo.manifest = repositoryManifest(repoArchive{major: 1, file: "tools.zip", checksumAttr: ` type="sha-256"`, checksum: sha256Hex(archive)})
	service, sdkRoot, aemHome := newTestService(t, repo)

	if err := service.ensureCommandLineTools(sdkRoot); err != nil {
		t.Fatalf("ensureCommandLineTools() error = %v", err)
	}
	if !service.fs.Exists(service.sdkManagerPath(sdkRoot)) {
		t.Fatal("sdkmanager was not installed")
	}
	assertNoLeftovers(t, aemHome, sdkRoot)
}

func TestEnsureCommandLineToolsRejectsChecksumMismatch(t *testing.T) {
	archive := cmdlineToolsZip(t, "tampered")
	repo := newFakeRepository(t, map[string][]byte{"tools.zip": archive})
	repo.manifest = repositoryManifest(repoArchive{major: 1, file: "tools.zip", checksumAttr: ` type="sha1"`, checksum: sha1Hex([]byte("something else"))})
	service, sdkRoot, aemHome := newTestService(t, repo)

	err := service.ensureCommandLineTools(sdkRoot)
	if err == nil {
		t.Fatal("ensureCommandLineTools() accepted an archive with the wrong checksum")
	}
	if !strings.Contains(err.Error(), "checksum mismatch") {
		t.Errorf("error = %v, want a checksum mismatch", err)
	}
	if service.fs.Exists(filepath.Join(sdkRoot, "cmdline-tools", "latest")) {
		t.Fatal("unverified command-line tools were installed")
	}
	assertNoLeftovers(t, aemHome, sdkRoot)
}

func TestEnsureCommandLineToolsRequiresPublishedChecksum(t *testing.T) {
	archive := cmdlineToolsZip(t, "unsigned")
	repo := newFakeRepository(t, map[string][]byte{"tools.zip": archive})
	repo.manifest = repositoryManifest(repoArchive{major: 1, file: "tools.zip"})
	service, sdkRoot, _ := newTestService(t, repo)

	if err := service.ensureCommandLineTools(sdkRoot); err == nil {
		t.Fatal("ensureCommandLineTools() installed an archive without a checksum")
	}
	if got := repo.hits["tools.zip"].Load(); got != 0 {
		t.Fatalf("archive downloaded %d times, want 0", got)
	}
}

func TestEnsureCommandLineToolsReplacesIncompleteInstall(t *testing.T) {
	archive := cmdlineToolsZip(t, "fresh")
	repo := newFakeRepository(t, map[string][]byte{"tools.zip": archive})
	repo.manifest = repositoryManifest(repoArchive{major: 1, file: "tools.zip", checksum: sha1Hex(archive)})
	service, sdkRoot, aemHome := newTestService(t, repo)

	stale := filepath.Join(sdkRoot, "cmdline-tools", "latest", "stale.txt")
	if err := os.MkdirAll(filepath.Dir(stale), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(stale, []byte("stale"), 0o644); err != nil {
		t.Fatal(err)
	}

	if err := service.ensureCommandLineTools(sdkRoot); err != nil {
		t.Fatalf("ensureCommandLineTools() error = %v", err)
	}
	if service.fs.Exists(stale) {
		t.Error("stale command-line tools content was kept")
	}
	if !service.fs.Exists(service.sdkManagerPath(sdkRoot)) {
		t.Fatal("sdkmanager was not installed")
	}
	assertNoLeftovers(t, aemHome, sdkRoot)
}

func TestReplaceDirRestoresPreviousOnFailure(t *testing.T) {
	root := t.TempDir()
	target := filepath.Join(root, "latest")
	if err := os.MkdirAll(target, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(target, "keep.txt"), []byte("keep"), 0o644); err != nil {
		t.Fatal(err)
	}

	// The source does not exist, so the final rename fails.
	err := replaceDir(filepath.Join(root, "missing"), target, filepath.Join(root, "backup"))
	if err == nil {
		t.Fatal("replaceDir() succeeded with a missing source")
	}
	if _, statErr := os.Stat(filepath.Join(target, "keep.txt")); statErr != nil {
		t.Fatalf("previous install was not restored: %v", statErr)
	}
}

func TestParseArchiveChecksum(t *testing.T) {
	tests := []struct {
		in      archiveChecksum
		algo    string
		wantErr bool
	}{
		{archiveChecksum{Value: " ABCDEF \n"}, "sha1", false},
		{archiveChecksum{Type: "sha1", Value: "abc"}, "sha1", false},
		{archiveChecksum{Type: "SHA-256", Value: "abc"}, "sha256", false},
		{archiveChecksum{Type: "sha256", Value: "abc"}, "sha256", false},
		{archiveChecksum{Type: "md5", Value: "abc"}, "", true},
		{archiveChecksum{Type: "sha1", Value: "  "}, "", true},
	}
	for _, tt := range tests {
		algo, digest, err := parseArchiveChecksum(tt.in)
		if (err != nil) != tt.wantErr {
			t.Errorf("parseArchiveChecksum(%+v) error = %v, wantErr %v", tt.in, err, tt.wantErr)
			continue
		}
		if !tt.wantErr && (string(algo) != tt.algo || digest != strings.ToLower(strings.TrimSpace(tt.in.Value))) {
			t.Errorf("parseArchiveChecksum(%+v) = %q, %q", tt.in, algo, digest)
		}
	}
}

func TestResolveArchiveURL(t *testing.T) {
	base, err := url.Parse(androidRepositoryURL)
	if err != nil {
		t.Fatal(err)
	}
	got, err := resolveArchiveURL(base, "commandlinetools-linux-1_latest.zip")
	if err != nil || got != "https://dl.google.com/android/repository/commandlinetools-linux-1_latest.zip" {
		t.Fatalf("resolveArchiveURL() = %q, %v", got, err)
	}
	for _, ref := range []string{"https://evil.example/tools.zip", "http://dl.google.com/android/repository/tools.zip", "//evil.example/tools.zip"} {
		if got, err := resolveArchiveURL(base, ref); err == nil {
			t.Errorf("resolveArchiveURL(%q) = %q, want an error", ref, got)
		}
	}
}
