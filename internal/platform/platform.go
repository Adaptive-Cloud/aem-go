package platform

import (
	"debug/elf"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
)

// C library flavours of a Linux host. An empty Info.Libc means glibc.
const (
	LibcGNU  = "gnu"
	LibcMusl = "musl"
)

// libcEnv overrides libc detection (values "musl" or "gnu").
const libcEnv = "AEM_LIBC"

type Info struct {
	OS   string
	Arch string
	// Libc is LibcGNU or LibcMusl on Linux and empty elsewhere. Empty is
	// treated as glibc so Info literals without it keep their old meaning.
	Libc string
}

func GetInfo() Info {
	info := Info{
		OS:   runtime.GOOS,
		Arch: runtime.GOARCH,
	}
	if info.OS == "linux" {
		info.Libc = detectLibc("/", os.Getenv(libcEnv))
	}
	return info
}

// IsMusl reports whether the host is Linux with musl libc (e.g. Alpine).
func (p Info) IsMusl() bool {
	return p.OS == "linux" && p.Libc == LibcMusl
}

// detectLibc returns LibcMusl or LibcGNU for the filesystem rooted at root.
// A valid override wins. Otherwise the dynamic loader named in /bin/sh's ELF
// PT_INTERP header decides, because it says which libc the system itself is
// built against. When that cannot be read, Alpine's release file marks musl, a
// glibc loader marks glibc, and only then does a musl loader mark musl: the
// Debian/Ubuntu "musl" package installs /lib/ld-musl-*.so.1 on glibc hosts for
// cross-compiling, so its presence alone is not proof of a musl system.
func detectLibc(root, override string) string {
	switch strings.ToLower(strings.TrimSpace(override)) {
	case LibcMusl:
		return LibcMusl
	case LibcGNU, "glibc":
		return LibcGNU
	}
	if interp := elfInterpreter(filepath.Join(root, "bin", "sh")); interp != "" {
		if strings.Contains(filepath.Base(interp), "ld-musl-") {
			return LibcMusl
		}
		return LibcGNU
	}
	if _, err := os.Stat(filepath.Join(root, "etc", "alpine-release")); err == nil {
		return LibcMusl
	}
	for _, pattern := range []string{"lib*/ld-linux*.so*", "lib*/ld64.so.*", "lib*/*-linux-gnu*/ld-linux*.so*"} {
		if matches, _ := filepath.Glob(filepath.Join(root, pattern)); len(matches) > 0 {
			return LibcGNU
		}
	}
	if matches, _ := filepath.Glob(filepath.Join(root, "lib", "ld-musl-*.so.1")); len(matches) > 0 {
		return LibcMusl
	}
	return LibcGNU
}

// elfInterpreter returns the PT_INTERP path of the ELF file at path, or "" if
// the file is missing, not ELF, or statically linked.
func elfInterpreter(path string) string {
	file, err := elf.Open(path)
	if err != nil {
		return ""
	}
	defer file.Close()
	for _, prog := range file.Progs {
		if prog.Type != elf.PT_INTERP {
			continue
		}
		const maxInterp = 4096
		if prog.Filesz == 0 || prog.Filesz > maxInterp {
			return ""
		}
		buf := make([]byte, prog.Filesz)
		if _, err := prog.ReadAt(buf, 0); err != nil {
			return ""
		}
		return strings.TrimRight(string(buf), "\x00")
	}
	return ""
}

func (p Info) MapArchitecture() string {
	switch p.Arch {
	case "386":
		return "x86"
	case "amd64", "amd64p32":
		return "x64"
	case "arm":
		return "arm"
	case "arm64", "arm64be":
		return "aarch64"
	case "armbe":
		return "aarch32"
	default:
		return p.Arch
	}
}

// NodeTarget returns the platform token used in Node.js distribution names.
// It intentionally rejects unknown targets so callers do not accidentally
// download a binary for a different architecture.
func (p Info) NodeTarget() (string, error) {
	switch p.OS {
	case "darwin":
		switch p.Arch {
		case "amd64":
			return "darwin-x64", nil
		case "arm64":
			return "darwin-arm64", nil
		}
	case "linux":
		if p.IsMusl() {
			return "", fmt.Errorf("official Node.js builds do not support musl libc (Alpine); install Node.js with the system package manager (apk add nodejs) or run on a glibc-based image, or set %s=gnu if this host does provide glibc", libcEnv)
		}
		switch p.Arch {
		case "amd64":
			return "linux-x64", nil
		case "arm64":
			return "linux-arm64", nil
		case "arm":
			return "linux-armv7l", nil
		case "ppc64le", "s390x", "riscv64":
			return "linux-" + p.Arch, nil
		}
	case "windows":
		switch p.Arch {
		case "amd64":
			return "win-x64", nil
		case "386":
			return "win-x86", nil
		case "arm64":
			return "win-arm64", nil
		}
	}
	return "", fmt.Errorf("unsupported Node.js platform %s/%s", p.OS, p.Arch)
}

// GetNodeTarget is kept for compatibility with callers that previously used
// the permissive helper. New download code should use NodeTarget so an
// unsupported target returns a useful error instead of an invalid URL.
func (p Info) GetNodeTarget() string {
	target, _ := p.NodeTarget()
	return target
}

// NodeMetadataKey returns the availability token used by Node's index.json.
// Those tokens differ from distribution filenames on macOS (osx vs darwin)
// and Windows (the archive format is part of the key).
func (p Info) NodeMetadataKey() (string, error) {
	target, err := p.NodeTarget()
	if err != nil {
		return "", err
	}
	switch p.OS {
	case "darwin":
		return "osx-" + strings.TrimPrefix(target, "darwin-") + "-tar", nil
	case "windows":
		return target + "-zip", nil
	default:
		return target, nil
	}
}

// AzulTarget returns the operating-system and architecture values accepted by
// the Azul Zulu Metadata API (https://api.azul.com/metadata/v1/docs/swagger).
//
// The values were checked against the live API. Its arch and os filters match
// families, so the generic names are ambiguous:
//   - arch=arm returns both aarch64 and aarch32hf packages, and arch=x86
//     returns both i686 and x64 packages. The hw_bitness parameter does not
//     narrow these results, so the precise names are used instead:
//     arm64 -> "aarch64", arm -> "aarch32hf", 386 -> "i686", amd64 -> "x64".
//   - os=linux_musl selects only musl packages. os=linux also matches musl
//     tar.gz packages (os=linux_glibc would not); glibc hosts keep "linux"
//     because zip archives, which callers request today, are published only
//     for glibc on Linux, so no musl package can be returned for them.
//
// Azul calls macOS "macos".
func (p Info) AzulTarget() (osName, arch string, err error) {
	switch p.OS {
	case "darwin":
		osName = "macos"
	case "linux":
		osName = "linux"
		if p.IsMusl() {
			osName = "linux_musl"
		}
	case "windows":
		osName = "windows"
	default:
		return "", "", fmt.Errorf("unsupported Azul Zulu operating system %s", p.OS)
	}

	switch p.Arch {
	case "amd64":
		arch = "x64"
	case "386":
		arch = "i686"
	case "arm64":
		arch = "aarch64"
	case "arm":
		arch = "aarch32hf"
	default:
		return "", "", fmt.Errorf("unsupported Azul Zulu architecture %s", p.Arch)
	}
	return osName, arch, nil
}

// AzulHWBitness returns the hw_bitness query value to send to the Azul
// Metadata API, or "" when none is needed. The arch values from AzulTarget
// already select exactly one bitness, and the live API was observed to ignore
// hw_bitness when filtering (arch=arm&hw_bitness=64 still returns aarch32hf
// packages), so it is never needed and this always returns "". Callers should
// only add the parameter when the result is not empty.
func (p Info) AzulHWBitness() string {
	return ""
}
