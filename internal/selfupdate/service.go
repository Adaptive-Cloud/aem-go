// Package selfupdate finds release binaries on source control and replaces the
// running aem executable with a verified release archive.
package selfupdate

import (
	"aem/internal/selfupdate/releasesig"
	"aem/pkg/archiver"
	"aem/pkg/checksum"
	"aem/pkg/downloader"
	"aem/pkg/errors"
	"aem/pkg/lock"
	"aem/pkg/logger"
	"aem/pkg/process"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"time"

	"golang.org/x/mod/semver"
)

// DefaultRepository is the source-control project whose tagged releases
// provide the aem binaries that `aem update` installs.
const DefaultRepository = "Adaptive-Cloud/aem-go"

const defaultAPIBaseURL = "https://api.github.com"

const (
	// apiTimeout bounds the small release-metadata request.
	apiTimeout = 60 * time.Second
	// maxReleaseJSONBytes caps the release metadata response.
	maxReleaseJSONBytes = 10 << 20
	// maxChecksumsBytes caps checksums.txt, which lists a few dozen lines.
	maxChecksumsBytes = 1 << 20
)

const (
	// checksumsAssetName is the release asset listing the archive hashes.
	checksumsAssetName = "checksums.txt"
	// signatureAssetName is the detached Ed25519 signature of checksums.txt,
	// produced by internal/tools/releasesign during the release.
	signatureAssetName = checksumsAssetName + ".sig"
	// AllowUnsignedEnv, when set to 1, lets `aem update` install a release
	// that has no checksums.txt.sig asset (releases published before release
	// signing). It never accepts a signature that is present but invalid.
	AllowUnsignedEnv = "AEM_ALLOW_UNSIGNED_UPDATE"
)

// releaseTagPattern accepts plain semver tags such as v1.2.3 or
// v1.2.3-rc.1. Anything else (path segments, build metadata, shorthand
// versions) is rejected before the version is used in file paths.
var releaseTagPattern = regexp.MustCompile(`^v?[0-9]+\.[0-9]+\.[0-9]+(-[0-9A-Za-z][0-9A-Za-z.-]*)?$`)

// trustedAssetHosts are the hosts GitHub serves release downloads from.
var trustedAssetHosts = map[string]bool{
	"github.com":                    true,
	"objects.githubusercontent.com": true,
}

// Release describes one tagged release and its downloadable assets.
type Release struct {
	Tag     string            // e.g. v1.2.3
	Version string            // Tag without the leading v, e.g. 1.2.3
	Assets  map[string]string // asset name to its download URL
}

// CheckResult reports how the current build compares to a resolved release.
type CheckResult struct {
	Release         *Release
	Current         string
	Target          string
	UpdateAvailable bool
	UpToDate        bool
	Downgrade       bool
	CurrentIsDev    bool
}

// UpdateResult describes the outcome of self-updating the executable.
type UpdateResult struct {
	From             string
	To               string
	Path             string
	AlreadyInstalled bool
}

// Service resolves releases, verifies their checksums, and swaps the running
// executable. The API base URL and repository can be overridden so tests can
// work against local servers instead of the real source-control host.
type Service struct {
	logger     *logger.Logger
	downloader *downloader.Downloader
	apiBaseURL string
	repository string
	tempDir    string
	client     *http.Client
	// trustedKeys are the base64 public keys accepted for checksums.txt.sig.
	// Tests replace them with their own keys.
	trustedKeys []string
}

type Option func(*Service)

// WithAPIBaseURL overrides the release API endpoint (used by tests).
func WithAPIBaseURL(url string) Option {
	return func(s *Service) {
		s.apiBaseURL = strings.TrimSuffix(url, "/")
	}
}

// WithRepository overrides the "owner/name" repository releases are read from.
func WithRepository(repository string) Option {
	return func(s *Service) {
		s.repository = repository
	}
}

// NewService creates a self-update service that stages downloads in tempDir.
func NewService(log *logger.Logger, tempDir string, opts ...Option) *Service {
	service := &Service{
		logger:      log,
		downloader:  downloader.New(log),
		apiBaseURL:  defaultAPIBaseURL,
		repository:  DefaultRepository,
		tempDir:     tempDir,
		client:      &http.Client{Timeout: apiTimeout},
		trustedKeys: trustedReleaseKeys,
	}
	for _, opt := range opts {
		opt(service)
	}
	return service
}

// IsReleaseVersion reports whether a bundled version string describes a real
// tagged release rather than a development build such as "dev".
func IsReleaseVersion(version string) bool {
	return semver.IsValid(normalizeVersion(version))
}

// Check compares the installed version with the latest release, or with a
// pinned version when targetVersion is not empty.
func (s *Service) Check(current, targetVersion string) (*CheckResult, error) {
	release, err := s.fetchRelease(targetVersion)
	if err != nil {
		return nil, err
	}

	result := &CheckResult{
		Release: release,
		Current: current,
		Target:  release.Tag,
	}

	if !IsReleaseVersion(current) {
		result.CurrentIsDev = true
		result.UpdateAvailable = true
		return result, nil
	}

	switch semver.Compare(normalizeVersion(current), normalizeTag(release.Tag)) {
	case -1:
		result.UpdateAvailable = true
	case 0:
		result.UpToDate = true
	case 1:
		result.Downgrade = true
	}
	return result, nil
}

// Update downloads the resolved release, verifies and extracts it, and swaps
// the executable at exePath. The calling command supplies the executable path
// so tests can update a stand-in binary in a temporary directory.
func (s *Service) Update(current, targetVersion, exePath string, force bool) (*UpdateResult, error) {
	check, err := s.Check(current, targetVersion)
	if err != nil {
		return nil, err
	}

	switch {
	case check.CurrentIsDev && !force:
		return nil, errors.NewValidationError(
			"this aem build has no release version bundled (dev build); rerun with --force (and optionally --version X.Y.Z) to replace it with a release binary")
	case check.Downgrade && !force:
		return nil, errors.NewValidationError(
			fmt.Sprintf("release %s is not newer than the installed version %s; rerun with --force to downgrade", check.Target, check.Current))
	case check.UpToDate && !force:
		return &UpdateResult{From: current, To: check.Target, Path: exePath, AlreadyInstalled: true}, nil
	}

	if err := s.Apply(check.Release, exePath); err != nil {
		return nil, err
	}
	return &UpdateResult{From: current, To: check.Target, Path: exePath}, nil
}

// Apply downloads, verifies, and installs the given release over exePath.
func (s *Service) Apply(release *Release, exePath string) error {
	if err := validateReleaseTag(release.Tag); err != nil {
		return err
	}
	if release.Version != strings.TrimPrefix(release.Tag, "v") {
		return errors.NewValidationError(
			fmt.Sprintf("release version %q does not match its tag %q", release.Version, release.Tag))
	}

	assetName := archiveAssetName(release.Version)
	if err := validateAssetName(assetName); err != nil {
		return err
	}
	archiveURL, ok := release.Assets[assetName]
	if !ok {
		return errors.NewDownloadError(
			fmt.Sprintf("release %s does not contain the required archive %s", release.Tag, assetName), nil)
	}
	checksumsURL, ok := release.Assets[checksumsAssetName]
	if !ok {
		return errors.NewDownloadError(
			fmt.Sprintf("release %s does not contain %s", release.Tag, checksumsAssetName), nil)
	}
	if err := s.validateAssetURL(archiveURL); err != nil {
		return err
	}
	if err := s.validateAssetURL(checksumsURL); err != nil {
		return err
	}
	signatureURL, signed := release.Assets[signatureAssetName]
	if signed {
		if err := s.validateAssetURL(signatureURL); err != nil {
			return err
		}
	} else {
		if !allowUnsigned() {
			return errors.NewValidationError(fmt.Sprintf(
				"release %s has no %s, so its checksums cannot be verified against the trusted aem release key; "+
					"refusing to update. Releases published before release signing are unsigned: to install one "+
					"anyway, rerun with %s=1 (only if you trust that release)",
				release.Tag, signatureAssetName, AllowUnsignedEnv))
		}
		s.logger.Info("WARNING: release %s has no %s; %s=1 is set, so its checksums are NOT verified "+
			"against the aem release signing key. Only continue if you trust this release.",
			release.Tag, signatureAssetName, AllowUnsignedEnv)
	}

	// Serialise concurrent `aem update` runs: without the lock two processes
	// could clear each other's staging directory and interleave the
	// rename-based executable swap. Taken after the cheap validation above so
	// a release that is refused anyway never waits.
	held, err := s.lockUpdate()
	if err != nil {
		return err
	}
	defer held.Release()

	staging := filepath.Join(s.tempDir, "selfupdate", release.Version)
	if err := os.RemoveAll(staging); err != nil {
		return errors.NewFileSystemError("failed to clear the update staging directory", err)
	}
	if err := os.MkdirAll(staging, 0755); err != nil {
		return errors.NewFileSystemError("failed to create the update staging directory", err)
	}
	defer os.RemoveAll(staging)

	// Verify the signature of checksums.txt before trusting (or even
	// parsing) any checksum in it, and before downloading the archive.
	checksums, err := s.downloader.GetBytes(checksumsURL, maxChecksumsBytes)
	if err != nil {
		return err
	}
	if signed {
		signature, err := s.downloader.GetBytes(signatureURL, releasesig.MaxSignatureFileBytes)
		if err != nil {
			return err
		}
		if err := s.verifySignature(release.Tag, checksums, signature); err != nil {
			return err
		}
	}

	archivePath := filepath.Join(staging, assetName)

	s.logger.Info("Downloading aem %s for %s/%s...", release.Tag, runtime.GOOS, runtime.GOARCH)
	if err := s.downloader.Download(archiveURL, archivePath); err != nil {
		return err
	}
	if err := verifyChecksum(archivePath, checksums, assetName); err != nil {
		return err
	}

	unpacked := filepath.Join(staging, "unpacked")
	var extractorErr error
	if runtime.GOOS == "windows" {
		extractorErr = archiver.NewZipExtractor(s.logger).Extract(archivePath, unpacked)
	} else {
		extractorErr = archiver.NewTarGzExtractor(s.logger).Extract(archivePath, unpacked)
	}
	if extractorErr != nil {
		return extractorErr
	}

	newBinary, err := findBinary(unpacked)
	if err != nil {
		return err
	}

	if err := s.replaceExecutable(exePath, newBinary); err != nil {
		return err
	}

	s.logger.Info("Installed aem %s to %s", release.Tag, exePath)
	return nil
}

// lockPath returns $AEM_HOME/locks/selfupdate.lock. tempDir is $AEM_HOME/tmp
// (filesystem.GetTempDir), so AEM_HOME is its parent, which keeps the lock
// next to the node and java locks.
func (s *Service) lockPath() string {
	return filepath.Join(filepath.Dir(filepath.Clean(s.tempDir)), "locks", "selfupdate.lock")
}

// lockUpdate takes the cross-process self-update lock. It is taken only by
// Apply; nothing that holds it calls Apply again (the lock is not re-entrant).
func (s *Service) lockUpdate() (*lock.Lock, error) {
	path := s.lockPath()
	return lock.Acquire(path, func() {
		s.logger.Info("Waiting for another aem process to finish updating aem (lock: %s)", path)
	})
}

func (s *Service) fetchRelease(targetVersion string) (*Release, error) {
	endpoint := s.apiBaseURL + "/repos/" + s.repository + "/releases/latest"
	description := "latest"
	if targetVersion != "" {
		endpoint = s.apiBaseURL + "/repos/" + s.repository + "/releases/tags/" + normalizeTag(targetVersion)
		description = targetVersion
	}

	s.logger.Debug("Fetching release information from: %s", endpoint)

	req, err := http.NewRequestWithContext(process.Context(), http.MethodGet, endpoint, nil)
	if err != nil {
		return nil, errors.NewAPIError("failed to create the release request", err)
	}
	req.Header.Set("Accept", "application/vnd.github+json")
	req.Header.Set("User-Agent", "aem")

	resp, err := s.client.Do(req)
	if err != nil {
		return nil, errors.NewAPIError("failed to fetch release information", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		return nil, errors.NewAPIError(
			fmt.Sprintf("release request for %s failed with status: %s", description, resp.Status), nil)
	}

	var payload struct {
		TagName string `json:"tag_name"`
		Assets  []struct {
			Name               string `json:"name"`
			BrowserDownloadURL string `json:"browser_download_url"`
		} `json:"assets"`
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, maxReleaseJSONBytes)).Decode(&payload); err != nil {
		return nil, errors.NewAPIError("failed to parse the release response", err)
	}
	if payload.TagName == "" {
		return nil, errors.NewAPIError("the release response did not include a tag name", nil)
	}
	if err := validateReleaseTag(payload.TagName); err != nil {
		return nil, err
	}

	release := &Release{
		Tag:     payload.TagName,
		Version: strings.TrimPrefix(payload.TagName, "v"),
		Assets:  make(map[string]string, len(payload.Assets)),
	}
	for _, asset := range payload.Assets {
		if validateAssetName(asset.Name) != nil {
			s.logger.Debug("Ignoring release asset with an invalid name: %q", asset.Name)
			continue
		}
		release.Assets[asset.Name] = asset.BrowserDownloadURL
	}
	return release, nil
}

// allowUnsigned reports whether AEM_ALLOW_UNSIGNED_UPDATE=1 permits a release
// without a checksums.txt.sig asset.
func allowUnsigned() bool {
	return strings.TrimSpace(os.Getenv(AllowUnsignedEnv)) == "1"
}

// verifySignature checks that signature is a valid checksums.txt.sig for
// checksums made by one of the trusted release keys. A present but invalid
// signature is always fatal, whatever AEM_ALLOW_UNSIGNED_UPDATE says.
func (s *Service) verifySignature(tag string, checksums, signature []byte) error {
	keyID, err := releasesig.Verify(checksums, signature, s.trustedKeys)
	if err != nil {
		return errors.NewValidationError(fmt.Sprintf(
			"release %s: %s is not a valid signature of %s by a trusted aem release key (%v); refusing to update. "+
				"The release may have been tampered with; %s does not override an invalid signature",
			tag, signatureAssetName, checksumsAssetName, err, AllowUnsignedEnv))
	}
	s.logger.Debug("Verified %s of release %s with key %s", signatureAssetName, tag, keyID)
	return nil
}

// verifyChecksum confirms the downloaded archive matches the sha256 published
// in the release's checksums.txt next to the archive file name. Apply only
// calls it after the signature of checksums.txt has been verified (or, with
// AEM_ALLOW_UNSIGNED_UPDATE=1, for a release that has no signature at all).
func verifyChecksum(archivePath string, checksums []byte, assetName string) error {
	expected, err := checksum.Parse(checksums, assetName)
	if err != nil {
		return errors.NewDownloadError("no checksum found for "+assetName, err)
	}
	if err := checksum.VerifyFile(archivePath, checksum.SHA256, expected); err != nil {
		return errors.NewDownloadError("checksum verification failed for "+assetName, err)
	}
	return nil
}

// validateReleaseTag rejects tags that are not plain semver versions, so a
// crafted tag_name can never inject path segments into the staging path.
func validateReleaseTag(tag string) error {
	if !releaseTagPattern.MatchString(tag) || !semver.IsValid(normalizeTag(tag)) {
		return errors.NewValidationError(fmt.Sprintf("release tag %q is not a plain semantic version", tag))
	}
	return nil
}

// validateAssetName rejects asset names that could escape the staging
// directory.
func validateAssetName(name string) error {
	if name == "" || name == "." || name == ".." || strings.ContainsAny(name, `/\:`) {
		return errors.NewValidationError(fmt.Sprintf("release asset name %q is not a plain file name", name))
	}
	return nil
}

// validateAssetURL requires release downloads to come over https from
// GitHub's release hosts. The scheme and host of the configured API base URL
// are also accepted so tests (and GitHub Enterprise style overrides) can serve
// assets from the same origin as the release metadata.
func (s *Service) validateAssetURL(raw string) error {
	parsed, err := url.Parse(raw)
	if err != nil || parsed.Host == "" {
		return errors.NewValidationError(fmt.Sprintf("release asset URL %q is not a valid absolute URL", raw))
	}
	if parsed.User != nil {
		return errors.NewValidationError(fmt.Sprintf("release asset URL %q must not contain credentials", raw))
	}
	if base, err := url.Parse(s.apiBaseURL); err == nil && base.Host != "" &&
		strings.EqualFold(parsed.Scheme, base.Scheme) && strings.EqualFold(parsed.Host, base.Host) {
		return nil
	}
	if strings.EqualFold(parsed.Scheme, "https") && trustedAssetHosts[strings.ToLower(parsed.Host)] {
		return nil
	}
	return errors.NewValidationError(fmt.Sprintf(
		"release asset URL %q is not an https download from github.com or objects.githubusercontent.com", raw))
}

// findBinary locates the aem executable inside an extracted release archive.
func findBinary(root string) (string, error) {
	name := binaryName()
	candidate := filepath.Join(root, name)
	if info, err := os.Stat(candidate); err == nil && !info.IsDir() {
		return candidate, nil
	}

	found := ""
	walkErr := filepath.WalkDir(root, func(path string, entry os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if !entry.IsDir() && entry.Name() == name {
			found = path
			return filepath.SkipAll
		}
		return nil
	})
	if walkErr != nil {
		return "", errors.NewExtractionError("failed to search the release archive for the aem executable", walkErr)
	}
	if found == "" {
		return "", errors.NewExtractionError("the release archive did not contain "+name, nil)
	}
	return found, nil
}

// replaceExecutable atomically (as far as the platform allows) swaps the
// executable at targetPath for newBinaryPath. The current binary is first
// moved aside because Windows will not overwrite a running executable, and it
// is restored if installing the new binary fails.
//
// The swap runs under the executable lock (see executableLockPath), taken
// inside the AEM_HOME self-update lock that Apply holds; nothing takes them
// in the other order. That lock, not the AEM_HOME one, is what keeps two
// updates of one binary from different AEM_HOMEs from interleaving on the
// fixed .update-new / .update-old names below.
func (s *Service) replaceExecutable(targetPath, newBinaryPath string) error {
	resolved, exeLock, err := s.lockExecutable(targetPath)
	if err != nil {
		return err
	}
	defer exeLock.Release()

	info, err := os.Stat(newBinaryPath)
	if err != nil {
		return errors.NewFileSystemError("failed to inspect the updated executable", err)
	}

	staged := resolved + ".update-new"
	backup := resolved + ".update-old"

	if err := copyFile(newBinaryPath, staged, info.Mode()); err != nil {
		return err
	}
	defer os.Remove(staged)

	_ = os.Remove(backup) // clear any leftover from a previous update

	if err := os.Rename(resolved, backup); err != nil {
		return errors.NewFileSystemError(
			"failed to move the current executable aside (check write permissions on its directory)", err)
	}
	if err := os.Rename(staged, resolved); err != nil {
		if rollbackErr := os.Rename(backup, resolved); rollbackErr != nil {
			return errors.NewFileSystemError(
				"failed to install the updated executable and failed to restore the previous one", rollbackErr)
		}
		return errors.NewFileSystemError(
			"failed to install the updated executable; the previous version was restored", err)
	}

	_ = os.Remove(backup) // best effort; Windows may keep it until the process exits
	return nil
}

// maxExecutableLockAttempts bounds how often lockExecutable retakes the lock
// when the executable resolves differently once the lock is held.
const maxExecutableLockAttempts = 3

// lockExecutable resolves targetPath and takes the executable lock for it,
// returning the path to swap. The path is resolved before the lock (the lock
// is named after it) while another updater, from a different AEM_HOME, may be
// between moving the old binary aside and renaming the new one into place, so
// that resolution tolerates a missing final file (resolveSwapTarget). Under
// the lock the path is resolved again, strictly; if it differs from the one
// the lock was named after, the lock is retaken for the new path.
func (s *Service) lockExecutable(targetPath string) (string, *lock.Lock, error) {
	for attempt := 0; attempt < maxExecutableLockAttempts; attempt++ {
		candidate, err := filepath.EvalSymlinks(targetPath)
		if os.IsNotExist(err) {
			candidate, err = resolveSwapTarget(targetPath)
		}
		if err != nil {
			return "", nil, errors.NewFileSystemError("failed to resolve the executable path", err)
		}

		lockPath := executableLockPath(candidate)
		exeLock, err := lock.Acquire(lockPath, func() {
			s.logger.Info("Waiting for another aem process to finish replacing %s (lock: %s)", candidate, lockPath)
		})
		if err != nil {
			if process.Context().Err() != nil {
				return "", nil, err // interrupted while waiting, not a permission problem
			}
			return "", nil, errors.NewFileSystemError(
				"failed to lock the executable for the update (check write permissions on its directory)", err)
		}

		resolved, err := filepath.EvalSymlinks(targetPath)
		if err != nil {
			exeLock.Release()
			return "", nil, errors.NewFileSystemError("failed to resolve the executable path", err)
		}
		if resolved == candidate {
			return resolved, exeLock, nil
		}
		exeLock.Release()
	}
	return "", nil, errors.NewFileSystemError(
		"failed to lock the executable for the update: its path kept changing while waiting for the lock", nil)
}

// resolveSwapTarget resolves path like filepath.EvalSymlinks but accepts a
// final file that does not exist, as happens for a moment while another
// updater swaps the executable. Directories are resolved strictly and
// symlinks at the end of the path are followed until one is missing or is not
// a link, so the result matches EvalSymlinks once the file is back.
func resolveSwapTarget(path string) (string, error) {
	const maxLinks = 255
	for links := 0; links <= maxLinks; links++ {
		dir, err := filepath.EvalSymlinks(filepath.Dir(path))
		if err != nil {
			return "", err
		}
		path = filepath.Join(dir, filepath.Base(path))

		info, err := os.Lstat(path)
		if os.IsNotExist(err) {
			return path, nil
		}
		if err != nil {
			return "", err
		}
		if info.Mode()&os.ModeSymlink == 0 {
			return path, nil
		}
		target, err := os.Readlink(path)
		if err != nil {
			return "", err
		}
		if !filepath.IsAbs(target) {
			target = filepath.Join(dir, target)
		}
		path = target
	}
	return "", fmt.Errorf("too many links resolving %s", path)
}

// executableLockPath returns the lock serialising swaps of the resolved
// executable: a hidden sibling, so every aem replacing this binary sees it
// whatever its AEM_HOME, and the update already needs write access to that
// directory. Like every pkg/lock file it is kept after release.
func executableLockPath(resolved string) string {
	return filepath.Join(filepath.Dir(resolved), "."+filepath.Base(resolved)+".update.lock")
}

func copyFile(src, dst string, mode os.FileMode) error {
	in, err := os.Open(src)
	if err != nil {
		return errors.NewFileSystemError("failed to open the updated executable", err)
	}
	defer in.Close()

	out, err := os.OpenFile(dst, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, mode|0755)
	if err != nil {
		return errors.NewFileSystemError("failed to stage the updated executable next to the current one", err)
	}

	if _, err := io.Copy(out, in); err != nil {
		out.Close()
		return errors.NewFileSystemError("failed to write the staged executable", err)
	}
	if err := out.Close(); err != nil {
		return errors.NewFileSystemError("failed to close the staged executable", err)
	}
	return nil
}

func archiveAssetName(version string) string {
	if runtime.GOOS == "windows" {
		return fmt.Sprintf("aem_%s_%s_%s.zip", version, runtime.GOOS, runtime.GOARCH)
	}
	return fmt.Sprintf("aem_%s_%s_%s.tar.gz", version, runtime.GOOS, runtime.GOARCH)
}

func binaryName() string {
	if runtime.GOOS == "windows" {
		return "aem.exe"
	}
	return "aem"
}

func normalizeVersion(version string) string {
	version = strings.TrimSpace(version)
	if !strings.HasPrefix(version, "v") {
		version = "v" + version
	}
	return version
}

func normalizeTag(tag string) string {
	return normalizeVersion(tag)
}
