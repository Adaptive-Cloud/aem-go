package checksum

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

const (
	helloSHA256 = "2cf24dba5fb0a30e26e83b2ac5b9e29e1b161e5c1fa7425e73043362938b9824"
	helloSHA1   = "aaf4c61ddcc5e8a2dabede0f3b482cd9aea9434d"
)

func writeTemp(t *testing.T, content string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "file.bin")
	if err := os.WriteFile(path, []byte(content), 0644); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestSum(t *testing.T) {
	path := writeTemp(t, "hello")
	if got, err := Sum(path, SHA256); err != nil || got != helloSHA256 {
		t.Fatalf("Sum(sha256) = %q, %v", got, err)
	}
	if got, err := Sum(path, SHA1); err != nil || got != helloSHA1 {
		t.Fatalf("Sum(sha1) = %q, %v", got, err)
	}
	if _, err := Sum(path, Algorithm("md5")); err == nil {
		t.Fatal("Sum accepted an unsupported algorithm")
	}
	if _, err := Sum(filepath.Join(t.TempDir(), "missing"), SHA256); err == nil {
		t.Fatal("Sum succeeded for a missing file")
	}
}

func TestVerifyFile(t *testing.T) {
	path := writeTemp(t, "hello")
	if err := VerifyFile(path, SHA256, strings.ToUpper(helloSHA256)); err != nil {
		t.Fatalf("VerifyFile with an uppercase digest failed: %v", err)
	}
	if err := VerifyFile(path, SHA1, helloSHA1); err != nil {
		t.Fatalf("VerifyFile(sha1) failed: %v", err)
	}

	wrong := strings.Repeat("0", 64)
	err := VerifyFile(path, SHA256, wrong)
	if err == nil {
		t.Fatal("VerifyFile accepted a mismatching digest")
	}
	for _, want := range []string{path, wrong, helloSHA256} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("mismatch error %q does not mention %q", err, want)
		}
	}

	if err := VerifyFile(path, SHA256, ""); err == nil {
		t.Fatal("VerifyFile accepted an empty digest")
	}
	if err := VerifyFile(path, SHA256, "abc"); err == nil {
		t.Fatal("VerifyFile accepted a truncated digest")
	}
}

func TestParse(t *testing.T) {
	data := []byte("# comment\r\n" +
		strings.Repeat("a", 64) + "  other.tar.gz\r\n" +
		strings.ToUpper(helloSHA256) + " *aem_1.2.3_linux_amd64.tar.gz\n" +
		helloSHA1 + "  ./dist/tool.zip\n" +
		"not-a-hex-digest  broken.zip\n" +
		"\n")

	tests := map[string]string{
		"aem_1.2.3_linux_amd64.tar.gz": helloSHA256,
		"other.tar.gz":                 strings.Repeat("a", 64),
		"dist/tool.zip":                helloSHA1,
		"./dist/tool.zip":              helloSHA1,
	}
	for name, want := range tests {
		got, err := Parse(data, name)
		if err != nil || got != want {
			t.Errorf("Parse(%q) = %q, %v; want %q", name, got, err, want)
		}
	}

	for _, name := range []string{"missing.tar.gz", "broken.zip", "other.tar", ""} {
		if got, err := Parse(data, name); err == nil {
			t.Errorf("Parse(%q) = %q, want an error", name, got)
		}
	}
}
