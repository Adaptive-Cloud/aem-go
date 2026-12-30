package main

import (
	"bytes"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"aem/internal/selfupdate"
	"aem/internal/selfupdate/releasesig"
)

type result struct {
	code   int
	stdout string
	stderr string
}

// runTool runs the tool with an empty aem trusted key list.
func runTool(t *testing.T, env map[string]string, args ...string) result {
	t.Helper()
	return runToolTrusting(t, nil, env, args...)
}

// runToolTrusting runs the tool as if aem update trusted the given keys.
func runToolTrusting(t *testing.T, trusted []string, env map[string]string, args ...string) result {
	t.Helper()
	var stdout, stderr bytes.Buffer
	code := run(args, &stdout, &stderr, func(name string) string { return env[name] }, trusted)
	return result{code: code, stdout: stdout.String(), stderr: stderr.String()}
}

// generateKey runs the generate subcommand in a temporary directory and
// returns the private seed and public key it wrote.
func generateKey(t *testing.T) (dir, private, public string) {
	t.Helper()
	dir = t.TempDir()
	privPath := filepath.Join(dir, "release.key")
	pubPath := filepath.Join(dir, "release.pub")
	res := runTool(t, nil, "generate", "--private-out", privPath, "--public-out", pubPath)
	if res.code != 0 {
		t.Fatalf("generate exit %d: %s", res.code, res.stderr)
	}
	privBytes, err := os.ReadFile(privPath)
	if err != nil {
		t.Fatal(err)
	}
	pubBytes, err := os.ReadFile(pubPath)
	if err != nil {
		t.Fatal(err)
	}
	private = strings.TrimSpace(string(privBytes))
	public = strings.TrimSpace(string(pubBytes))
	if strings.Contains(res.stdout, private) {
		t.Fatal("generate printed the private key")
	}
	pub, err := releasesig.ParsePublicKey(public)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(res.stdout, public) || !strings.Contains(res.stdout, releasesig.KeyID(pub)) {
		t.Fatalf("generate output %q lacks the public key or key id", res.stdout)
	}
	if runtime.GOOS != "windows" {
		info, err := os.Stat(privPath)
		if err != nil {
			t.Fatal(err)
		}
		if info.Mode().Perm() != 0600 {
			t.Fatalf("private key mode = %v, want 0600", info.Mode().Perm())
		}
	}
	return dir, private, public
}

func TestGenerateSignVerifyRoundTrip(t *testing.T) {
	dir, private, public := generateKey(t)
	in := filepath.Join(dir, "checksums.txt")
	sig := in + ".sig"
	if err := os.WriteFile(in, []byte("abc  aem_1.0.0_linux_amd64.tar.gz\n"), 0644); err != nil {
		t.Fatal(err)
	}

	env := map[string]string{signingKeyEnv: "\n " + private + " \n"}
	res := runToolTrusting(t, []string{public}, env, "sign", "--in", in, "--out", sig)
	if res.code != 0 {
		t.Fatalf("sign exit %d: %s", res.code, res.stderr)
	}
	if strings.Contains(res.stdout+res.stderr, private) {
		t.Fatal("sign printed the private key")
	}
	line, err := os.ReadFile(sig)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(string(line), releasesig.Scheme+" ") || !strings.HasSuffix(string(line), "\n") {
		t.Fatalf("unexpected signature file %q", line)
	}

	res = runTool(t, nil, "verify", "--in", in, "--sig", sig, "--public-key", public)
	if res.code != 0 || !strings.Contains(res.stdout, "OK") {
		t.Fatalf("verify exit %d: %s%s", res.code, res.stdout, res.stderr)
	}

	res = runTool(t, env, "public-key")
	if res.code != 0 || !strings.HasPrefix(res.stdout, public+" ") {
		t.Fatalf("public-key exit %d: %q", res.code, res.stdout)
	}
}

func TestVerifyRejectsTamperedFileAndWrongKey(t *testing.T) {
	dir, private, public := generateKey(t)
	_, _, otherPublic := generateKey(t)
	in := filepath.Join(dir, "checksums.txt")
	sig := in + ".sig"
	if err := os.WriteFile(in, []byte("original\n"), 0644); err != nil {
		t.Fatal(err)
	}
	if res := runToolTrusting(t, []string{public}, map[string]string{signingKeyEnv: private}, "sign", "--in", in, "--out", sig); res.code != 0 {
		t.Fatalf("sign exit %d: %s", res.code, res.stderr)
	}

	if res := runTool(t, nil, "verify", "--in", in, "--sig", sig, "--public-key", otherPublic); res.code != 1 {
		t.Fatalf("verify with the wrong key exit %d, want 1", res.code)
	}
	// Rotation: listing the signer among several keys succeeds.
	if res := runTool(t, nil, "verify", "--in", in, "--sig", sig, "--public-key", otherPublic, "--public-key", public); res.code != 0 {
		t.Fatalf("verify with rotated keys exit %d: %s", res.code, res.stderr)
	}

	if err := os.WriteFile(in, []byte("tampered\n"), 0644); err != nil {
		t.Fatal(err)
	}
	if res := runTool(t, nil, "verify", "--in", in, "--sig", sig, "--public-key", public); res.code != 1 {
		t.Fatalf("verify of a tampered file exit %d, want 1", res.code)
	}
}

func TestSignRequiresKey(t *testing.T) {
	dir := t.TempDir()
	in := filepath.Join(dir, "checksums.txt")
	out := in + ".sig"
	if err := os.WriteFile(in, []byte("data\n"), 0644); err != nil {
		t.Fatal(err)
	}
	for name, env := range map[string]map[string]string{
		"unset": nil,
		"empty": {signingKeyEnv: "  \n"},
	} {
		res := runTool(t, env, "sign", "--in", in, "--out", out)
		if res.code != 1 || !strings.Contains(res.stderr, signingKeyEnv+" is not set") {
			t.Fatalf("%s: sign exit %d, stderr %q; want a missing-key error", name, res.code, res.stderr)
		}
		if _, err := os.Stat(out); !os.IsNotExist(err) {
			t.Fatalf("%s: sign wrote a signature without a key", name)
		}
	}

	res := runTool(t, map[string]string{signingKeyEnv: "secret-but-not-base64"}, "sign", "--in", in, "--out", out)
	if res.code != 1 || strings.Contains(res.stderr, "secret-but-not-base64") {
		t.Fatalf("invalid key: exit %d, stderr %q; want an error that does not echo the key", res.code, res.stderr)
	}
}

func TestGenerateRefusesToOverwrite(t *testing.T) {
	dir := t.TempDir()
	priv := filepath.Join(dir, "release.key")
	pub := filepath.Join(dir, "release.pub")
	if err := os.WriteFile(priv, []byte("existing"), 0600); err != nil {
		t.Fatal(err)
	}
	res := runTool(t, nil, "generate", "--private-out", priv, "--public-out", pub)
	if res.code != 1 || !strings.Contains(res.stderr, "refusing to overwrite") {
		t.Fatalf("generate exit %d, stderr %q", res.code, res.stderr)
	}
	if data, _ := os.ReadFile(priv); string(data) != "existing" {
		t.Fatal("generate replaced an existing private key")
	}
	if _, err := os.Stat(pub); !os.IsNotExist(err) {
		t.Fatal("generate wrote a public key after refusing")
	}
}

func TestUsageErrors(t *testing.T) {
	for _, args := range [][]string{
		nil,
		{"bogus"},
		{"sign", "--in", "x"},
		{"verify", "--in", "x", "--sig", "y"},
		{"check-key", "extra"},
		{"generate", "--private-out", "x"},
		{"sign", "--in", "x", "--out", "y", "extra"},
	} {
		if res := runTool(t, nil, args...); res.code != 2 {
			t.Errorf("run(%q) exit %d, want 2", args, res.code)
		}
	}
}

// TestSignRefusesKeysAemDoesNotTrust covers the release gate: GoReleaser's
// signs step must fail, before anything is published, when the signing key
// is not one that aem update trusts.
func TestSignRefusesKeysAemDoesNotTrust(t *testing.T) {
	dir, private, public := generateKey(t)
	_, _, otherPublic := generateKey(t)
	in := filepath.Join(dir, "checksums.txt")
	sig := in + ".sig"
	if err := os.WriteFile(in, []byte("data\n"), 0644); err != nil {
		t.Fatal(err)
	}
	env := map[string]string{signingKeyEnv: private}

	for name, trusted := range map[string][]string{"no keys": nil, "other key": {otherPublic}} {
		res := runToolTrusting(t, trusted, env, "sign", "--in", in, "--out", sig)
		if res.code != 1 || !strings.Contains(res.stderr, "not trusted by aem update") || !strings.Contains(res.stderr, public) {
			t.Fatalf("%s: sign exit %d, stderr %q; want an untrusted-key error naming %s", name, res.code, res.stderr, public)
		}
		if _, err := os.Stat(sig); !os.IsNotExist(err) {
			t.Fatalf("%s: sign wrote a signature with an untrusted key", name)
		}
		if res := runToolTrusting(t, trusted, env, "check-key"); res.code != 1 || !strings.Contains(res.stderr, "not trusted by aem update") {
			t.Fatalf("%s: check-key exit %d, stderr %q; want an untrusted-key error", name, res.code, res.stderr)
		}
	}

	// The explicit opt-out still works for local experiments.
	if res := runTool(t, env, "sign", "--in", in, "--out", sig, "--allow-untrusted-key"); res.code != 0 {
		t.Fatalf("sign --allow-untrusted-key exit %d: %s", res.code, res.stderr)
	}

	trusted := []string{otherPublic, public}
	if res := runToolTrusting(t, trusted, env, "check-key"); res.code != 0 || !strings.Contains(res.stdout, "OK") {
		t.Fatalf("check-key with a trusted key exit %d: %s%s", res.code, res.stdout, res.stderr)
	}
	if res := runToolTrusting(t, trusted, env, "sign", "--in", in, "--out", sig); res.code != 0 {
		t.Fatalf("sign with a trusted key exit %d: %s", res.code, res.stderr)
	}
}

func TestVerifyWithAemKeys(t *testing.T) {
	dir, private, public := generateKey(t)
	_, _, otherPublic := generateKey(t)
	in := filepath.Join(dir, "checksums.txt")
	sig := in + ".sig"
	if err := os.WriteFile(in, []byte("data\n"), 0644); err != nil {
		t.Fatal(err)
	}
	if res := runTool(t, map[string]string{signingKeyEnv: private}, "sign", "--in", in, "--out", sig, "--allow-untrusted-key"); res.code != 0 {
		t.Fatalf("sign exit %d: %s", res.code, res.stderr)
	}
	if res := runToolTrusting(t, []string{public}, nil, "verify", "--in", in, "--sig", sig, "--aem-keys"); res.code != 0 {
		t.Fatalf("verify --aem-keys exit %d: %s", res.code, res.stderr)
	}
	if res := runToolTrusting(t, []string{otherPublic}, nil, "verify", "--in", in, "--sig", sig, "--aem-keys"); res.code != 1 {
		t.Fatalf("verify --aem-keys with an untrusted signer exit %d, want 1", res.code)
	}
	if res := runTool(t, nil, "verify", "--in", in, "--sig", sig, "--aem-keys"); res.code != 1 || !strings.Contains(res.stderr, "trusts no release signing keys") {
		t.Fatalf("verify --aem-keys without trusted keys exit %d, stderr %q", res.code, res.stderr)
	}
}

// TestMainUsesAemTrustedKeys checks that the keys the tool trusts are the
// ones selfupdate embeds, read from code rather than from the source text
// (where a commented-out key would also match).
func TestMainUsesAemTrustedKeys(t *testing.T) {
	keys := selfupdate.TrustedReleaseKeys()
	if len(keys) == 0 {
		t.Fatal("selfupdate trusts no release keys")
	}
	for _, encoded := range keys {
		if _, err := releasesig.ParsePublicKey(encoded); err != nil {
			t.Fatalf("trusted key %q: %v", encoded, err)
		}
	}
	keys[0] = "mutated"
	if selfupdate.TrustedReleaseKeys()[0] == "mutated" {
		t.Fatal("TrustedReleaseKeys returned the embedded slice instead of a copy")
	}
}
