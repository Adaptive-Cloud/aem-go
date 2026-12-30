// Package releasesig signs and verifies aem release checksum files with
// Ed25519 keys.
//
// A signature file holds exactly one line:
//
//	aem-ed25519 <keyid> <base64 signature>\n
//
// where keyid is the hex encoding of the first 8 bytes of sha256(public key)
// and the signature covers the exact bytes of the signed file (for releases,
// checksums.txt). Keys are exchanged as standard base64: a public key is the
// 32-byte Ed25519 public key, and a private key is either the 32-byte seed or
// the 64-byte Go ed25519.PrivateKey.
//
// The package only depends on the standard library so the release tooling in
// internal/tools/releasesign can import it without pulling in the rest of aem.
package releasesig

import (
	"bytes"
	"crypto/ed25519"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"strings"
)

// Scheme is the first field of every signature line.
const Scheme = "aem-ed25519"

// MaxSignatureFileBytes bounds a signature file. A valid line is about 110
// bytes; the limit leaves room without accepting arbitrary downloads.
const MaxSignatureFileBytes = 4 << 10

// keyIDBytes is how many leading bytes of sha256(public key) form a key id.
const keyIDBytes = 8

// Signature is a parsed signature line.
type Signature struct {
	KeyID     string
	Signature []byte
}

// KeyID returns the identifier written into signature lines for pub.
func KeyID(pub ed25519.PublicKey) string {
	sum := sha256.Sum256(pub)
	return hex.EncodeToString(sum[:keyIDBytes])
}

// ParsePublicKey decodes a standard base64 Ed25519 public key.
func ParsePublicKey(encoded string) (ed25519.PublicKey, error) {
	raw, err := base64.StdEncoding.DecodeString(strings.TrimSpace(encoded))
	if err != nil {
		return nil, fmt.Errorf("public key is not valid base64: %w", err)
	}
	if len(raw) != ed25519.PublicKeySize {
		return nil, fmt.Errorf("public key is %d bytes, want %d", len(raw), ed25519.PublicKeySize)
	}
	return ed25519.PublicKey(raw), nil
}

// EncodePublicKey returns the standard base64 form of pub.
func EncodePublicKey(pub ed25519.PublicKey) string {
	return base64.StdEncoding.EncodeToString(pub)
}

// ParsePrivateKey decodes a standard base64 Ed25519 private key given either
// as a 32-byte seed or as a 64-byte private key. Surrounding whitespace is
// ignored. A 64-byte key whose public half does not match its seed is
// rejected, because signatures made with it would not verify.
func ParsePrivateKey(encoded string) (ed25519.PrivateKey, error) {
	encoded = strings.TrimSpace(encoded)
	if encoded == "" {
		return nil, errors.New("private key is empty")
	}
	raw, err := base64.StdEncoding.DecodeString(encoded)
	if err != nil {
		// Do not wrap err: its message can echo parts of the input.
		return nil, errors.New("private key is not valid base64")
	}
	switch len(raw) {
	case ed25519.SeedSize:
		return ed25519.NewKeyFromSeed(raw), nil
	case ed25519.PrivateKeySize:
		key := ed25519.NewKeyFromSeed(raw[:ed25519.SeedSize])
		if !bytes.Equal(key, raw) {
			return nil, errors.New("64-byte private key does not match its embedded public key")
		}
		return key, nil
	default:
		return nil, fmt.Errorf("private key is %d bytes, want a %d-byte seed or a %d-byte private key",
			len(raw), ed25519.SeedSize, ed25519.PrivateKeySize)
	}
}

// Sign returns the signature line for message.
func Sign(key ed25519.PrivateKey, message []byte) string {
	pub := key.Public().(ed25519.PublicKey)
	return FormatSignature(Signature{KeyID: KeyID(pub), Signature: ed25519.Sign(key, message)})
}

// FormatSignature renders sig as a signature line, including the trailing
// newline.
func FormatSignature(sig Signature) string {
	return fmt.Sprintf("%s %s %s\n", Scheme, sig.KeyID, base64.StdEncoding.EncodeToString(sig.Signature))
}

// ParseSignature parses a signature file. It accepts exactly one line with an
// optional trailing "\n" (or "\r\n") and nothing else.
func ParseSignature(data []byte) (Signature, error) {
	if len(data) > MaxSignatureFileBytes {
		return Signature{}, fmt.Errorf("signature file is %d bytes, larger than the %d byte limit", len(data), MaxSignatureFileBytes)
	}
	line := string(data)
	line = strings.TrimSuffix(line, "\n")
	line = strings.TrimSuffix(line, "\r")
	if strings.ContainsAny(line, "\r\n") {
		return Signature{}, errors.New("signature file must contain exactly one line")
	}
	fields := strings.Split(line, " ")
	if len(fields) != 3 {
		return Signature{}, fmt.Errorf("signature line must have the form %q", Scheme+" <keyid> <base64 signature>")
	}
	if fields[0] != Scheme {
		return Signature{}, fmt.Errorf("unsupported signature scheme %q, want %q", fields[0], Scheme)
	}
	keyID := fields[1]
	if decoded, err := hex.DecodeString(keyID); err != nil || len(decoded) != keyIDBytes || strings.ToLower(keyID) != keyID {
		return Signature{}, fmt.Errorf("signature key id %q is not %d lowercase hex bytes", keyID, keyIDBytes)
	}
	sig, err := base64.StdEncoding.Strict().DecodeString(fields[2])
	if err != nil {
		return Signature{}, errors.New("signature is not valid base64")
	}
	if len(sig) != ed25519.SignatureSize {
		return Signature{}, fmt.Errorf("signature is %d bytes, want %d", len(sig), ed25519.SignatureSize)
	}
	return Signature{KeyID: keyID, Signature: sig}, nil
}

// ErrUntrustedKey reports a well-formed signature made by a key that is not in
// the trusted list.
var ErrUntrustedKey = errors.New("signature was made by a key that is not trusted")

// ErrBadSignature reports a signature that does not match the message.
var ErrBadSignature = errors.New("signature does not match the signed file")

// Verify checks that sigFile is a valid signature of message by one of the
// trusted base64 public keys and returns the id of the key that signed it.
// Listing several keys supports rotation: a release signed by any of them is
// accepted.
func Verify(message, sigFile []byte, trusted []string) (string, error) {
	sig, err := ParseSignature(sigFile)
	if err != nil {
		return "", err
	}
	if len(trusted) == 0 {
		return "", errors.New("no trusted release signing keys are configured")
	}
	for i, encoded := range trusted {
		pub, err := ParsePublicKey(encoded)
		if err != nil {
			return "", fmt.Errorf("trusted key %d: %w", i, err)
		}
		if KeyID(pub) != sig.KeyID {
			continue
		}
		if !ed25519.Verify(pub, message, sig.Signature) {
			return "", fmt.Errorf("%w (key %s)", ErrBadSignature, sig.KeyID)
		}
		return sig.KeyID, nil
	}
	return "", fmt.Errorf("%w: %s", ErrUntrustedKey, sig.KeyID)
}

// SPKIPrefix is the DER prefix that wraps a raw 32-byte Ed25519 public key in
// a SubjectPublicKeyInfo structure, which OpenSSL reads as a PEM public key.
var SPKIPrefix = []byte{0x30, 0x2a, 0x30, 0x05, 0x06, 0x03, 0x2b, 0x65, 0x70, 0x03, 0x21, 0x00}

// SPKIBase64 returns the base64 DER SubjectPublicKeyInfo of pub, the body of
// its "-----BEGIN PUBLIC KEY-----" PEM block.
func SPKIBase64(pub ed25519.PublicKey) string {
	der := append(append([]byte{}, SPKIPrefix...), pub...)
	return base64.StdEncoding.EncodeToString(der)
}
