package archiver

import (
	"aem/pkg/logger"
	"archive/tar"
	"archive/zip"
	"compress/gzip"
	"os"
	"path/filepath"
	"runtime"
	"testing"
)

type tarEntry struct {
	header tar.Header
	body   string
}

func file(name string, mode int64, body string) tarEntry {
	return tarEntry{header: tar.Header{Name: name, Mode: mode, Typeflag: tar.TypeReg, Size: int64(len(body))}, body: body}
}

func dir(name string, mode int64) tarEntry {
	return tarEntry{header: tar.Header{Name: name, Mode: mode, Typeflag: tar.TypeDir}}
}

func symlink(name, target string) tarEntry {
	return tarEntry{header: tar.Header{Name: name, Linkname: target, Mode: 0o777, Typeflag: tar.TypeSymlink}}
}

func hardlink(name, target string) tarEntry {
	return tarEntry{header: tar.Header{Name: name, Linkname: target, Mode: 0o644, Typeflag: tar.TypeLink}}
}

func writeTarGz(t *testing.T, entries ...tarEntry) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "archive.tar.gz")
	out, err := os.Create(path)
	if err != nil {
		t.Fatal(err)
	}
	gz := gzip.NewWriter(out)
	tw := tar.NewWriter(gz)
	for _, entry := range entries {
		header := entry.header
		if err := tw.WriteHeader(&header); err != nil {
			t.Fatal(err)
		}
		if entry.body != "" {
			if _, err := tw.Write([]byte(entry.body)); err != nil {
				t.Fatal(err)
			}
		}
	}
	for _, c := range []interface{ Close() error }{tw, gz, out} {
		if err := c.Close(); err != nil {
			t.Fatal(err)
		}
	}
	return path
}

type zipEntry struct {
	name string
	mode os.FileMode
	body string
}

func writeZip(t *testing.T, entries ...zipEntry) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "archive.zip")
	out, err := os.Create(path)
	if err != nil {
		t.Fatal(err)
	}
	zw := zip.NewWriter(out)
	for _, entry := range entries {
		header := &zip.FileHeader{Name: entry.name, Method: zip.Deflate}
		header.SetMode(entry.mode)
		w, err := zw.CreateHeader(header)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := w.Write([]byte(entry.body)); err != nil {
			t.Fatal(err)
		}
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	if err := out.Close(); err != nil {
		t.Fatal(err)
	}
	return path
}

func extractTar(t *testing.T, archive, dest string) error {
	t.Helper()
	return NewTarGzExtractor(logger.New(false)).Extract(archive, dest)
}

func extractZip(t *testing.T, archive, dest string) error {
	t.Helper()
	return NewZipExtractor(logger.New(false)).Extract(archive, dest)
}

func requireSymlinks(t *testing.T) {
	t.Helper()
	dir := t.TempDir()
	if err := os.Symlink("target", filepath.Join(dir, "link")); err != nil {
		t.Skipf("symlinks are not supported here: %v", err)
	}
}

// sandbox returns an extraction directory and a sibling directory that must
// stay untouched.
func sandbox(t *testing.T) (dest, outside string) {
	t.Helper()
	root := t.TempDir()
	dest = filepath.Join(root, "dest")
	outside = filepath.Join(root, "outside")
	if err := os.MkdirAll(outside, 0o755); err != nil {
		t.Fatal(err)
	}
	return dest, outside
}

func assertEmptyDir(t *testing.T, dir string) {
	t.Helper()
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 0 {
		t.Fatalf("%s was modified: %v", dir, entries)
	}
}

func TestTarGzRejectsUnsafeEntries(t *testing.T) {
	cases := map[string][]tarEntry{
		"parent traversal":          {file("../outside/evil.txt", 0o644, "x")},
		"nested traversal":          {file("root/../../outside/evil.txt", 0o644, "x")},
		"absolute name":             {file("/tmp/evil.txt", 0o644, "x")},
		"absolute symlink":          {symlink("root/link", "/etc")},
		"escaping symlink":          {symlink("root/link", "../../outside")},
		"escaping hardlink":         {file("root/a", 0o644, "x"), hardlink("root/b", "../outside/secret")},
		"absolute hardlink":         {hardlink("root/b", "/etc/passwd")},
		"missing hardlink source":   {hardlink("root/b", "root/missing")},
		"file through symlink":      {symlink("root/link", "sub"), file("root/link/evil.txt", 0o644, "x")},
		"symlink through symlink":   {symlink("root/link", "sub"), symlink("root/link/inner", "x")},
		"chained symlinks escaping": {dir("root/a/", 0o755), symlink("root/a/sub", ".."), symlink("root/a/l", "sub/../..")},
	}
	for name, entries := range cases {
		t.Run(name, func(t *testing.T) {
			for _, entry := range entries {
				if entry.header.Typeflag == tar.TypeSymlink {
					requireSymlinks(t)
				}
			}
			dest, outside := sandbox(t)
			if err := extractTar(t, writeTarGz(t, entries...), dest); err == nil {
				t.Fatal("Extract() succeeded for an unsafe archive")
			}
			assertEmptyDir(t, outside)
		})
	}
}

func TestTarGzDoesNotWriteThroughExistingSymlink(t *testing.T) {
	requireSymlinks(t)
	dest, outside := sandbox(t)
	if err := os.MkdirAll(dest, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, filepath.Join(dest, "root")); err != nil {
		t.Fatal(err)
	}
	archive := writeTarGz(t, file("root/evil.txt", 0o644, "x"))
	if err := extractTar(t, archive, dest); err == nil {
		t.Fatal("Extract() wrote through a pre-existing symlink")
	}
	assertEmptyDir(t, outside)
}

func TestTarGzExtractsNodeLayoutWithRelativeSymlinks(t *testing.T) {
	requireSymlinks(t)
	dest, _ := sandbox(t)
	archive := writeTarGz(t,
		dir("./", 0o755),
		dir("node-v20/", 0o755),
		// The link precedes its target, as tar archives allow.
		symlink("node-v20/bin/npm", "../lib/node_modules/npm/bin/npm-cli.js"),
		file("node-v20/lib/node_modules/npm/bin/npm-cli.js", 0o755, "npm"),
		symlink("node-v20/Contents/Home", ".."),
		file("node-v20/bin/node", 0o755, "node"),
	)
	if err := extractTar(t, archive, dest); err != nil {
		t.Fatalf("Extract() error = %v", err)
	}
	data, err := os.ReadFile(filepath.Join(dest, "node-v20", "bin", "npm"))
	if err != nil || string(data) != "npm" {
		t.Fatalf("bin/npm = %q, %v", data, err)
	}
	if target, err := os.Readlink(filepath.Join(dest, "node-v20", "bin", "npm")); err != nil || filepath.ToSlash(target) != "../lib/node_modules/npm/bin/npm-cli.js" {
		t.Fatalf("bin/npm link = %q, %v", target, err)
	}
	if _, err := os.Stat(filepath.Join(dest, "node-v20", "Contents", "Home", "bin", "node")); err != nil {
		t.Fatalf("directory symlink does not resolve: %v", err)
	}
}

func TestTarGzExtractsHardlinks(t *testing.T) {
	dest, _ := sandbox(t)
	archive := writeTarGz(t,
		file("jdk/bin/java", 0o755, "java"),
		hardlink("jdk/bin/java-copy", "jdk/bin/java"),
		hardlink("jdk/lib/java-other", "./jdk/bin/java"),
	)
	if err := extractTar(t, archive, dest); err != nil {
		t.Fatalf("Extract() error = %v", err)
	}
	for _, name := range []string{"jdk/bin/java-copy", "jdk/lib/java-other"} {
		data, err := os.ReadFile(filepath.Join(dest, filepath.FromSlash(name)))
		if err != nil || string(data) != "java" {
			t.Fatalf("%s = %q, %v", name, data, err)
		}
		assertExecutableWhenSupported(t, filepath.Join(dest, filepath.FromSlash(name)))
	}
}

func TestTarGzHardlinkToSymlink(t *testing.T) {
	requireSymlinks(t)
	dest, _ := sandbox(t)
	archive := writeTarGz(t,
		file("root/lib/real.so", 0o644, "lib"),
		symlink("root/lib/alias.so", "real.so"),
		hardlink("root/bin/alias.so", "root/lib/alias.so"),
	)
	if err := extractTar(t, archive, dest); err != nil {
		t.Fatalf("Extract() error = %v", err)
	}
	data, err := os.ReadFile(filepath.Join(dest, "root", "bin", "alias.so"))
	if err != nil || string(data) != "lib" {
		t.Fatalf("bin/alias.so = %q, %v", data, err)
	}
}

func TestTarGzMasksModes(t *testing.T) {
	dest, _ := sandbox(t)
	archive := writeTarGz(t,
		dir("root/locked/", 0o500),
		file("root/locked/tool", 0o4777|0o2000|0o1000, "tool"),
		file("root/readonly", 0o444, "ro"),
	)
	if err := extractTar(t, archive, dest); err != nil {
		t.Fatalf("Extract() error = %v", err)
	}
	if runtime.GOOS == "windows" {
		return
	}
	assertMode(t, filepath.Join(dest, "root", "locked"), 0o755)
	assertMode(t, filepath.Join(dest, "root", "locked", "tool"), 0o755)
	assertMode(t, filepath.Join(dest, "root", "readonly"), 0o644)
	info, err := os.Stat(filepath.Join(dest, "root", "locked", "tool"))
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode()&(os.ModeSetuid|os.ModeSetgid|os.ModeSticky) != 0 {
		t.Fatalf("special mode bits kept: %v", info.Mode())
	}
}

func TestTarGzLaterEntryReplacesSymlink(t *testing.T) {
	dest, _ := sandbox(t)
	archive := writeTarGz(t,
		symlink("root/file", "elsewhere"),
		file("root/file", 0o644, "final"),
	)
	if err := extractTar(t, archive, dest); err != nil {
		t.Fatalf("Extract() error = %v", err)
	}
	data, err := os.ReadFile(filepath.Join(dest, "root", "file"))
	if err != nil || string(data) != "final" {
		t.Fatalf("root/file = %q, %v", data, err)
	}
}

func assertMode(t *testing.T, path string, want os.FileMode) {
	t.Helper()
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if got := info.Mode().Perm(); got != want {
		t.Fatalf("%s mode = %v, want %v", path, got, want)
	}
}

func TestZipRejectsUnsafeEntries(t *testing.T) {
	cases := map[string][]zipEntry{
		"parent traversal":     {{name: "../outside/evil.txt", mode: 0o644, body: "x"}},
		"absolute name":        {{name: "/tmp/evil.txt", mode: 0o644, body: "x"}},
		"absolute symlink":     {{name: "root/link", mode: os.ModeSymlink | 0o777, body: "/etc"}},
		"escaping symlink":     {{name: "root/link", mode: os.ModeSymlink | 0o777, body: "../../outside"}},
		"empty symlink":        {{name: "root/link", mode: os.ModeSymlink | 0o777, body: " "}},
		"file through symlink": {{name: "root/link", mode: os.ModeSymlink | 0o777, body: "sub"}, {name: "root/link/evil.txt", mode: 0o644, body: "x"}},
	}
	for name, entries := range cases {
		t.Run(name, func(t *testing.T) {
			dest, outside := sandbox(t)
			if err := extractZip(t, writeZip(t, entries...), dest); err == nil {
				t.Fatal("Extract() succeeded for an unsafe archive")
			}
			assertEmptyDir(t, outside)
		})
	}
}

func TestZipExtractsRelativeSymlinksAndMasksModes(t *testing.T) {
	requireSymlinks(t)
	dest, _ := sandbox(t)
	archive := writeZip(t,
		zipEntry{name: "cmdline-tools/bin/", mode: os.ModeDir | 0o700},
		zipEntry{name: "cmdline-tools/bin/sdkmanager", mode: os.ModeSetuid | 0o777, body: "sdk"},
		zipEntry{name: "cmdline-tools/bin/alias", mode: os.ModeSymlink | 0o777, body: "sdkmanager"},
	)
	if err := extractZip(t, archive, dest); err != nil {
		t.Fatalf("Extract() error = %v", err)
	}
	data, err := os.ReadFile(filepath.Join(dest, "cmdline-tools", "bin", "alias"))
	if err != nil || string(data) != "sdk" {
		t.Fatalf("alias = %q, %v", data, err)
	}
	if runtime.GOOS != "windows" {
		assertMode(t, filepath.Join(dest, "cmdline-tools", "bin"), 0o755)
		assertMode(t, filepath.Join(dest, "cmdline-tools", "bin", "sdkmanager"), 0o755)
		info, err := os.Stat(filepath.Join(dest, "cmdline-tools", "bin", "sdkmanager"))
		if err != nil {
			t.Fatal(err)
		}
		if info.Mode()&os.ModeSetuid != 0 {
			t.Fatalf("setuid bit kept: %v", info.Mode())
		}
	}
}

func TestResolvePathFollowsLinksAndToleratesMissing(t *testing.T) {
	requireSymlinks(t)
	root := t.TempDir()
	resolvedRoot, err := resolvePath(root)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(root, "a", "b"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join("a", "b"), filepath.Join(root, "link")); err != nil {
		t.Fatal(err)
	}
	// Built without filepath.Join, which would clean away "link/..".
	sep := string(filepath.Separator)
	got, err := resolvePath(root + sep + "link" + sep + ".." + sep + "missing" + sep + "x")
	if err != nil {
		t.Fatal(err)
	}
	if want := filepath.Join(resolvedRoot, "a", "missing", "x"); got != want {
		t.Fatalf("resolvePath() = %q, want %q", got, want)
	}

	loop := filepath.Join(root, "loop")
	if err := os.Symlink("loop", loop); err != nil {
		t.Fatal(err)
	}
	if _, err := resolvePath(loop); err == nil {
		t.Fatal("resolvePath() succeeded on a symlink loop")
	}
}
