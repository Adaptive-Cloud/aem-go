// Command releasesign creates the Ed25519 key that signs aem releases, signs
// release checksum files, and verifies the signatures.
//
//	go run ./internal/tools/releasesign generate --private-out FILE --public-out FILE
//	AEM_RELEASE_SIGNING_KEY=... go run ./internal/tools/releasesign sign --in checksums.txt --out checksums.txt.sig
//	go run ./internal/tools/releasesign verify --in checksums.txt --sig checksums.txt.sig --aem-keys
//	go run ./internal/tools/releasesign verify --in checksums.txt --sig checksums.txt.sig --public-key BASE64
//	AEM_RELEASE_SIGNING_KEY=... go run ./internal/tools/releasesign public-key
//	AEM_RELEASE_SIGNING_KEY=... go run ./internal/tools/releasesign check-key
//
// GoReleaser runs the sign subcommand for checksums.txt (see .goreleaser.yaml)
// before it publishes anything. sign refuses a key that aem does not trust
// and checks the new signature with releasesig.Verify and the trusted keys of
// internal/selfupdate, exactly as `aem update` does, so a release signed by
// an untrusted key fails before it is published. The trusted keys come from
// selfupdate.TrustedReleaseKeys, never from grepping the source file.
//
// The private key is only ever read from the environment so it never appears
// in a command line or in the build log.
package main

import (
	"crypto/ed25519"
	"crypto/rand"
	"encoding/base64"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"strings"

	"aem/internal/selfupdate"
	"aem/internal/selfupdate/releasesig"
)

// signingKeyEnv names the environment variable holding the base64 private key.
const signingKeyEnv = "AEM_RELEASE_SIGNING_KEY"

// maxInputBytes caps the file to sign or verify; checksums.txt is tiny.
const maxInputBytes = 16 << 20

func main() {
	os.Exit(run(os.Args[1:], os.Stdout, os.Stderr, os.Getenv, selfupdate.TrustedReleaseKeys()))
}

// run executes one subcommand. trusted holds the public keys aem update
// accepts (selfupdate.TrustedReleaseKeys outside tests).
func run(args []string, stdout, stderr io.Writer, getenv func(string) string, trusted []string) int {
	if len(args) == 0 {
		usage(stderr)
		return 2
	}
	var err error
	switch args[0] {
	case "generate":
		err = runGenerate(args[1:], stdout, stderr)
	case "sign":
		err = runSign(args[1:], stderr, getenv, trusted)
	case "verify":
		err = runVerify(args[1:], stdout, stderr, trusted)
	case "public-key":
		err = runPublicKey(args[1:], stdout, stderr, getenv)
	case "check-key":
		err = runCheckKey(args[1:], stdout, stderr, getenv, trusted)
	case "-h", "-help", "--help", "help":
		usage(stdout)
		return 0
	default:
		fmt.Fprintf(stderr, "releasesign: unknown command %q\n", args[0])
		usage(stderr)
		return 2
	}
	if err == nil {
		return 0
	}
	if errors.Is(err, flag.ErrHelp) {
		return 0
	}
	var usageErr usageError
	if errors.As(err, &usageErr) {
		fmt.Fprintf(stderr, "releasesign: %v\n", err)
		return 2
	}
	fmt.Fprintf(stderr, "releasesign: %v\n", err)
	return 1
}

type usageError struct{ msg string }

func (e usageError) Error() string { return e.msg }

func usage(w io.Writer) {
	fmt.Fprint(w, `Usage:
  releasesign generate --private-out FILE --public-out FILE
  releasesign sign --in FILE --out FILE [--allow-untrusted-key]   (key from $`+signingKeyEnv+`)
  releasesign verify --in FILE --sig FILE (--aem-keys | --public-key BASE64 [--public-key BASE64...])
  releasesign public-key                                           (key from $`+signingKeyEnv+`)
  releasesign check-key                                            (key from $`+signingKeyEnv+`)

sign refuses a key that aem update does not trust unless --allow-untrusted-key
is given. --aem-keys verifies with the keys aem update trusts. check-key exits
non-zero unless the key is one of them.
`)
}

func newFlagSet(name string, stderr io.Writer) *flag.FlagSet {
	fs := flag.NewFlagSet(name, flag.ContinueOnError)
	fs.SetOutput(stderr)
	return fs
}

func parseFlags(fs *flag.FlagSet, args []string) error {
	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return err
		}
		return usageError{err.Error()}
	}
	if fs.NArg() != 0 {
		return usageError{fmt.Sprintf("%s: unexpected arguments %q", fs.Name(), fs.Args())}
	}
	return nil
}

// requireFlags takes name, value pairs and reports the first empty value.
func requireFlags(fs *flag.FlagSet, pairs ...string) error {
	for i := 0; i+1 < len(pairs); i += 2 {
		if pairs[i+1] == "" {
			return usageError{fmt.Sprintf("%s: --%s is required", fs.Name(), pairs[i])}
		}
	}
	return nil
}

func runGenerate(args []string, stdout, stderr io.Writer) error {
	fs := newFlagSet("generate", stderr)
	privateOut := fs.String("private-out", "", "file to write the base64 private key seed to (created with mode 0600)")
	publicOut := fs.String("public-out", "", "file to write the base64 public key to")
	if err := parseFlags(fs, args); err != nil {
		return err
	}
	if err := requireFlags(fs, "private-out", *privateOut, "public-out", *publicOut); err != nil {
		return err
	}
	for _, path := range []string{*privateOut, *publicOut} {
		if _, err := os.Lstat(path); err == nil {
			return fmt.Errorf("%s already exists; refusing to overwrite it", path)
		} else if !errors.Is(err, os.ErrNotExist) {
			return fmt.Errorf("failed to inspect %s: %w", path, err)
		}
	}

	pub, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		return fmt.Errorf("failed to generate a key: %w", err)
	}
	if err := writeNewFile(*privateOut, base64.StdEncoding.EncodeToString(priv.Seed())+"\n", 0600); err != nil {
		return err
	}
	encodedPub := releasesig.EncodePublicKey(pub)
	if err := writeNewFile(*publicOut, encodedPub+"\n", 0644); err != nil {
		return err
	}
	fmt.Fprintf(stdout, "public key: %s\nkey id: %s\n", encodedPub, releasesig.KeyID(pub))
	return nil
}

// writeNewFile creates path exclusively, so an existing key is never replaced.
func writeNewFile(path, content string, mode os.FileMode) error {
	file, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, mode)
	if err != nil {
		return fmt.Errorf("failed to create %s: %w", path, err)
	}
	// The umask can only clear bits, but make the mode explicit anyway.
	if err := file.Chmod(mode); err != nil && !errors.Is(err, errors.ErrUnsupported) {
		file.Close()
		return fmt.Errorf("failed to set the mode of %s: %w", path, err)
	}
	if _, err := io.WriteString(file, content); err != nil {
		file.Close()
		return fmt.Errorf("failed to write %s: %w", path, err)
	}
	if err := file.Close(); err != nil {
		return fmt.Errorf("failed to write %s: %w", path, err)
	}
	return nil
}

func signingKey(getenv func(string) string) (ed25519.PrivateKey, error) {
	encoded := strings.TrimSpace(getenv(signingKeyEnv))
	if encoded == "" {
		return nil, fmt.Errorf("%s is not set; export the base64 release signing key to sign", signingKeyEnv)
	}
	key, err := releasesig.ParsePrivateKey(encoded)
	if err != nil {
		return nil, fmt.Errorf("%s is invalid: %w", signingKeyEnv, err)
	}
	return key, nil
}

// trustedKeyError reports that pub is not among the keys aem update trusts.
func trustedKeyError(pub ed25519.PublicKey, trusted []string) error {
	for _, encoded := range trusted {
		key, err := releasesig.ParsePublicKey(encoded)
		if err != nil {
			return fmt.Errorf("aem trusted key %q is invalid: %w", encoded, err)
		}
		if key.Equal(pub) {
			return nil
		}
	}
	return fmt.Errorf("the public key of %s (key id %s, %s) is not trusted by aem update; add it to trustedReleaseKeys in internal/selfupdate/trusted_keys.go",
		signingKeyEnv, releasesig.KeyID(pub), releasesig.EncodePublicKey(pub))
}

func runSign(args []string, stderr io.Writer, getenv func(string) string, trusted []string) error {
	fs := newFlagSet("sign", stderr)
	in := fs.String("in", "", "file to sign")
	out := fs.String("out", "", "signature file to write")
	allowUntrusted := fs.Bool("allow-untrusted-key", false, "sign with a key that aem update does not trust (for local experiments only)")
	if err := parseFlags(fs, args); err != nil {
		return err
	}
	if err := requireFlags(fs, "in", *in, "out", *out); err != nil {
		return err
	}
	key, err := signingKey(getenv)
	if err != nil {
		return err
	}
	pub := key.Public().(ed25519.PublicKey)
	verifyWith := trusted
	if *allowUntrusted {
		verifyWith = []string{releasesig.EncodePublicKey(pub)}
	} else if err := trustedKeyError(pub, trusted); err != nil {
		return err
	}
	message, err := readLimited(*in, maxInputBytes)
	if err != nil {
		return err
	}
	line := releasesig.Sign(key, message)
	// Check the signature before publishing it, with the same code and keys
	// as aem update, so a broken or untrusted key fails the release here.
	if _, err := releasesig.Verify(message, []byte(line), verifyWith); err != nil {
		return fmt.Errorf("the new signature does not verify: %w", err)
	}
	if err := os.WriteFile(*out, []byte(line), 0644); err != nil {
		return fmt.Errorf("failed to write %s: %w", *out, err)
	}
	fmt.Fprintf(stderr, "signed %s with key %s -> %s\n", *in, releasesig.KeyID(pub), *out)
	return nil
}

type stringList []string

func (l *stringList) String() string     { return strings.Join(*l, ",") }
func (l *stringList) Set(v string) error { *l = append(*l, v); return nil }

func runVerify(args []string, stdout, stderr io.Writer, trusted []string) error {
	fs := newFlagSet("verify", stderr)
	in := fs.String("in", "", "signed file")
	sigPath := fs.String("sig", "", "signature file")
	var keys stringList
	fs.Var(&keys, "public-key", "trusted base64 public key (repeat for several keys)")
	aemKeys := fs.Bool("aem-keys", false, "also trust the keys aem update trusts")
	if err := parseFlags(fs, args); err != nil {
		return err
	}
	if err := requireFlags(fs, "in", *in, "sig", *sigPath); err != nil {
		return err
	}
	if *aemKeys {
		if len(trusted) == 0 {
			return errors.New("verify: aem update trusts no release signing keys")
		}
		keys = append(keys, trusted...)
	}
	if len(keys) == 0 {
		return usageError{"verify: --aem-keys or --public-key is required"}
	}
	message, err := readLimited(*in, maxInputBytes)
	if err != nil {
		return err
	}
	sig, err := readLimited(*sigPath, releasesig.MaxSignatureFileBytes)
	if err != nil {
		return err
	}
	keyID, err := releasesig.Verify(message, sig, keys)
	if err != nil {
		return fmt.Errorf("%s: %w", *sigPath, err)
	}
	fmt.Fprintf(stdout, "OK: %s is signed by key %s\n", *in, keyID)
	return nil
}

func runPublicKey(args []string, stdout, stderr io.Writer, getenv func(string) string) error {
	fs := newFlagSet("public-key", stderr)
	if err := parseFlags(fs, args); err != nil {
		return err
	}
	key, err := signingKey(getenv)
	if err != nil {
		return err
	}
	pub := key.Public().(ed25519.PublicKey)
	fmt.Fprintf(stdout, "%s %s\n", releasesig.EncodePublicKey(pub), releasesig.KeyID(pub))
	return nil
}

func runCheckKey(args []string, stdout, stderr io.Writer, getenv func(string) string, trusted []string) error {
	fs := newFlagSet("check-key", stderr)
	if err := parseFlags(fs, args); err != nil {
		return err
	}
	key, err := signingKey(getenv)
	if err != nil {
		return err
	}
	pub := key.Public().(ed25519.PublicKey)
	if err := trustedKeyError(pub, trusted); err != nil {
		return err
	}
	fmt.Fprintf(stdout, "OK: release signing key %s is trusted by aem update\n", releasesig.KeyID(pub))
	return nil
}

func readLimited(path string, limit int64) ([]byte, error) {
	file, err := os.Open(path)
	if err != nil {
		return nil, fmt.Errorf("failed to open %s: %w", path, err)
	}
	defer file.Close()
	data, err := io.ReadAll(io.LimitReader(file, limit+1))
	if err != nil {
		return nil, fmt.Errorf("failed to read %s: %w", path, err)
	}
	if int64(len(data)) > limit {
		return nil, fmt.Errorf("%s is larger than %d bytes", path, limit)
	}
	return data, nil
}
