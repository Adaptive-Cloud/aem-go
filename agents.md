# AEM contributor guide and roadmap

## Project purpose

Adaptive Environment Manager (AEM) is a Go CLI for installing and switching
project-specific development dependencies. Its initial focus is Node.js, Java
JDKs, and Android SDK components, while remaining framework-agnostic. Project
requirements belong in `aem.json`; AEM should install only what that file
declares and make repeated setup runs safe.

## Repository map

- `main.go` starts the CLI.
- `cmd/` defines Cobra commands and CLI output.
- `internal/setup/` orchestrates project setup.
- `internal/node/`, `internal/java/`, and `internal/android/` implement
  runtime/provider behavior.
- `internal/config/` finds and reads `aem.json`.
- `internal/selfupdate/` implements `aem update`; `releasesig/` holds the
  release-signature format, and `internal/tools/releasesign` is the
  maintainer tool that generates keys and signs `checksums.txt`.
- `extensions/` provides remote-version discovery.
- `pkg/` contains shared filesystem, download, archive, process, state, log,
  error, lock, and progress helpers.
- `assets/` contains CLI presentation assets.

## Development workflow

- Use Go and keep the module buildable with the Go version declared in
  `go.mod`.
- Format changed Go files with `gofmt -w <files>`.
- Verify changes with `go test ./...` and `go build ./...`.
- Do not make real installs against a developer's default AEM directory during
  automated checks. Set `AEM_HOME` and any `AEM_*_SYMLINK` overrides to a
  temporary test directory.
- Keep provider-specific download URLs, archive layouts, and host/architecture
  handling out of command handlers. Commands should delegate to services.
- Preserve cancellable work through `pkg/process` and return contextual errors
  instead of exiting from service code.
- Command handlers return errors; `cmd.Execute` prints each one once as
  `aem: <message>` on stderr and exits with 1 (other failure), 2 (invalid
  command line), 3 (`VALIDATION_ERROR`: invalid, unavailable, uninstalled or
  ambiguous version), 4 (`DOWNLOAD_ERROR` or `API_ERROR`) or 130
  (interrupted). Return the matching `pkg/errors` kind so scripts can tell a
  permanent failure from a retryable one. Keep data output on stdout and notes
  such as truncation hints on stderr.

## Configuration contract

`aem setup` searches upward from the working directory for the nearest
`aem.json`. This is the canonical project configuration shape:

```json
{
  "$schema": "https://raw.githubusercontent.com/Adaptive-Cloud/aem-go/main/aem.schema.json",
  "runtime": {
    "node": "20.19.4",
    "java": "17"
  },
  "android": {
    "platforms": ["35"],
    "buildTools": ["35.0.0"],
    "ndk": ["27.0.12077973"],
    "cmake": ["3.22.1"],
    "systemImages": [
      {
        "apiLevel": 35,
        "variant": "google_apis",
        "architecture": "arm64-v8a"
      }
    ]
  },
  "hooks": {
    "preSetup": [],
    "postSetup": []
  }
}
```

`$schema` enables editor validation. `runtime`, `android`, and `hooks` are
optional. Runtime versions belong in `runtime.node` and `runtime.java`;
Android package versions use the arrays in `android`; lifecycle hooks belong in
`hooks.preSetup` and `hooks.postSetup`. Keep the parser, setup implementation,
schema, tests, and README aligned whenever this contract changes.

The parser in `internal/config` rejects unknown keys at every level (matched
case-sensitively, like the schema) while still migrating the legacy fields.
`TestSchemaMatchesParser` compares `aem.schema.json` with the Go structs and
the parser's accepted keys, so a new field must be added to all three.
`postSetup` hooks run with the activated Node.js and JDK first on `PATH` and
`JAVA_HOME` (plus `ANDROID_HOME`/`ANDROID_SDK_ROOT` when Android is
configured) set; `preSetup` hooks inherit the caller's environment.

## Environment behavior

- `AEM_HOME` defaults to `~/.aem` and stores managed installs.
- Active Node.js and Java runtimes are exposed through stable links below
  `$AEM_HOME/current/`. Android packages use the SDK selected by
  `ANDROID_HOME`.
- `AEM_NODE_SYMLINK` and `AEM_JAVA_SYMLINK` override the corresponding
  active-link paths. Every command that reads or writes an active link
  (`use`, `current`, `doctor`, `setup`) must honor them.
- `AEM_LIBC=musl|gnu` overrides Linux libc detection. Official Node.js builds
  do not support musl, so Node installs fail with a clear error there; Java
  uses Zulu's musl builds.
- Downloaded archives are checksum-verified (`pkg/checksum`) before
  extraction. `aem update`, `scripts/install.sh` and `scripts/install.ps1`
  first verify the Ed25519 signature `checksums.txt.sig` against the trusted
  keys, before downloading the archive. A release without a signature is
  refused unless `AEM_ALLOW_UNSIGNED_UPDATE=1`; an invalid or untrusted
  signature is always refused. install.sh verifies with OpenSSL 3 or, failing
  that, a `bc` implementation, and fails closed when neither exists unless
  `AEM_ALLOW_UNVERIFIED_INSTALL=1`; install.ps1 has a pure PowerShell
  verifier. The verifier helpers sit between `aem release signature helpers`
  markers so `internal/selfupdate/install_scripts_test.go` can run them
  against Go-made signatures.
- Commands that change shared state are serialized across processes with
  `pkg/lock` (an advisory `flock`/`LockFileEx` file lock that the OS releases
  when the process exits, even if it is killed). Node.js and Java `Install`,
  `Use`, `InstallAndUse` (used by setup, so nothing can uninstall a version
  between installing and linking it), and `Uninstall` take
  `$AEM_HOME/locks/<node|java>.lock`; Android `Install`, `Uninstall`, and
  `Setup` take `<sdk>/.aem-sdk.lock` and then
  `<sdk>/cmdline-tools/.aem-install.lock`, but return early without locking
  when there is nothing to do, so a read-only preinstalled SDK keeps working;
  `aem update` takes `$AEM_HOME/locks/selfupdate.lock` and, for the swap,
  `.<exe name>.update.lock` next to the resolved executable. Lock files are
  created 0666 less the umask and fall back to a read-only handle when they
  cannot be opened read-write. Waiters log `Waiting for another aem process
  to finish with ...` once and honor Ctrl-C. Read-only operations take no
  lock.
- Locks are not re-entrant: take a lock once at the public entry point and
  call unexported, unlocked helpers inside it. Nested locks must always be
  acquired in the order above (SDK lock before the cmdline-tools lock,
  self-update lock before the executable lock). Re-check installed state
  after acquiring a lock.
- Keep setup idempotent: already valid installations should not be downloaded
  or reinstalled.

## Releases

- Releases are built by GoReleaser from `.goreleaser.yaml` in
  `.github/workflows/release.yml`. GoReleaser signs `checksums.txt` with
  `go run ./internal/tools/releasesign sign`, which reads the private key from
  the `AEM_RELEASE_SIGNING_KEY` repository secret, refuses a key that
  `selfupdate.TrustedReleaseKeys` does not list, and verifies the new
  signature with `releasesig.Verify` before GoReleaser publishes anything. The
  workflow derives trust from that Go code (`releasesign check-key`,
  `releasesign verify --aem-keys`), never by grepping source files, and
  attests build provenance
  (`gh attestation verify <file> --repo Adaptive-Cloud/aem-go`).
- Create a key with `go run ./internal/tools/releasesign generate
  --private-out FILE --public-out FILE`. Never commit a private key or print
  it in logs; tests use their own throwaway keys, never the real one.
- Trusted public keys live in `internal/selfupdate/trusted_keys.go`, as
  `keyid:SPKI-base64` in `trusted_release_keys` in `scripts/install.sh`, and
  in `$trustedReleaseKeys` in `scripts/install.ps1`;
  `TestInstallScriptsTrustTheSameKeys` keeps them in sync. Rotate by adding
  the new key, shipping one release signed with the old key, switching the
  secret, and removing the old key later (details in `trusted_keys.go` and the
  README's Releases section).

## Roadmap

Use this checklist as the project progress tracker. Mark an item complete only
when it is implemented, tested, and its user-facing documentation is accurate.

### Foundation

- [x] Build a Cobra-based Go CLI with shared filesystem, download, archive,
  logging, state, and process helpers.
- [x] Implement Node.js installation, activation, listing, current-state, and
  project setup support.
- [x] Implement Azul Zulu JDK installation, activation, listing, current-state,
  and project setup support.
- [x] Find the nearest `aem.json` and set up Node and Java concurrently.
- [x] Add `current`, `doctor`, `--debug`, and configurable active-link paths.
- [x] Add unit tests for configuration discovery/parsing, version resolution,
  filesystem state, and symlink behavior.
- [x] Add integration tests using temporary `AEM_HOME` directories and mocked
  remote downloads.

### Configuration and CLI parity

- [x] Implement `aem init` to generate and validate a project `aem.json`.
- [x] Implement `aem available <module>` as the documented remote-version
  command, or document `aem list` as its replacement.
- [x] Implement `aem uninstall <module> <version>` with safe checks that the
  selected runtime is not active.
- [x] Implement and validate the canonical nested `runtime` configuration,
  `$schema` reference, and `hooks.preSetup`/`hooks.postSetup` lifecycle fields.
- [x] Provide migration guidance from the legacy top-level `node`/`jdk` and
  Android `sdk`/`build-tool` fields.
- [x] Make command help, README examples, and supported command registration
  agree.

### Android support

- [x] Download Android command-line tools and install declared SDK, build-tool,
  and NDK packages during setup.
- [x] Accept SDK licenses and expose the managed SDK through the active Android
  link.
- [x] Add CMake, platform-tools, and system-image support.
- [x] Support the canonical `platforms`, `buildTools`, `cmake`, and
  `systemImages` Android configuration fields.
- [x] Add Android package resolution and setup tests without relying on a live
  Android repository.
- [x] Report installed Android components in `list`, `current`, and `doctor`.

### Cross-platform and release readiness

- [x] Make Node and Java remote metadata/download selection use the detected OS
  and architecture (the extension layer previously contained Windows/x64
  assumptions).
- [x] Verify archive extraction, executable permissions, symlinks/junctions,
  and environment activation on macOS, Linux, and Windows.
- [x] Document shell-specific `PATH`, `JAVA_HOME`, and `ANDROID_HOME`/SDK
  environment integration.
- [x] Add CI for formatting, tests, builds, and platform smoke tests.
- [x] Add versioning, release artifacts, checksums, and installation guidance.
- [x] Document supported providers, offline/cache behavior, upgrade policy, and
  troubleshooting.
- [x] Bundle the build tag in every executable and add `aem update` to
  self-upgrade from the newest verified release.
- [x] Sign release checksums with Ed25519 and verify the signature in
  `aem update` and `install.sh`; attest build provenance for release
  artifacts.
- [x] Serialize concurrent AEM processes per runtime, per Android SDK, and for
  `aem update` with cross-process file locks.

## Definition of done

For each roadmap item, include focused tests, run the validation commands above,
update user documentation and command help, and avoid regressions to existing
managed installations.
