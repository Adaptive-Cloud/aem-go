package selfupdate

import (
	"aem/pkg/logger"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestValidateReleaseTag(t *testing.T) {
	for _, tag := range []string{"v1.2.3", "1.2.3", "v0.0.1-rc.1", "v10.20.30-beta-2"} {
		if err := validateReleaseTag(tag); err != nil {
			t.Errorf("validateReleaseTag(%q) = %v, want nil", tag, err)
		}
	}
	for _, tag := range []string{
		"", "v1", "v1.2", "latest", "v1.2.3/../../etc", "../v1.2.3", "v1.2.3\\..\\x",
		"v1.2.3+build", "v1.2.3-", "v01.2.3", " v1.2.3", "v1.2.3\n",
	} {
		if err := validateReleaseTag(tag); err == nil {
			t.Errorf("validateReleaseTag(%q) succeeded, want an error", tag)
		}
	}
}

func TestValidateAssetName(t *testing.T) {
	if err := validateAssetName("aem_1.2.3_linux_amd64.tar.gz"); err != nil {
		t.Errorf("valid asset name rejected: %v", err)
	}
	for _, name := range []string{"", ".", "..", "../checksums.txt", "dir/aem.tar.gz", `dir\aem.zip`, "C:aem.zip"} {
		if err := validateAssetName(name); err == nil {
			t.Errorf("validateAssetName(%q) succeeded, want an error", name)
		}
	}
}

func TestValidateAssetURL(t *testing.T) {
	production := NewService(logger.New(false), t.TempDir())
	allowed := []string{
		"https://github.com/Adaptive-Cloud/aem-go/releases/download/v1.2.3/checksums.txt",
		"https://objects.githubusercontent.com/github-production-release-asset/1/2",
	}
	for _, raw := range allowed {
		if err := production.validateAssetURL(raw); err != nil {
			t.Errorf("validateAssetURL(%q) = %v, want nil", raw, err)
		}
	}
	rejected := []string{
		"http://github.com/Adaptive-Cloud/aem-go/releases/download/v1.2.3/checksums.txt",
		"https://evil.example.com/aem.tar.gz",
		"https://github.com.evil.example/aem.tar.gz",
		"https://user:pass@github.com/aem.tar.gz",
		"file:///tmp/aem.tar.gz",
		"/relative/path",
		"",
	}
	for _, raw := range rejected {
		if err := production.validateAssetURL(raw); err == nil {
			t.Errorf("validateAssetURL(%q) succeeded, want an error", raw)
		}
	}

	custom := NewService(logger.New(false), t.TempDir(), WithAPIBaseURL("http://127.0.0.1:8080"))
	if err := custom.validateAssetURL("http://127.0.0.1:8080/dl/aem.tar.gz"); err != nil {
		t.Errorf("asset on the configured API origin rejected: %v", err)
	}
	if err := custom.validateAssetURL("http://127.0.0.1:9090/dl/aem.tar.gz"); err == nil {
		t.Error("asset on a different port of the configured host accepted")
	}
}

// releaseServer serves one release whose JSON is produced by body.
func releaseServer(t *testing.T, body func(base string) string) *httptest.Server {
	t.Helper()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/repos/aem/aem/releases/latest" {
			io.WriteString(w, body("http://"+r.Host))
			return
		}
		t.Errorf("unexpected request to %s", r.URL.Path)
		http.NotFound(w, r)
	}))
	t.Cleanup(server.Close)
	return server
}

func TestCheckRejectsTraversalTag(t *testing.T) {
	server := releaseServer(t, func(base string) string {
		return `{"tag_name": "v1.2.3/../../../outside", "assets": []}`
	})
	service := newTestService(t, server)
	if _, err := service.Check("1.0.0", ""); err == nil || !strings.Contains(err.Error(), "semantic version") {
		t.Fatalf("Check error = %v, want a tag validation error", err)
	}
}

func TestApplyRejectsTraversalTagWithoutTouchingDisk(t *testing.T) {
	tempDir := t.TempDir()
	outside := filepath.Join(tempDir, "keep")
	if err := os.MkdirAll(outside, 0755); err != nil {
		t.Fatal(err)
	}
	service := NewService(logger.New(false), filepath.Join(tempDir, "tmp"))
	release := &Release{Tag: "v../../keep", Version: "../../keep", Assets: map[string]string{}}
	if err := service.Apply(release, writeFakeExecutable(t)); err == nil {
		t.Fatal("Apply accepted a traversal tag")
	}
	if _, err := os.Stat(outside); err != nil {
		t.Fatalf("directory outside the staging area was removed: %v", err)
	}
}

func TestUpdateRejectsUntrustedAssetHost(t *testing.T) {
	server := releaseServer(t, func(base string) string {
		name := testAssetName("1.2.3")
		return fmt.Sprintf(`{
  "tag_name": "v1.2.3",
  "assets": [
    {"name": %q, "browser_download_url": "http://evil.example.invalid/%s"},
    {"name": "checksums.txt", "browser_download_url": %q}
  ]
}`, name, name, base+"/dl/checksums.txt")
	})
	service := newTestService(t, server)
	exe := writeFakeExecutable(t)

	if _, err := service.Update("1.0.0", "", exe, false); err == nil || !strings.Contains(err.Error(), "asset URL") {
		t.Fatalf("Update error = %v, want an asset URL error", err)
	}
	installed, _ := os.ReadFile(exe)
	if string(installed) != "old aem build" {
		t.Fatal("a rejected update must leave the executable intact")
	}
}

func TestFetchReleaseIgnoresAssetsWithPathSeparators(t *testing.T) {
	server := releaseServer(t, func(base string) string {
		return fmt.Sprintf(`{
  "tag_name": "v1.2.3",
  "assets": [
    {"name": "../checksums.txt", "browser_download_url": %q},
    {"name": "checksums.txt", "browser_download_url": %q}
  ]
}`, base+"/evil", base+"/dl/checksums.txt")
	})
	service := newTestService(t, server)
	check, err := service.Check("1.0.0", "")
	if err != nil {
		t.Fatalf("Check error = %v", err)
	}
	if _, ok := check.Release.Assets["../checksums.txt"]; ok {
		t.Error("an asset name with a path separator was kept")
	}
	if _, ok := check.Release.Assets["checksums.txt"]; !ok {
		t.Error("the valid checksums.txt asset was dropped")
	}
}

func TestVerifyChecksumMissingEntry(t *testing.T) {
	path := filepath.Join(t.TempDir(), "aem.tar.gz")
	if err := os.WriteFile(path, []byte("data"), 0644); err != nil {
		t.Fatal(err)
	}
	err := verifyChecksum(path, []byte(strings.Repeat("0", 64)+"  other.tar.gz\n"), "aem.tar.gz")
	if err == nil || !strings.Contains(err.Error(), "no checksum found") {
		t.Fatalf("verifyChecksum error = %v, want a missing-entry error", err)
	}
	err = verifyChecksum(path, []byte(strings.Repeat("0", 64)+"  aem.tar.gz\n"), "aem.tar.gz")
	if err == nil || !strings.Contains(err.Error(), "checksum verification failed") {
		t.Fatalf("verifyChecksum error = %v, want a mismatch error", err)
	}
}
