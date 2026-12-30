package selfupdate

import (
	"aem/internal/selfupdate/releasesig"
	"bytes"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"testing"
)

// The install scripts verify checksums.txt.sig themselves. These tests run
// the verifier helpers of scripts/install.sh and scripts/install.ps1 (the
// code between their "aem release signature helpers" markers) against
// signatures made by releasesig, the code `aem update` uses.

const (
	helpersStartMarker = "# >>> aem release signature helpers >>>"
	helpersEndMarker   = "# <<< aem release signature helpers <<<"
)

// extractSignatureHelpers writes the marked helper block of script to a file
// in dir and returns its path.
func extractSignatureHelpers(t *testing.T, script, dir, name string) string {
	t.Helper()
	data, err := os.ReadFile(filepath.Join("..", "..", "scripts", script))
	if err != nil {
		t.Fatal(err)
	}
	text := strings.ReplaceAll(string(data), "\r\n", "\n")
	start := strings.Index(text, helpersStartMarker)
	end := strings.Index(text, helpersEndMarker)
	if start < 0 || end < start {
		t.Fatalf("%s has no %q ... %q block", script, helpersStartMarker, helpersEndMarker)
	}
	path := filepath.Join(dir, name)
	if err := os.WriteFile(path, []byte(text[start:end+len(helpersEndMarker)]+"\n"), 0644); err != nil {
		t.Fatal(err)
	}
	return path
}

// signedRelease is a checksums.txt with signatures for the script tests.
type signedRelease struct {
	pub        ed25519.PublicKey
	checksums  string // signed checksums.txt
	signature  string // valid checksums.txt.sig
	tampered   string // checksums.txt with one byte changed
	badSig     string // checksums.txt.sig with a corrupted signature
	foreignSig string // a valid signature by an untrusted key
	garbage    string // a random file named checksums.txt.sig
}

func writeSignedRelease(t *testing.T, dir string) signedRelease {
	t.Helper()
	pub, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	_, otherPriv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	// Bytes that tools tend to mangle: NUL, high bytes, CRLF, no final newline.
	message := []byte("0123abcd  aem_1.2.3_linux_amd64.tar.gz\r\n\x00\xff\x80 tail")
	line := releasesig.Sign(priv, message)
	parsed, err := releasesig.ParseSignature([]byte(line))
	if err != nil {
		t.Fatal(err)
	}
	parsed.Signature[10] ^= 0x01
	write := func(name string, content []byte) string {
		path := filepath.Join(dir, name)
		if err := os.WriteFile(path, content, 0644); err != nil {
			t.Fatal(err)
		}
		return path
	}
	tampered := append([]byte{}, message...)
	tampered[0] = '9'
	return signedRelease{
		pub:        pub,
		checksums:  write("checksums.txt", message),
		signature:  write("checksums.txt.sig", []byte(line)),
		tampered:   write("tampered.txt", tampered),
		badSig:     write("bad.sig", []byte(releasesig.FormatSignature(parsed))),
		foreignSig: write("foreign.sig", []byte(releasesig.Sign(otherPriv, message))),
		garbage:    write("garbage.sig", []byte("not a signature\n")),
	}
}

type scriptResult struct {
	code   int
	stdout string
	stderr string
}

func runScript(t *testing.T, env []string, name string, args ...string) scriptResult {
	t.Helper()
	cmd := exec.Command(name, args...)
	cmd.Env = append(os.Environ(), env...)
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	err := cmd.Run()
	code := 0
	var exitErr *exec.ExitError
	if errors.As(err, &exitErr) {
		code = exitErr.ExitCode()
	} else if err != nil {
		t.Fatalf("run %s: %v", name, err)
	}
	return scriptResult{code: code, stdout: stdout.String(), stderr: stderr.String()}
}

// installShHarness sources the install.sh helpers, trusts only pub and runs
// "$@" after the optional setup snippet. Like install.sh, which calls the
// helpers on the left of ||, it runs them with set -e suspended.
func installShHarness(t *testing.T, dir string, pub ed25519.PublicKey, setup string) string {
	t.Helper()
	helpers := extractSignatureHelpers(t, "install.sh", dir, "install-helpers.sh")
	harness := filepath.Join(dir, "harness.sh")
	content := "set -euo pipefail\n" +
		". " + shellQuote(helpers) + "\n" +
		"trusted_release_keys=" + shellQuote(releasesig.KeyID(pub)+":"+releasesig.SPKIBase64(pub)) + "\n" +
		"github_repository=example/aem\n" +
		setup + "\n" +
		"status=0\n" +
		"\"$@\" || status=$?\n" +
		"exit \"$status\"\n"
	if err := os.WriteFile(harness, []byte(content), 0644); err != nil {
		t.Fatal(err)
	}
	return harness
}

func shellQuote(value string) string {
	return "'" + strings.ReplaceAll(value, "'", `'\''`) + "'"
}

func requireBash(t *testing.T) string {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("install.sh does not run on Windows")
	}
	bash, err := exec.LookPath("bash")
	if err != nil {
		t.Skip("bash is not installed")
	}
	return bash
}

// checkShVerifier runs verify_release_signature for every case with the
// backend that setup selects.
func checkShVerifier(t *testing.T, bash string, setup string) {
	t.Helper()
	dir := t.TempDir()
	release := writeSignedRelease(t, dir)
	harness := installShHarness(t, dir, release.pub, setup)
	verify := func(checksums, sig string) scriptResult {
		return runScript(t, nil, bash, harness, "verify_release_signature", checksums, sig, dir)
	}

	if res := verify(release.checksums, release.signature); res.code != 0 || strings.TrimSpace(res.stdout) != releasesig.KeyID(release.pub) {
		t.Fatalf("valid signature: exit %d, stdout %q, stderr %q", res.code, res.stdout, res.stderr)
	}
	for name, args := range map[string][2]string{
		"tampered checksums":  {release.tampered, release.signature},
		"corrupted signature": {release.checksums, release.badSig},
		"untrusted key":       {release.checksums, release.foreignSig},
		"garbage signature":   {release.checksums, release.garbage},
	} {
		if res := verify(args[0], args[1]); res.code != 1 {
			t.Errorf("%s: exit %d, want 1 (stdout %q, stderr %q)", name, res.code, res.stdout, res.stderr)
		}
	}
}

func TestInstallShVerifiesSignaturesWithOpenSSL3(t *testing.T) {
	bash := requireBash(t)
	probe := installShHarness(t, t.TempDir(), make(ed25519.PublicKey, ed25519.PublicKeySize), "")
	if res := runScript(t, nil, bash, probe, "find_openssl3"); res.code != 0 {
		t.Skip("OpenSSL 3 is not installed")
	}
	checkShVerifier(t, bash, `bc_command=aem-test-missing-bc`)
}

func TestInstallShVerifiesSignaturesWithBc(t *testing.T) {
	bash := requireBash(t)
	if _, err := exec.LookPath("bc"); err != nil {
		t.Skip("bc is not installed")
	}
	// No OpenSSL 3 candidates: the macOS (LibreSSL) and OpenSSL 1.x path.
	checkShVerifier(t, bash, `openssl3_candidates=""`)
}

// TestInstallShBcVerifierMatchesGo runs the bc Ed25519 verifier on several
// keys, so both signs of the public key's x coordinate are exercised.
func TestInstallShBcVerifierMatchesGo(t *testing.T) {
	bash := requireBash(t)
	if _, err := exec.LookPath("bc"); err != nil {
		t.Skip("bc is not installed")
	}
	dir := t.TempDir()
	harness := installShHarness(t, dir, make(ed25519.PublicKey, ed25519.PublicKeySize), "")
	message := filepath.Join(dir, "message")
	content := []byte("checksums\n")
	if err := os.WriteFile(message, content, 0644); err != nil {
		t.Fatal(err)
	}
	signs := map[byte]bool{}
	for i := 0; i < 4 || len(signs) < 2; i++ {
		if i > 64 {
			t.Fatal("could not generate keys with both x signs")
		}
		pub, priv, err := ed25519.GenerateKey(rand.Reader)
		if err != nil {
			t.Fatal(err)
		}
		signs[pub[31]>>7] = true
		sig := ed25519.Sign(priv, content)
		if res := runScript(t, nil, bash, harness, "verify_ed25519_bc", message, hexString(pub), hexString(sig)); res.code != 0 {
			t.Fatalf("key %x: bc rejected a valid signature (stderr %q)", pub, res.stderr)
		}
		sig[63] ^= 0x10
		if res := runScript(t, nil, bash, harness, "verify_ed25519_bc", message, hexString(pub), hexString(sig)); res.code == 0 {
			t.Fatalf("key %x: bc accepted a corrupted signature", pub)
		}
	}
}

func sha256Sum(data []byte) []byte {
	sum := sha256.Sum256(data)
	return sum[:]
}

func hexString(data []byte) string {
	const digits = "0123456789abcdef"
	out := make([]byte, 0, 2*len(data))
	for _, b := range data {
		out = append(out, digits[b>>4], digits[b&0x0f])
	}
	return string(out)
}

// TestInstallShFailsClosedWithoutVerifier covers the macOS default: openssl is
// LibreSSL and bc is missing. The install must be refused unless
// AEM_ALLOW_UNVERIFIED_INSTALL=1 is set, and even then a malformed or
// untrusted signature stays fatal.
func TestInstallShFailsClosedWithoutVerifier(t *testing.T) {
	bash := requireBash(t)
	dir := t.TempDir()
	release := writeSignedRelease(t, dir)
	fakeBin := filepath.Join(dir, "fake-bin")
	if err := os.Mkdir(fakeBin, 0755); err != nil {
		t.Fatal(err)
	}
	libressl := "#!/bin/sh\necho 'LibreSSL 3.3.6'\n"
	if err := os.WriteFile(filepath.Join(fakeBin, "openssl"), []byte(libressl), 0755); err != nil {
		t.Fatal(err)
	}
	setup := `PATH=` + shellQuote(fakeBin) + `:$PATH
openssl3_candidates=openssl
bc_command=aem-test-missing-bc`
	harness := installShHarness(t, dir, release.pub, setup)
	check := func(env []string, checksums, sig string) scriptResult {
		return runScript(t, env, bash, harness, "check_release_signature", checksums, sig, dir, "v1.2.3", "aem_1.2.3_darwin_arm64.tar.gz")
	}

	res := runScript(t, nil, bash, harness, "verify_release_signature", release.checksums, release.signature, dir)
	if res.code != 10 {
		t.Fatalf("verify without a verifier: exit %d, want 10 (stderr %q)", res.code, res.stderr)
	}

	noOptIn := []string{"AEM_ALLOW_UNVERIFIED_INSTALL=", "AEM_ALLOW_UNSIGNED_UPDATE=1"}
	for name, checksums := range map[string]string{"genuine": release.checksums, "replaced": release.tampered} {
		res := check(noOptIn, checksums, release.signature)
		if res.code != 1 || !strings.Contains(res.stderr, "Refusing to install v1.2.3") || !strings.Contains(res.stderr, "AEM_ALLOW_UNVERIFIED_INSTALL=1") {
			t.Errorf("%s checksums without opt-in: exit %d, stderr %q; want a refusal", name, res.code, res.stderr)
		}
	}

	optIn := []string{"AEM_ALLOW_UNVERIFIED_INSTALL=1"}
	if res := check(optIn, release.checksums, release.signature); res.code != 0 || !strings.Contains(res.stderr, "NOT verified") {
		t.Errorf("explicit opt-in: exit %d, stderr %q; want a warning and success", res.code, res.stderr)
	}
	for name, sig := range map[string]string{"garbage": release.garbage, "untrusted key": release.foreignSig} {
		if res := check(optIn, release.checksums, sig); res.code != 1 || !strings.Contains(res.stderr, "refusing to install") {
			t.Errorf("%s signature with opt-in: exit %d, stderr %q; want a refusal", name, res.code, res.stderr)
		}
	}
}

func TestInstallShCheckReleaseSignatureRefusesInvalidSignature(t *testing.T) {
	bash := requireBash(t)
	dir := t.TempDir()
	release := writeSignedRelease(t, dir)
	probe := installShHarness(t, dir, release.pub, "")
	if res := runScript(t, nil, bash, probe, "can_verify_with_bc"); res.code != 0 {
		if res := runScript(t, nil, bash, probe, "find_openssl3"); res.code != 0 {
			t.Skip("neither OpenSSL 3 nor bc is installed")
		}
	}
	// The opt-in only covers a missing verifier, never a failed check.
	env := []string{"AEM_ALLOW_UNVERIFIED_INSTALL=1", "AEM_ALLOW_UNSIGNED_UPDATE=1"}
	res := runScript(t, env, bash, probe, "check_release_signature", release.tampered, release.signature, dir, "v1.2.3", "a.tar.gz")
	if res.code != 1 || !strings.Contains(res.stderr, "refusing to install") {
		t.Fatalf("tampered checksums: exit %d, stderr %q; want a refusal", res.code, res.stderr)
	}
	res = runScript(t, nil, bash, probe, "check_release_signature", release.checksums, release.signature, dir, "v1.2.3", "a.tar.gz")
	if res.code != 0 || !strings.Contains(res.stdout, "Verified the checksums.txt signature of v1.2.3") {
		t.Fatalf("valid signature: exit %d, stdout %q, stderr %q", res.code, res.stdout, res.stderr)
	}
}

// powerShells lists the PowerShell executables available to run install.ps1
// helpers: Windows PowerShell 5.1 and PowerShell 7 when installed.
func powerShells(t *testing.T) []string {
	t.Helper()
	var shells []string
	for _, name := range []string{"pwsh", "powershell"} {
		if path, err := exec.LookPath(name); err == nil {
			shells = append(shells, path)
		}
	}
	if len(shells) == 0 {
		t.Skip("PowerShell is not installed")
	}
	return shells
}

func psQuote(value string) string {
	return "'" + strings.ReplaceAll(value, "'", "''") + "'"
}

func TestInstallPowerShellVerifiesSignatures(t *testing.T) {
	shells := powerShells(t)
	dir := t.TempDir()
	release := writeSignedRelease(t, dir)
	helpers := extractSignatureHelpers(t, "install.ps1", dir, "install-helpers.ps1")
	cases := []struct {
		name, checksums, sig string
		ok                   bool
	}{
		{"valid", release.checksums, release.signature, true},
		{"tampered", release.tampered, release.signature, false},
		{"corrupted", release.checksums, release.badSig, false},
		{"untrusted", release.checksums, release.foreignSig, false},
		{"garbage", release.checksums, release.garbage, false},
	}
	var script strings.Builder
	script.WriteString("$ErrorActionPreference = 'Stop'\n")
	script.WriteString(". " + psQuote(helpers) + "\n")
	script.WriteString("$trustedReleaseKeys = @(" + psQuote(base64.StdEncoding.EncodeToString(release.pub)) + ")\n")
	for _, c := range cases {
		script.WriteString("try { $id = Test-AemReleaseSignature " + psQuote(c.checksums) + " " + psQuote(c.sig) +
			"; Write-Output ('" + c.name + " OK ' + $id) } catch { Write-Output ('" + c.name + " ERR ' + $_.Exception.Message) }\n")
	}
	harness := filepath.Join(dir, "harness.ps1")
	if err := os.WriteFile(harness, []byte(script.String()), 0644); err != nil {
		t.Fatal(err)
	}

	for _, shell := range shells {
		res := runScript(t, nil, shell, "-NoProfile", "-NonInteractive", "-ExecutionPolicy", "Bypass", "-File", harness)
		if res.code != 0 {
			t.Fatalf("%s: exit %d, stdout %q, stderr %q", shell, res.code, res.stdout, res.stderr)
		}
		lines := strings.Split(strings.TrimSpace(strings.ReplaceAll(res.stdout, "\r\n", "\n")), "\n")
		if len(lines) != len(cases) {
			t.Fatalf("%s: got %d result lines, want %d: %q (stderr %q)", shell, len(lines), len(cases), res.stdout, res.stderr)
		}
		for i, c := range cases {
			want := c.name + " ERR "
			if c.ok {
				want = c.name + " OK " + releasesig.KeyID(release.pub)
			}
			if !strings.HasPrefix(lines[i], want) {
				t.Errorf("%s: %s: got %q, want prefix %q", shell, c.name, lines[i], want)
			}
		}
	}
}

// fakeCurl serves files from $FAKE_RELEASE_DIR by the last path element of
// the URL (the GitHub API request gets release.json), so install.sh can run
// end to end without network access.
const fakeCurl = `#!/bin/sh
out=""
url=""
while [ "$#" -gt 0 ]; do
  case "$1" in
    -o|-H) [ "$1" = "-o" ] && out="$2"; shift 2 ;;
    -*) shift ;;
    *) url="$1"; shift ;;
  esac
done
case "$url" in
  https://api.github.com/*) name=release.json ;;
  *) name="${url##*/}" ;;
esac
[ -f "$FAKE_RELEASE_DIR/$name" ] || exit 22
if [ -n "$out" ]; then cp "$FAKE_RELEASE_DIR/$name" "$out"; else cat "$FAKE_RELEASE_DIR/$name"; fi
`

// toolsWithout returns a PATH directory linking the tools install.sh needs,
// leaving out bc and openssl, with fake curl and a fake LibreSSL openssl.
func toolsWithout(t *testing.T, dir string) string {
	t.Helper()
	bin := filepath.Join(dir, "tools")
	if err := os.Mkdir(bin, 0755); err != nil {
		t.Fatal(err)
	}
	for _, tool := range []string{"awk", "cat", "chmod", "cp", "dirname", "env", "grep", "gzip", "install", "mkdir", "mktemp", "mv", "od", "rm", "sed", "sh", "sha256sum", "shasum", "tar", "touch", "tr", "uname", "wc"} {
		if path, err := exec.LookPath(tool); err == nil {
			if err := os.Symlink(path, filepath.Join(bin, tool)); err != nil {
				t.Fatal(err)
			}
		}
	}
	for name, content := range map[string]string{"curl": fakeCurl, "openssl": "#!/bin/sh\necho 'LibreSSL 3.3.6'\n"} {
		if err := os.WriteFile(filepath.Join(bin, name), []byte(content), 0755); err != nil {
			t.Fatal(err)
		}
	}
	return bin
}

// TestInstallShEndToEndRefusesReplacedRelease runs the real install.sh (with
// a test key trusted) against a release whose archive and checksums.txt were
// replaced while the original checksums.txt.sig was kept, on a machine with
// LibreSSL and no bc. It must exit non-zero without installing anything,
// while the genuine release installs only with AEM_ALLOW_UNVERIFIED_INSTALL=1
// or a working verifier.
func TestInstallShEndToEndRefusesReplacedRelease(t *testing.T) {
	bash := requireBash(t)
	if runtime.GOOS != "linux" && runtime.GOOS != "darwin" {
		t.Skip("install.sh supports only macOS and Linux")
	}
	if _, err := exec.LookPath("tar"); err != nil {
		t.Skip("tar is not installed")
	}
	dir := t.TempDir()
	pub, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	script, err := os.ReadFile(filepath.Join("..", "..", "scripts", "install.sh"))
	if err != nil {
		t.Fatal(err)
	}
	keyLine := regexp.MustCompile(`(?m)^trusted_release_keys="[^"]*"$`)
	if !keyLine.Match(script) {
		t.Fatal("install.sh does not define trusted_release_keys")
	}
	script = keyLine.ReplaceAll(script, []byte(`trusted_release_keys="`+releasesig.KeyID(pub)+":"+releasesig.SPKIBase64(pub)+`"`))
	installer := filepath.Join(dir, "install.sh")
	if err := os.WriteFile(installer, script, 0755); err != nil {
		t.Fatal(err)
	}

	archiveName := "aem_1.2.3_" + runtime.GOOS + "_" + runtime.GOARCH + ".tar.gz"
	makeRelease := func(name, binary string) (string, []byte) {
		release := filepath.Join(dir, name)
		payload := filepath.Join(dir, name+"-payload")
		for _, d := range []string{release, payload} {
			if err := os.Mkdir(d, 0755); err != nil {
				t.Fatal(err)
			}
		}
		if err := os.WriteFile(filepath.Join(payload, "aem"), []byte(binary), 0755); err != nil {
			t.Fatal(err)
		}
		archive := filepath.Join(release, archiveName)
		if out, err := exec.Command("tar", "-czf", archive, "-C", payload, "aem").CombinedOutput(); err != nil {
			t.Fatalf("tar: %v: %s", err, out)
		}
		data, err := os.ReadFile(archive)
		if err != nil {
			t.Fatal(err)
		}
		checksums := []byte(hexString(sha256Sum(data)) + "  " + archiveName + "\n")
		if err := os.WriteFile(filepath.Join(release, "checksums.txt"), checksums, 0644); err != nil {
			t.Fatal(err)
		}
		json := `{"tag_name": "v1.2.3", "assets": [` +
			`{"browser_download_url": "https://example.invalid/dl/` + archiveName + `"},` +
			`{"browser_download_url": "https://example.invalid/dl/checksums.txt"},` +
			`{"browser_download_url": "https://example.invalid/dl/checksums.txt.sig"}]}`
		if err := os.WriteFile(filepath.Join(release, "release.json"), []byte(json), 0644); err != nil {
			t.Fatal(err)
		}
		return release, checksums
	}
	genuine, genuineChecksums := makeRelease("genuine", "#!/bin/sh\necho genuine\n")
	signature := []byte(releasesig.Sign(priv, genuineChecksums))
	if err := os.WriteFile(filepath.Join(genuine, "checksums.txt.sig"), signature, 0644); err != nil {
		t.Fatal(err)
	}
	replaced, _ := makeRelease("replaced", "#!/bin/sh\necho attacker\n")
	if err := os.WriteFile(filepath.Join(replaced, "checksums.txt.sig"), signature, 0644); err != nil {
		t.Fatal(err)
	}

	tools := toolsWithout(t, dir)
	runs := 0
	install := func(path, release string, extraEnv ...string) (scriptResult, string) {
		runs++
		home := filepath.Join(dir, fmt.Sprintf("home%d", runs))
		env := []string{
			"PATH=" + path,
			"HOME=" + home,
			"TMPDIR=" + dir,
			"FAKE_RELEASE_DIR=" + release,
			"AEM_ALLOW_UNSIGNED_UPDATE=",
			"AEM_ALLOW_UNVERIFIED_INSTALL=",
		}
		for _, entry := range extraEnv {
			if entry != "" {
				env = append(env, entry)
			}
		}
		res := runScript(t, env, bash, installer, "--aem-home", filepath.Join(home, ".aem"), "--no-profile", "--no-android")
		return res, filepath.Join(home, ".aem", "bin", "aem")
	}
	installed := func(binary string) string {
		data, _ := os.ReadFile(binary)
		return string(data)
	}

	// LibreSSL and no bc: the replaced release must be refused (by the
	// missing verifier, or by a Homebrew openssl@3 at its fixed path).
	res, binary := install(tools, replaced)
	if res.code == 0 || installed(binary) != "" {
		t.Fatalf("install.sh installed a replaced release without a verifier (stdout %q, stderr %q)", res.stdout, res.stderr)
	}
	res, binary = install(tools, genuine)
	if res.code == 0 {
		if !strings.Contains(res.stdout, "Verified the checksums.txt signature") {
			t.Fatalf("install.sh succeeded without verifying or opting in (stdout %q, stderr %q)", res.stdout, res.stderr)
		}
	} else if !strings.Contains(res.stderr, "Refusing to install v1.2.3") || installed(binary) != "" {
		t.Fatalf("genuine release without a verifier: exit %d, stderr %q; want a refusal", res.code, res.stderr)
	}
	res, binary = install(tools, genuine, "AEM_ALLOW_UNVERIFIED_INSTALL=1")
	if res.code != 0 || !strings.Contains(installed(binary), "genuine") {
		t.Fatalf("genuine release with the opt-in: exit %d (stdout %q, stderr %q)", res.code, res.stdout, res.stderr)
	}

	// With the system's verifier (OpenSSL 3 or bc), when there is one.
	probe := installShHarness(t, t.TempDir(), pub, "")
	if runScript(t, nil, bash, probe, "find_openssl3").code != 0 && runScript(t, nil, bash, probe, "can_verify_with_bc").code != 0 {
		t.Log("neither OpenSSL 3 nor bc is installed; skipping the verified install")
		return
	}
	system := tools + string(os.PathListSeparator) + os.Getenv("PATH")
	// The fake LibreSSL would shadow a real openssl; drop it.
	if err := os.Remove(filepath.Join(tools, "openssl")); err != nil {
		t.Fatal(err)
	}
	for _, optIn := range []string{"", "AEM_ALLOW_UNVERIFIED_INSTALL=1"} {
		res, binary = install(system, replaced, optIn)
		if res.code == 0 || installed(binary) != "" || !strings.Contains(res.stderr, "Signature verification of checksums.txt failed") {
			t.Fatalf("replaced release with a verifier (%q): exit %d, stderr %q; want a signature failure", optIn, res.code, res.stderr)
		}
	}
	res, binary = install(system, genuine)
	if res.code != 0 || !strings.Contains(res.stdout, "Verified the checksums.txt signature of v1.2.3") || !strings.Contains(installed(binary), "genuine") {
		t.Fatalf("genuine release with a verifier: exit %d (stdout %q, stderr %q)", res.code, res.stdout, res.stderr)
	}
}
