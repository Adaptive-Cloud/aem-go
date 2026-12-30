package selfupdate

// trustedReleaseKeys are the standard base64 Ed25519 public keys whose
// signature on a release's checksums.txt (the checksums.txt.sig asset) `aem
// update` accepts. They are created with internal/tools/releasesign generate;
// the private half lives only in the AEM_RELEASE_SIGNING_KEY repository
// secret that the release workflow passes to GoReleaser.
//
// Key rotation, without breaking updates from any installed build:
//  1. Generate a new key and append its public key here (keep the old one).
//  2. Ship a release that is still signed with the OLD key, so every installed
//     aem accepts it and picks up the new trusted list.
//  3. Replace the AEM_RELEASE_SIGNING_KEY secret with the new private key;
//     later releases are signed with the new key.
//  4. Once old builds have had time to update, remove the old key here.
//
// If the old key is compromised, remove it immediately instead and publish a
// release signed with the new key; builds that only trust the old key must
// then be reinstalled with scripts/install.sh or scripts/install.ps1 fetched
// from the repository (not from a release), which verify checksums.txt.sig
// with the keys listed in the scripts themselves.
//
// The release workflow and GoReleaser's signs step read this list through
// TrustedReleaseKeys (via internal/tools/releasesign), so a key that is only
// mentioned in a comment here is not trusted anywhere.
//
// Keep the keys in scripts/install.sh (trusted_release_keys) and
// scripts/install.ps1 ($trustedReleaseKeys) in sync;
// TestInstallScriptsTrustTheSameKeys checks that.
var trustedReleaseKeys = []string{
	// key id 7d0d1cc48ace7506, created 2026-12-28
	"CotjYqFO424A4JWN9Y4wuitSkQXJYhEn14cXnuDAIEk=",
}

// TrustedReleaseKeys returns a copy of the base64 Ed25519 public keys whose
// checksums.txt.sig `aem update` accepts.
func TrustedReleaseKeys() []string {
	return append([]string(nil), trustedReleaseKeys...)
}
