package releasesig

import (
	"crypto/ed25519"
	"crypto/rand"
	"crypto/x509"
	"encoding/base64"
	"errors"
	"strings"
	"testing"
)

func newKey(t *testing.T) (ed25519.PublicKey, ed25519.PrivateKey) {
	t.Helper()
	pub, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	return pub, priv
}

var message = []byte("0123  aem_1.2.3_linux_amd64.tar.gz\n")

func TestSignVerifyRoundTrip(t *testing.T) {
	pub, priv := newKey(t)
	line := Sign(priv, message)
	if !strings.HasPrefix(line, Scheme+" "+KeyID(pub)+" ") || !strings.HasSuffix(line, "\n") || strings.Count(line, "\n") != 1 {
		t.Fatalf("unexpected signature line %q", line)
	}
	id, err := Verify(message, []byte(line), []string{EncodePublicKey(pub)})
	if err != nil {
		t.Fatalf("Verify error = %v", err)
	}
	if id != KeyID(pub) {
		t.Fatalf("Verify key id = %q, want %q", id, KeyID(pub))
	}
	// Without the trailing newline, and with CRLF, the line still parses.
	for _, variant := range []string{strings.TrimSuffix(line, "\n"), strings.TrimSuffix(line, "\n") + "\r\n"} {
		if _, err := Verify(message, []byte(variant), []string{EncodePublicKey(pub)}); err != nil {
			t.Errorf("Verify(%q) error = %v", variant, err)
		}
	}
}

func TestVerifyRejectsTamperedFile(t *testing.T) {
	pub, priv := newKey(t)
	line := Sign(priv, message)
	tampered := append([]byte{}, message...)
	tampered[0] ^= 1
	if _, err := Verify(tampered, []byte(line), []string{EncodePublicKey(pub)}); !errors.Is(err, ErrBadSignature) {
		t.Fatalf("Verify of a tampered file error = %v, want ErrBadSignature", err)
	}
	if _, err := Verify(append(append([]byte{}, message...), '\n'), []byte(line), []string{EncodePublicKey(pub)}); !errors.Is(err, ErrBadSignature) {
		t.Fatalf("Verify of an extended file error = %v, want ErrBadSignature", err)
	}
}

func TestVerifyRejectsWrongKey(t *testing.T) {
	_, priv := newKey(t)
	other, _ := newKey(t)
	line := Sign(priv, message)
	if _, err := Verify(message, []byte(line), []string{EncodePublicKey(other)}); !errors.Is(err, ErrUntrustedKey) {
		t.Fatalf("Verify with an untrusted key error = %v, want ErrUntrustedKey", err)
	}

	// A signature line that claims a trusted key id but was made by another
	// key must fail signature verification.
	pub, _ := newKey(t)
	sig, err := ParseSignature([]byte(line))
	if err != nil {
		t.Fatal(err)
	}
	sig.KeyID = KeyID(pub)
	forged := FormatSignature(sig)
	if _, err := Verify(message, []byte(forged), []string{EncodePublicKey(pub)}); !errors.Is(err, ErrBadSignature) {
		t.Fatalf("Verify of a forged key id error = %v, want ErrBadSignature", err)
	}

	if _, err := Verify(message, []byte(line), nil); err == nil {
		t.Fatal("Verify with no trusted keys succeeded")
	}
	if _, err := Verify(message, []byte(line), []string{"not base64!"}); err == nil {
		t.Fatal("Verify with a malformed trusted key succeeded")
	}
}

func TestVerifyMultipleTrustedKeys(t *testing.T) {
	oldPub, oldPriv := newKey(t)
	newPub, newPriv := newKey(t)
	trusted := []string{EncodePublicKey(oldPub), EncodePublicKey(newPub)}
	for name, priv := range map[string]ed25519.PrivateKey{"old": oldPriv, "new": newPriv} {
		id, err := Verify(message, []byte(Sign(priv, message)), trusted)
		if err != nil {
			t.Fatalf("%s key: Verify error = %v", name, err)
		}
		if want := KeyID(priv.Public().(ed25519.PublicKey)); id != want {
			t.Fatalf("%s key: id = %q, want %q", name, id, want)
		}
	}
	// After the old key is removed, its signatures are no longer accepted.
	if _, err := Verify(message, []byte(Sign(oldPriv, message)), trusted[1:]); !errors.Is(err, ErrUntrustedKey) {
		t.Fatalf("retired key error = %v, want ErrUntrustedKey", err)
	}
}

func TestParseSignatureRejectsMalformedLines(t *testing.T) {
	_, priv := newKey(t)
	valid := strings.TrimSuffix(Sign(priv, message), "\n")
	fields := strings.Fields(valid)
	shortSig := base64.StdEncoding.EncodeToString(make([]byte, 63))
	cases := map[string]string{
		"empty":            "",
		"newline only":     "\n",
		"two fields":       fields[0] + " " + fields[1],
		"four fields":      valid + " extra",
		"double space":     fields[0] + "  " + fields[1] + " " + fields[2],
		"tab separated":    strings.Join(fields, "\t"),
		"wrong scheme":     "aem-rsa " + fields[1] + " " + fields[2],
		"short key id":     fields[0] + " abcd " + fields[2],
		"uppercase key id": fields[0] + " " + strings.ToUpper(fields[1]) + " " + fields[2],
		"non-hex key id":   fields[0] + " zzzzzzzzzzzzzzzz " + fields[2],
		"bad base64":       fields[0] + " " + fields[1] + " !!!!",
		"short signature":  fields[0] + " " + fields[1] + " " + shortSig,
		"two lines":        valid + "\n" + valid + "\n",
		"trailing blank":   valid + "\n\n",
		"leading space":    " " + valid,
		"oversized":        valid + strings.Repeat(" ", MaxSignatureFileBytes),
	}
	for name, input := range cases {
		if _, err := ParseSignature([]byte(input)); err == nil {
			t.Errorf("%s: ParseSignature(%q) succeeded, want an error", name, input)
		}
	}
}

func TestParsePrivateKey(t *testing.T) {
	pub, priv := newKey(t)
	for name, encoded := range map[string]string{
		"seed":        base64.StdEncoding.EncodeToString(priv.Seed()),
		"full key":    base64.StdEncoding.EncodeToString(priv),
		"padded seed": "  " + base64.StdEncoding.EncodeToString(priv.Seed()) + "\n",
	} {
		key, err := ParsePrivateKey(encoded)
		if err != nil {
			t.Fatalf("%s: ParsePrivateKey error = %v", name, err)
		}
		if !key.Public().(ed25519.PublicKey).Equal(pub) {
			t.Fatalf("%s: parsed key has the wrong public key", name)
		}
	}

	mismatched := append(append([]byte{}, priv.Seed()...), make([]byte, 32)...)
	for name, encoded := range map[string]string{
		"empty":      "",
		"blank":      " \n",
		"bad base64": "not-base64",
		"short":      base64.StdEncoding.EncodeToString(make([]byte, 16)),
		"mismatched": base64.StdEncoding.EncodeToString(mismatched),
	} {
		if _, err := ParsePrivateKey(encoded); err == nil {
			t.Errorf("%s: ParsePrivateKey succeeded, want an error", name)
		}
	}
}

func TestParsePublicKey(t *testing.T) {
	pub, _ := newKey(t)
	parsed, err := ParsePublicKey(" " + EncodePublicKey(pub) + "\n")
	if err != nil || !parsed.Equal(pub) {
		t.Fatalf("ParsePublicKey = %v, %v", parsed, err)
	}
	if _, err := ParsePublicKey(base64.StdEncoding.EncodeToString(make([]byte, 31))); err == nil {
		t.Fatal("a 31-byte public key was accepted")
	}
}

func TestSPKIBase64MatchesX509(t *testing.T) {
	pub, _ := newKey(t)
	der, err := x509.MarshalPKIXPublicKey(pub)
	if err != nil {
		t.Fatal(err)
	}
	if got, want := SPKIBase64(pub), base64.StdEncoding.EncodeToString(der); got != want {
		t.Fatalf("SPKIBase64 = %s, want %s", got, want)
	}
}

func TestKeyIDIsStable(t *testing.T) {
	pub := ed25519.PublicKey(make([]byte, ed25519.PublicKeySize))
	// sha256 of 32 zero bytes starts with 66687aadf862bd77.
	if got := KeyID(pub); got != "66687aadf862bd77" {
		t.Fatalf("KeyID(zero key) = %s", got)
	}
}
