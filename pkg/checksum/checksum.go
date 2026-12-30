// Package checksum computes and verifies file digests and parses the
// sha256sum/shasum style manifests published next to release archives.
package checksum

import (
	"crypto/sha1" // #nosec G505 -- SHA-1 is only used to match digests that providers publish.
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"hash"
	"io"
	"os"
	"strings"
)

// Algorithm names a supported digest algorithm.
type Algorithm string

const (
	SHA256 Algorithm = "sha256"
	SHA1   Algorithm = "sha1"
)

func (a Algorithm) newHash() (hash.Hash, error) {
	switch a {
	case SHA256:
		return sha256.New(), nil
	case SHA1:
		return sha1.New(), nil // #nosec G401 -- see the import comment.
	default:
		return nil, fmt.Errorf("unsupported checksum algorithm %q", string(a))
	}
}

// hexLen returns the number of hex digits a digest of this algorithm has.
func (a Algorithm) hexLen() int {
	switch a {
	case SHA256:
		return sha256.Size * 2
	case SHA1:
		return sha1.Size * 2
	default:
		return 0
	}
}

// Sum returns the lowercase hex digest of the file at path.
func Sum(path string, algo Algorithm) (string, error) {
	h, err := algo.newHash()
	if err != nil {
		return "", err
	}
	file, err := os.Open(path)
	if err != nil {
		return "", fmt.Errorf("failed to open %s for checksum: %w", path, err)
	}
	defer file.Close()

	if _, err := io.Copy(h, file); err != nil {
		return "", fmt.Errorf("failed to read %s for checksum: %w", path, err)
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

// VerifyFile computes the digest of path and compares it, ignoring case, with
// expectedHex. The returned error names the file and both digests.
func VerifyFile(path string, algo Algorithm, expectedHex string) error {
	expected := strings.ToLower(strings.TrimSpace(expectedHex))
	if expected == "" {
		return fmt.Errorf("no expected %s checksum given for %s", algo, path)
	}
	if want := algo.hexLen(); want != 0 && (len(expected) != want || !isHex(expected)) {
		return fmt.Errorf("invalid expected %s checksum %q for %s", algo, expectedHex, path)
	}
	actual, err := Sum(path, algo)
	if err != nil {
		return err
	}
	if actual != expected {
		return fmt.Errorf("%s checksum mismatch for %s: expected %s, got %s", algo, path, expected, actual)
	}
	return nil
}

// Parse finds the digest for fileName in a sha256sum/shasum style manifest.
// Each line is "<hex>  <name>" (text mode) or "<hex> *<name>" (binary mode);
// a leading "./" on the name is ignored. Blank lines and "#" comments are
// skipped. The digest is returned in lowercase.
func Parse(data []byte, fileName string) (string, error) {
	target := normalizeName(fileName)
	if target == "" {
		return "", fmt.Errorf("no file name given to look up in the checksum list")
	}
	for _, raw := range strings.Split(string(data), "\n") {
		line := strings.TrimSpace(strings.TrimSuffix(raw, "\r"))
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		sep := strings.IndexAny(line, " \t")
		if sep <= 0 {
			continue
		}
		digest := line[:sep]
		name := strings.TrimLeft(line[sep:], " \t")
		name = strings.TrimPrefix(name, "*")
		if !isHex(digest) || normalizeName(name) != target {
			continue
		}
		return strings.ToLower(digest), nil
	}
	return "", fmt.Errorf("no checksum entry found for %s", fileName)
}

func normalizeName(name string) string {
	name = strings.TrimSpace(name)
	for strings.HasPrefix(name, "./") {
		name = strings.TrimPrefix(name, "./")
	}
	return name
}

func isHex(s string) bool {
	if s == "" {
		return false
	}
	for _, r := range s {
		switch {
		case r >= '0' && r <= '9', r >= 'a' && r <= 'f', r >= 'A' && r <= 'F':
		default:
			return false
		}
	}
	return true
}
