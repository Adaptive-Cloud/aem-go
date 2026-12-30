package platform

import (
	"bytes"
	"debug/elf"
	"encoding/binary"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestNodeTarget(t *testing.T) {
	tests := []struct {
		info Info
		want string
	}{
		{Info{OS: "darwin", Arch: "amd64"}, "darwin-x64"},
		{Info{OS: "darwin", Arch: "arm64"}, "darwin-arm64"},
		{Info{OS: "linux", Arch: "amd64"}, "linux-x64"},
		{Info{OS: "linux", Arch: "arm64"}, "linux-arm64"},
		{Info{OS: "linux", Arch: "arm"}, "linux-armv7l"},
		{Info{OS: "windows", Arch: "386"}, "win-x86"},
		{Info{OS: "windows", Arch: "amd64"}, "win-x64"},
		{Info{OS: "windows", Arch: "arm64"}, "win-arm64"},
	}
	for _, test := range tests {
		got, err := test.info.NodeTarget()
		if err != nil || got != test.want {
			t.Errorf("NodeTarget(%+v) = %q, %v; want %q, nil", test.info, got, err, test.want)
		}
	}
	if _, err := (Info{OS: "linux", Arch: "mips64"}).NodeTarget(); err == nil {
		t.Error("NodeTarget() succeeded for an unsupported target")
	}
}

func TestNodeMetadataKey(t *testing.T) {
	tests := []struct {
		info Info
		want string
	}{
		{Info{OS: "darwin", Arch: "amd64"}, "osx-x64-tar"},
		{Info{OS: "darwin", Arch: "arm64"}, "osx-arm64-tar"},
		{Info{OS: "linux", Arch: "arm64"}, "linux-arm64"},
		{Info{OS: "windows", Arch: "amd64"}, "win-x64-zip"},
	}
	for _, test := range tests {
		got, err := test.info.NodeMetadataKey()
		if err != nil || got != test.want {
			t.Errorf("NodeMetadataKey(%+v) = %q, %v; want %q, nil", test.info, got, err, test.want)
		}
	}
}

func TestAzulTarget(t *testing.T) {
	tests := []struct {
		info     Info
		wantOS   string
		wantArch string
	}{
		{Info{OS: "darwin", Arch: "arm64"}, "macos", "aarch64"},
		{Info{OS: "darwin", Arch: "amd64"}, "macos", "x64"},
		{Info{OS: "linux", Arch: "amd64"}, "linux", "x64"},
		{Info{OS: "linux", Arch: "amd64", Libc: LibcGNU}, "linux", "x64"},
		{Info{OS: "linux", Arch: "arm64"}, "linux", "aarch64"},
		{Info{OS: "linux", Arch: "arm"}, "linux", "aarch32hf"},
		{Info{OS: "linux", Arch: "386"}, "linux", "i686"},
		{Info{OS: "linux", Arch: "amd64", Libc: LibcMusl}, "linux_musl", "x64"},
		{Info{OS: "linux", Arch: "arm64", Libc: LibcMusl}, "linux_musl", "aarch64"},
		{Info{OS: "windows", Arch: "386"}, "windows", "i686"},
		{Info{OS: "windows", Arch: "amd64"}, "windows", "x64"},
		{Info{OS: "windows", Arch: "arm64"}, "windows", "aarch64"},
	}
	for _, test := range tests {
		gotOS, gotArch, err := test.info.AzulTarget()
		if err != nil || gotOS != test.wantOS || gotArch != test.wantArch {
			t.Errorf("AzulTarget(%+v) = %q, %q, %v; want %q, %q, nil", test.info, gotOS, gotArch, err, test.wantOS, test.wantArch)
		}
	}
}

func TestAzulTargetRejectsUnknown(t *testing.T) {
	if _, _, err := (Info{OS: "linux", Arch: "mips64"}).AzulTarget(); err == nil {
		t.Error("AzulTarget() succeeded for an unsupported architecture")
	}
	if _, _, err := (Info{OS: "plan9", Arch: "amd64"}).AzulTarget(); err == nil {
		t.Error("AzulTarget() succeeded for an unsupported operating system")
	}
	if got := (Info{OS: "linux", Arch: "arm"}).AzulHWBitness(); got != "" {
		t.Errorf("AzulHWBitness() = %q, want empty (arch values are unambiguous)", got)
	}
}

func TestNodeTargetRejectsMusl(t *testing.T) {
	info := Info{OS: "linux", Arch: "amd64", Libc: LibcMusl}
	_, err := info.NodeTarget()
	if err == nil || !strings.Contains(err.Error(), "musl") {
		t.Fatalf("NodeTarget(musl) error = %v, want a musl error", err)
	}
	if _, err := info.NodeMetadataKey(); err == nil {
		t.Error("NodeMetadataKey(musl) succeeded")
	}
	if got := info.GetNodeTarget(); got != "" {
		t.Errorf("GetNodeTarget(musl) = %q, want empty", got)
	}
	if got, err := (Info{OS: "linux", Arch: "amd64", Libc: LibcGNU}).NodeTarget(); err != nil || got != "linux-x64" {
		t.Errorf("NodeTarget(gnu) = %q, %v", got, err)
	}
}

func TestIsMusl(t *testing.T) {
	if !(Info{OS: "linux", Libc: LibcMusl}).IsMusl() {
		t.Error("linux/musl not reported as musl")
	}
	for _, info := range []Info{{OS: "linux"}, {OS: "linux", Libc: LibcGNU}, {OS: "darwin", Libc: LibcMusl}} {
		if info.IsMusl() {
			t.Errorf("%+v reported as musl", info)
		}
	}
}

func TestDetectLibc(t *testing.T) {
	glibcRoot := t.TempDir()
	mustWrite(t, filepath.Join(glibcRoot, "lib", "ld-linux-x86-64.so.2"))

	muslLoaderRoot := t.TempDir()
	mustWrite(t, filepath.Join(muslLoaderRoot, "lib", "ld-musl-x86_64.so.1"))

	alpineRoot := t.TempDir()
	mustWrite(t, filepath.Join(alpineRoot, "etc", "alpine-release"))

	// Debian/Ubuntu with the "musl" package (musl-tools) installed: both
	// loaders are present, but the host is glibc.
	debianMuslToolsRoot := t.TempDir()
	mustWrite(t, filepath.Join(debianMuslToolsRoot, "lib64", "ld-linux-x86-64.so.2"))
	mustWrite(t, filepath.Join(debianMuslToolsRoot, "lib", "x86_64-linux-gnu", "ld-linux-x86-64.so.2"))
	mustWrite(t, filepath.Join(debianMuslToolsRoot, "lib", "ld-musl-x86_64.so.1"))

	arm64BothRoot := t.TempDir()
	mustWrite(t, filepath.Join(arm64BothRoot, "lib", "ld-linux-aarch64.so.1"))
	mustWrite(t, filepath.Join(arm64BothRoot, "lib", "ld-musl-aarch64.so.1"))

	ppcGlibcRoot := t.TempDir()
	mustWrite(t, filepath.Join(ppcGlibcRoot, "lib64", "ld64.so.2"))
	mustWrite(t, filepath.Join(ppcGlibcRoot, "lib", "ld-musl-powerpc64le.so.1"))

	// Alpine with gcompat ships a glibc-named loader shim; still musl.
	alpineGcompatRoot := t.TempDir()
	mustWrite(t, filepath.Join(alpineGcompatRoot, "etc", "alpine-release"))
	mustWrite(t, filepath.Join(alpineGcompatRoot, "lib", "ld-linux-x86-64.so.2"))
	mustWrite(t, filepath.Join(alpineGcompatRoot, "lib", "ld-musl-x86_64.so.1"))

	// /bin/sh's PT_INTERP is the strongest signal and beats file heuristics.
	shGlibcRoot := t.TempDir()
	writeELF(t, filepath.Join(shGlibcRoot, "bin", "sh"), "/lib64/ld-linux-x86-64.so.2")
	mustWrite(t, filepath.Join(shGlibcRoot, "lib", "ld-musl-x86_64.so.1"))

	shMuslRoot := t.TempDir()
	writeELF(t, filepath.Join(shMuslRoot, "bin", "sh"), "/lib/ld-musl-x86_64.so.1")
	mustWrite(t, filepath.Join(shMuslRoot, "lib", "ld-linux-x86-64.so.2"))

	// A /bin/sh that is not ELF (e.g. a script) falls back to heuristics.
	shScriptRoot := t.TempDir()
	if err := os.MkdirAll(filepath.Join(shScriptRoot, "bin"), 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(shScriptRoot, "bin", "sh"), []byte("#!/bin/false\n"), 0755); err != nil {
		t.Fatal(err)
	}
	mustWrite(t, filepath.Join(shScriptRoot, "lib", "ld-musl-x86_64.so.1"))

	tests := []struct {
		name, root, override, want string
	}{
		{"glibc", glibcRoot, "", LibcGNU},
		{"empty root", t.TempDir(), "", LibcGNU},
		{"musl loader", muslLoaderRoot, "", LibcMusl},
		{"alpine release", alpineRoot, "", LibcMusl},
		{"override musl", glibcRoot, "musl", LibcMusl},
		{"override gnu", muslLoaderRoot, "GNU", LibcGNU},
		{"override glibc", alpineRoot, "glibc", LibcGNU},
		{"invalid override ignored", muslLoaderRoot, "bionic", LibcMusl},
		{"debian with musl-tools", debianMuslToolsRoot, "", LibcGNU},
		{"arm64 glibc with musl loader", arm64BothRoot, "", LibcGNU},
		{"ppc64le glibc with musl loader", ppcGlibcRoot, "", LibcGNU},
		{"alpine with gcompat", alpineGcompatRoot, "", LibcMusl},
		{"sh interp glibc", shGlibcRoot, "", LibcGNU},
		{"sh interp musl", shMuslRoot, "", LibcMusl},
		{"sh not elf", shScriptRoot, "", LibcMusl},
		{"override beats sh interp", shMuslRoot, "gnu", LibcGNU},
	}
	for _, test := range tests {
		if got := detectLibc(test.root, test.override); got != test.want {
			t.Errorf("%s: detectLibc = %q, want %q", test.name, got, test.want)
		}
	}
}

func TestGetInfoHonorsLibcOverride(t *testing.T) {
	t.Setenv(libcEnv, "musl")
	info := GetInfo()
	if info.OS == "linux" {
		if info.Libc != LibcMusl {
			t.Errorf("GetInfo().Libc = %q with %s=musl", info.Libc, libcEnv)
		}
	} else if info.Libc != "" {
		t.Errorf("GetInfo().Libc = %q on %s, want empty", info.Libc, info.OS)
	}
}

func mustWrite(t *testing.T, path string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, nil, 0644); err != nil {
		t.Fatal(err)
	}
}

// writeELF writes a minimal little-endian ELF64 file whose only program
// header is a PT_INTERP naming interp.
func writeELF(t *testing.T, path, interp string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0755); err != nil {
		t.Fatal(err)
	}
	data := append([]byte(interp), 0)
	const ehsize, phsize = 64, 56
	header := elf.Header64{
		Type:      uint16(elf.ET_DYN),
		Machine:   uint16(elf.EM_X86_64),
		Version:   uint32(elf.EV_CURRENT),
		Phoff:     ehsize,
		Ehsize:    ehsize,
		Phentsize: phsize,
		Phnum:     1,
		Shentsize: 64,
	}
	copy(header.Ident[:], elf.ELFMAG)
	header.Ident[elf.EI_CLASS] = byte(elf.ELFCLASS64)
	header.Ident[elf.EI_DATA] = byte(elf.ELFDATA2LSB)
	header.Ident[elf.EI_VERSION] = byte(elf.EV_CURRENT)
	prog := elf.Prog64{
		Type:   uint32(elf.PT_INTERP),
		Flags:  uint32(elf.PF_R),
		Off:    ehsize + phsize,
		Filesz: uint64(len(data)),
		Memsz:  uint64(len(data)),
		Align:  1,
	}
	var buf bytes.Buffer
	if err := binary.Write(&buf, binary.LittleEndian, header); err != nil {
		t.Fatal(err)
	}
	if err := binary.Write(&buf, binary.LittleEndian, prog); err != nil {
		t.Fatal(err)
	}
	buf.Write(data)
	if err := os.WriteFile(path, buf.Bytes(), 0755); err != nil {
		t.Fatal(err)
	}
	if got := elfInterpreter(path); got != interp {
		t.Fatalf("test ELF interp = %q, want %q", got, interp)
	}
}
