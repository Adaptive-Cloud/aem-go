package selfupdate

import (
	"aem/internal/selfupdate/releasesig"
	"aem/pkg/logger"
	"crypto/ed25519"
	"fmt"
	"os"
	"regexp"
	"strings"
	"testing"
)

// expectRefusedUpdate runs an update that must fail with an error containing
// every string in want, and checks that neither the executable nor the
// archive download happened.
func expectRefusedUpdate(t *testing.T, service *Service, handler *testArchiveServer, want ...string) {
	t.Helper()
	exe := writeFakeExecutable(t)
	_, err := service.Update("1.1.0", "", exe, false)
	if err == nil {
		t.Fatal("the update succeeded, want it refused")
	}
	for _, fragment := range want {
		if !strings.Contains(err.Error(), fragment) {
			t.Errorf("error %q does not mention %q", err, fragment)
		}
	}
	if installed, _ := os.ReadFile(exe); string(installed) != "old aem build" {
		t.Error("a refused update modified the executable")
	}
	if n := handler.archiveRequests.Load(); n != 0 {
		t.Errorf("the archive was downloaded %d times before the signature was verified", n)
	}
}

func TestUpdateRefusesReleaseWithoutSignature(t *testing.T) {
	t.Setenv(AllowUnsignedEnv, "")
	server := newTestServer(t, "v1.2.3", "v1.1.0", buildTestArchive(t))
	handler := server.Config.Handler.(*testArchiveServer)
	handler.omitSignature = true

	expectRefusedUpdate(t, newTestService(t, server), handler, "v1.2.3", "checksums.txt.sig", AllowUnsignedEnv+"=1")
}

func TestUpdateAllowsUnsignedReleaseWithEscapeHatch(t *testing.T) {
	t.Setenv(AllowUnsignedEnv, "1")
	server := newTestServer(t, "v1.2.3", "v1.1.0", buildTestArchive(t))
	server.Config.Handler.(*testArchiveServer).omitSignature = true
	exe := writeFakeExecutable(t)

	if _, err := newTestService(t, server).Update("1.1.0", "", exe, false); err != nil {
		t.Fatalf("Update with %s=1 error = %v", AllowUnsignedEnv, err)
	}
	if installed, _ := os.ReadFile(exe); string(installed) != testBinaryContent {
		t.Fatal("the unsigned release was not installed")
	}
}

func TestUpdateEscapeHatchNeedsExactlyOne(t *testing.T) {
	t.Setenv(AllowUnsignedEnv, "yes")
	server := newTestServer(t, "v1.2.3", "v1.1.0", buildTestArchive(t))
	handler := server.Config.Handler.(*testArchiveServer)
	handler.omitSignature = true
	expectRefusedUpdate(t, newTestService(t, server), handler, "checksums.txt.sig")
}

func TestUpdateRefusesInvalidSignature(t *testing.T) {
	_, otherKey, err := ed25519.GenerateKey(nil)
	if err != nil {
		t.Fatal(err)
	}
	cases := map[string]func(h *testArchiveServer){
		"untrusted key": func(h *testArchiveServer) {
			h.signature = []byte(releasesig.Sign(otherKey, h.checksums))
		},
		"malformed": func(h *testArchiveServer) {
			h.signature = []byte("not a signature\n")
		},
		"empty": func(h *testArchiveServer) {
			h.signature = nil
		},
		"signature of other data": func(h *testArchiveServer) {
			h.signature = []byte(releasesig.Sign(testSigningKey, []byte("other data")))
		},
		// An attacker who replaces the archive also has to replace
		// checksums.txt, which breaks the signature.
		"tampered checksums": func(h *testArchiveServer) {
			h.archive = append([]byte("evil"), h.archive...)
			h.checksums = append([]byte(strings.Repeat("0", 64)+"  extra.tar.gz\n"), h.checksums...)
		},
	}
	for name, tamper := range cases {
		for _, escapeHatch := range []string{"", "1"} {
			t.Run(fmt.Sprintf("%s/%s=%q", name, AllowUnsignedEnv, escapeHatch), func(t *testing.T) {
				// A present but invalid signature is refused even when
				// unsigned releases are allowed.
				t.Setenv(AllowUnsignedEnv, escapeHatch)
				server := newTestServer(t, "v1.2.3", "v1.1.0", buildTestArchive(t))
				handler := server.Config.Handler.(*testArchiveServer)
				tamper(handler)
				expectRefusedUpdate(t, newTestService(t, server), handler,
					"v1.2.3", "checksums.txt.sig", "not a valid signature")
			})
		}
	}
}

func TestUpdateAcceptsAnyTrustedKeyDuringRotation(t *testing.T) {
	t.Setenv(AllowUnsignedEnv, "")
	_, otherKey, err := ed25519.GenerateKey(nil)
	if err != nil {
		t.Fatal(err)
	}
	server := newTestServer(t, "v1.2.3", "v1.1.0", buildTestArchive(t))
	service := newTestService(t, server)
	service.trustedKeys = []string{testPublicKey(otherKey), testPublicKey(testSigningKey)}
	exe := writeFakeExecutable(t)
	if _, err := service.Update("1.1.0", "", exe, false); err != nil {
		t.Fatalf("Update with rotated keys error = %v", err)
	}
	if installed, _ := os.ReadFile(exe); string(installed) != testBinaryContent {
		t.Fatal("the release signed by the second trusted key was not installed")
	}
}

func TestUpdateRejectsUntrustedSignatureHost(t *testing.T) {
	t.Setenv(AllowUnsignedEnv, "1")
	server := releaseServer(t, func(base string) string {
		name := testAssetName("1.2.3")
		return fmt.Sprintf(`{
  "tag_name": "v1.2.3",
  "assets": [
    {"name": %q, "browser_download_url": %q},
    {"name": "checksums.txt", "browser_download_url": %q},
    {"name": "checksums.txt.sig", "browser_download_url": "https://evil.example.invalid/checksums.txt.sig"}
  ]
}`, name, base+"/dl/"+name, base+"/dl/checksums.txt")
	})
	service := newTestService(t, server)
	if _, err := service.Update("1.0.0", "", writeFakeExecutable(t), false); err == nil || !strings.Contains(err.Error(), "asset URL") {
		t.Fatalf("Update error = %v, want an asset URL error", err)
	}
}

func TestNewServiceTrustsEmbeddedKeys(t *testing.T) {
	service := NewService(logger.New(false), t.TempDir())
	if len(service.trustedKeys) == 0 || len(service.trustedKeys) != len(trustedReleaseKeys) {
		t.Fatalf("NewService trusts %d keys, want the %d embedded keys", len(service.trustedKeys), len(trustedReleaseKeys))
	}
	seen := map[string]bool{}
	for _, encoded := range trustedReleaseKeys {
		pub, err := releasesig.ParsePublicKey(encoded)
		if err != nil {
			t.Fatalf("embedded key %q: %v", encoded, err)
		}
		id := releasesig.KeyID(pub)
		if seen[id] {
			t.Fatalf("embedded key id %s is listed twice", id)
		}
		seen[id] = true
	}
}

// TestInstallScriptsTrustTheSameKeys keeps the keys install.sh and
// install.ps1 verify checksums.txt.sig with in sync with trustedReleaseKeys.
func TestInstallScriptsTrustTheSameKeys(t *testing.T) {
	script, err := os.ReadFile("../../scripts/install.sh")
	if err != nil {
		t.Fatal(err)
	}
	block := regexp.MustCompile(`(?m)^trusted_release_keys="([^"]*)"`).FindSubmatch(script)
	if block == nil {
		t.Fatal("install.sh does not define trusted_release_keys")
	}
	got := strings.Fields(string(block[1]))
	var want []string
	for _, encoded := range trustedReleaseKeys {
		pub, err := releasesig.ParsePublicKey(encoded)
		if err != nil {
			t.Fatal(err)
		}
		want = append(want, releasesig.KeyID(pub)+":"+releasesig.SPKIBase64(pub))
	}
	if strings.Join(got, " ") != strings.Join(want, " ") {
		t.Fatalf("install.sh trusted_release_keys = %q, want %q", got, want)
	}

	ps, err := os.ReadFile("../../scripts/install.ps1")
	if err != nil {
		t.Fatal(err)
	}
	psBlock := regexp.MustCompile(`(?ms)^\$trustedReleaseKeys = @\((.*?)^\)`).FindSubmatch(ps)
	if psBlock == nil {
		t.Fatal("install.ps1 does not define $trustedReleaseKeys")
	}
	var psKeys []string
	for _, line := range strings.Split(string(psBlock[1]), "\n") {
		// Drop comments so a commented-out key does not count as trusted.
		if i := strings.Index(line, "#"); i >= 0 {
			line = line[:i]
		}
		for _, m := range regexp.MustCompile(`'([^']*)'`).FindAllStringSubmatch(line, -1) {
			psKeys = append(psKeys, m[1])
		}
	}
	if strings.Join(psKeys, " ") != strings.Join(trustedReleaseKeys, " ") {
		t.Fatalf("install.ps1 $trustedReleaseKeys = %q, want %q", psKeys, trustedReleaseKeys)
	}
}
