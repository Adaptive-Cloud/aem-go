package filesystem

import (
	"encoding/binary"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"unicode/utf16"

	"aem/pkg/logger"
)

func TestSafeJoin(t *testing.T) {
	root := filepath.Join(t.TempDir(), "versions")
	valid := map[string][]string{
		"single":        {"20.1.0"},
		"nested":        {"jdk", "17"},
		"inner dotdot":  {"a/../b"},
		"dot prefix":    {"./20.1.0"},
		"trailing sep":  {"20.1.0/"},
		"multiple elem": {"a", "b", "c"},
	}
	for name, elem := range valid {
		got, err := SafeJoin(root, elem...)
		if err != nil {
			t.Fatalf("%s: SafeJoin(%q) error = %v", name, elem, err)
		}
		rel, err := filepath.Rel(root, got)
		if err != nil || rel == "." || strings.HasPrefix(rel, "..") {
			t.Fatalf("%s: SafeJoin(%q) = %q, not inside %q", name, elem, got, root)
		}
	}

	invalid := map[string][]string{
		"parent":        {".."},
		"escape":        {"../other"},
		"deep escape":   {"a/../../other"},
		"split escape":  {"a", "..", ".."},
		"root itself":   {"."},
		"empty":         {""},
		"no elements":   nil,
		"absolute":      {string(filepath.Separator) + "etc"},
		"slash prefix":  {"/etc"},
		"backslash":     {`\etc`},
		"later absolut": {"a", "/etc"},
	}
	for name, elem := range invalid {
		if got, err := SafeJoin(root, elem...); err == nil {
			t.Fatalf("%s: SafeJoin(%q) = %q, want error", name, elem, got)
		}
	}
	if _, err := SafeJoin("", "a"); err == nil {
		t.Fatal("SafeJoin with empty root succeeded")
	}
}

func TestCreateSymlinkReplacesDirectoryLinkWithoutNesting(t *testing.T) {
	root := t.TempDir()
	fs := New(logger.New(false))
	first := filepath.Join(root, "first")
	second := filepath.Join(root, "second")
	for _, dir := range []string{first, second} {
		if err := os.Mkdir(dir, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	link := filepath.Join(root, "current", "node")
	if err := fs.CreateSymlink(link, first); err != nil {
		t.Fatal(err)
	}
	if err := fs.CreateSymlink(link, second); err != nil {
		t.Fatal(err)
	}

	// The replacement must swap the link itself, not create an entry inside
	// the directory the old link pointed to.
	entries, err := os.ReadDir(first)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 0 {
		t.Fatalf("old target %q gained entries %v", first, entries)
	}
	assertSameDir(t, link, second)

	// No staged temporary links may be left next to the link.
	siblings, err := os.ReadDir(filepath.Dir(link))
	if err != nil {
		t.Fatal(err)
	}
	if len(siblings) != 1 || siblings[0].Name() != "node" {
		t.Fatalf("link directory entries = %v, want only node", siblings)
	}
}

func assertSameDir(t *testing.T, link, want string) {
	t.Helper()
	got, err := os.Stat(link)
	if err != nil {
		t.Fatal(err)
	}
	wantInfo, err := os.Stat(want)
	if err != nil {
		t.Fatal(err)
	}
	if !os.SameFile(got, wantInfo) {
		t.Fatalf("link %q does not resolve to %q", link, want)
	}
}

func TestEncodeMountPointReparseBuffer(t *testing.T) {
	target := `C:\Users\R&D\.aem\node\20.1.0`
	buf, err := encodeMountPointReparseBuffer(target)
	if err != nil {
		t.Fatal(err)
	}
	if tag := binary.LittleEndian.Uint32(buf[0:]); tag != ioReparseTagMountPoint {
		t.Fatalf("tag = %#x", tag)
	}
	if dataLen := int(binary.LittleEndian.Uint16(buf[4:])); dataLen != len(buf)-8 {
		t.Fatalf("ReparseDataLength = %d, want %d", dataLen, len(buf)-8)
	}
	decode := func(offset, length int) string {
		start := 16 + offset
		units := make([]uint16, length/2)
		for i := range units {
			units[i] = binary.LittleEndian.Uint16(buf[start+2*i:])
		}
		return string(utf16.Decode(units))
	}
	subOff := int(binary.LittleEndian.Uint16(buf[8:]))
	subLen := int(binary.LittleEndian.Uint16(buf[10:]))
	printOff := int(binary.LittleEndian.Uint16(buf[12:]))
	printLen := int(binary.LittleEndian.Uint16(buf[14:]))
	if got := decode(subOff, subLen); got != `\??\`+target {
		t.Fatalf("substitute name = %q", got)
	}
	if got := decode(printOff, printLen); got != target {
		t.Fatalf("print name = %q", got)
	}
	if 16+printOff+printLen+2 != len(buf) {
		t.Fatalf("buffer length %d does not end after NUL-terminated print name", len(buf))
	}

	if long, err := encodeMountPointReparseBuffer(`\\?\` + target); err != nil || string(long) != string(buf) {
		t.Fatalf("long-path prefix was not stripped: err=%v", err)
	}
	for _, bad := range []string{`relative\path`, `\\server\share\x`, "", strings.Repeat("a", 3) + `:\x`} {
		if _, err := encodeMountPointReparseBuffer(bad); err == nil {
			t.Fatalf("encodeMountPointReparseBuffer(%q) succeeded", bad)
		}
	}
	if _, err := encodeMountPointReparseBuffer(`C:\` + strings.Repeat("a", 9000)); err == nil {
		t.Fatal("oversized junction target accepted")
	}
}
