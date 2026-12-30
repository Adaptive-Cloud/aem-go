package java

import (
	"aem/internal/platform"
	"aem/pkg/archiver"
	"aem/pkg/checksum"
	"aem/pkg/downloader"
	"aem/pkg/errors"
	"aem/pkg/filesystem"
	"aem/pkg/lock"
	"aem/pkg/logger"
	"aem/pkg/state"
	"encoding/json"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"
)

type Service struct {
	logger     *logger.Logger
	downloader *downloader.Downloader
	fs         *filesystem.FileSystem
	extractor  *archiver.ZipExtractor
	tarGz      *archiver.TarGzExtractor
	installDir string
	apiURL     string
	platform   platform.Info
}

type AzulPackage struct {
	DownloadURL string `json:"download_url"`
	JavaVersion []int  `json:"java_version"`
	Name        string `json:"name"`
	// SHA256Hash is only returned when requested through include_fields.
	SHA256Hash string `json:"sha256_hash"`
	// LibCType is "glibc" or "musl" on Linux packages (include_fields).
	LibCType string `json:"lib_c_type"`
	// CracSupported marks Zulu builds with CRaC (include_fields).
	CracSupported bool `json:"crac_supported"`
}

// maxMetadataBytes bounds the Azul metadata response read into memory.
const maxMetadataBytes = 16 << 20

func NewService(logger *logger.Logger, installDir string) *Service {
	return newService(logger, installDir, "https://api.azul.com/metadata/v1/zulu/packages/", platform.GetInfo())
}

// newService permits package-level integration tests to use a local provider
// endpoint and explicit cross-platform target without real installations.
func newService(log *logger.Logger, installDir, apiURL string, target platform.Info) *Service {
	return &Service{
		logger:     log,
		downloader: downloader.New(log),
		fs:         filesystem.New(log),
		extractor:  archiver.NewZipExtractor(log),
		tarGz:      archiver.NewTarGzExtractor(log),
		installDir: installDir,
		apiURL:     apiURL,
		platform:   target,
	}
}

// Install resolves majorVersion (a major, minor or exact version) and returns
// the installed version directory name, for example "v17.0.12". An installed
// match is reused without network access; otherwise the newest matching Zulu
// JDK is downloaded, verified and installed.
//
// Install holds the Java lock (see lockRuntime) for its whole run, so
// concurrent aem processes install one after the other; the installed-version
// check runs after the lock is acquired, so a JDK another process installed
// while this one waited is reused rather than downloaded again.
func (s *Service) Install(majorVersion string) (string, error) {
	requested, err := validateVersionSpec(majorVersion)
	if err != nil {
		return "", err
	}

	runtimeLock, err := s.lockRuntime()
	if err != nil {
		return "", err
	}
	defer runtimeLock.Release()
	return s.install(requested)
}

// InstallAndUse is Install followed by Use under a single hold of the Java
// lock, and returns the version Install would. Taking the lock once closes
// the gap between the two calls, in which another process could uninstall
// the JDK just installed or reused (it is not linked yet, so that process's
// active-version check does not protect it).
func (s *Service) InstallAndUse(majorVersion, symlinkPath string) (string, error) {
	requested, err := validateVersionSpec(majorVersion)
	if err != nil {
		return "", err
	}
	if symlinkPath == "" {
		return "", errors.NewValidationError("symlink path not configured")
	}

	runtimeLock, err := s.lockRuntime()
	if err != nil {
		return "", err
	}
	defer runtimeLock.Release()
	version, err := s.install(requested)
	if err != nil {
		return "", err
	}
	if err := s.use(version, symlinkPath); err != nil {
		return "", err
	}
	return version, nil
}

// install is Install without the lock; requested is already validated.
func (s *Service) install(requested string) (string, error) {
	s.logger.Debug("Installing JDK version: %s", requested)

	installedVersion, err := s.findInstalledVersion(requested)
	if err != nil {
		return "", err
	}
	if installedVersion != "" {
		s.logger.Debug("JDK version %s already installed", installedVersion)
		return installedVersion, nil
	}

	// Fetch available packages, newest first.
	packages, err := s.fetchPackages(requested, s.platform)
	if err != nil {
		return "", err
	}

	if len(packages) == 0 {
		return "", errors.NewValidationError("no JDK packages found for version " + requested)
	}

	pkg := packages[0]

	// Create version string
	versionStr := s.createVersionString(pkg.JavaVersion)
	if !installedDirPattern.MatchString(versionStr) {
		return "", errors.NewAPIError(fmt.Sprintf("Azul metadata returned an invalid java_version %v for %s", pkg.JavaVersion, pkg.Name), nil)
	}
	finalPath, err := filesystem.SafeJoin(s.installDir, "java", versionStr)
	if err != nil {
		return "", err
	}

	// Download and install
	if err := s.downloadAndInstall(pkg, finalPath); err != nil {
		return "", err
	}

	s.logger.Debug("Successfully installed JDK version: %s", versionStr)
	return versionStr, nil
}

// findInstalledVersion treats a requested major or minor version as a stable
// constraint. Once a matching JDK is installed, setup reuses it instead of
// silently downloading a newer patch release on every invocation. requested
// must already be validated and have no "v" prefix. It returns "" when no
// installed directory matches.
func (s *Service) findInstalledVersion(requested string) (string, error) {
	matches, err := s.findInstalledVersions(requested)
	if err != nil || len(matches) == 0 {
		return "", err
	}
	return matches[0], nil
}

// findInstalledVersions returns every installed version directory matching
// the validated requested spec on component boundaries, newest first.
func (s *Service) findInstalledVersions(requested string) ([]string, error) {
	javaDir := filepath.Join(s.installDir, "java")
	if !s.fs.Exists(javaDir) {
		return nil, nil
	}
	entries, err := s.fs.ListDir(javaDir)
	if err != nil {
		return nil, err
	}
	var matches []string
	for _, entry := range entries {
		if !entry.IsDir() {
			continue
		}
		name := entry.Name()
		if !installedDirPattern.MatchString(name) {
			continue
		}
		if !matchesVersionSpec(strings.TrimPrefix(name, "v"), requested) {
			continue
		}
		if _, ok := parseVersionParts(name); !ok {
			continue
		}
		matches = append(matches, name)
	}
	sort.SliceStable(matches, func(i, j int) bool {
		return compareVersionStrings(matches[i], matches[j]) > 0
	})
	return matches, nil
}

// ResolveInstalled returns the installed version directory (for example
// "v17.0.12") that matches spec on version-component boundaries: "17" and
// "v17.0" match "v17.0.12", but "17.0.1" does not match "v17.0.12". When
// several directories match, the highest version wins. It returns a
// validation error for a malformed spec or when nothing matches.
func (s *Service) ResolveInstalled(spec string) (string, error) {
	requested, err := validateVersionSpec(spec)
	if err != nil {
		return "", err
	}
	version, err := s.findInstalledVersion(requested)
	if err != nil {
		return "", err
	}
	if version == "" {
		return "", errors.NewValidationError("JDK version not installed: " + requested)
	}
	return version, nil
}

// ResolveUninstall returns the installed version directory that Uninstall
// would remove for spec. Unlike ResolveInstalled it never guesses: when spec
// is a prefix that several installed versions match (for example "17" with
// v17.0.10 and v17.0.12 installed) it returns a validation error listing
// them. An installed version equal to spec always wins.
func (s *Service) ResolveUninstall(spec string) (string, error) {
	requested, err := validateVersionSpec(spec)
	if err != nil {
		return "", err
	}
	matches, err := s.findInstalledVersions(requested)
	if err != nil {
		return "", err
	}
	switch len(matches) {
	case 0:
		return "", errors.NewValidationError("JDK version not installed: " + requested)
	case 1:
		return matches[0], nil
	}
	for _, match := range matches {
		if match == "v"+requested {
			return match, nil
		}
	}
	candidates := make([]string, len(matches))
	for i, match := range matches {
		candidates[i] = strings.TrimPrefix(match, "v")
	}
	return "", errors.NewValidationError(fmt.Sprintf("JDK version %s matches several installed versions (%s); specify the exact version to uninstall", requested, strings.Join(candidates, ", ")))
}

// Use activates the installed JDK matching version (see ResolveInstalled) by
// pointing symlinkPath at it. It holds the Java lock, so the JDK cannot be
// uninstalled between resolving and linking.
func (s *Service) Use(version string, symlinkPath string) error {
	runtimeLock, err := s.lockRuntime()
	if err != nil {
		return err
	}
	defer runtimeLock.Release()
	return s.use(version, symlinkPath)
}

// use is Use without the lock.
func (s *Service) use(version string, symlinkPath string) error {
	resolved, err := s.ResolveInstalled(version)
	if err != nil {
		return err
	}
	s.logger.Debug("Setting JDK version: %s", resolved)

	versionPath, err := filesystem.SafeJoin(s.installDir, "java", resolved)
	if err != nil {
		return err
	}
	if !s.fs.Exists(versionPath) {
		return errors.NewValidationError("JDK version not installed: " + resolved)
	}

	if symlinkPath == "" {
		return errors.NewValidationError("symlink path not configured")
	}

	if err := s.ensureMacOSJavaHome(versionPath); err != nil {
		return err
	}

	if err := s.fs.CreateSymlink(symlinkPath, versionPath); err != nil {
		return err
	}

	s.logger.Debug("Successfully set JDK version: %s", resolved)
	return nil
}

// ensureMacOSJavaHome normalizes Azul archives that wrap the JDK bundle in a
// compatibility directory. Some Zulu 8 packages expose bin/java at the
// archive root through symlinks while keeping the real home below
// <name>.jdk/Contents/Home. AEM's shell integration uses Contents/Home as the
// stable macOS JAVA_HOME, so make that path available before activating the
// runtime.
func (s *Service) ensureMacOSJavaHome(versionPath string) error {
	if s.platform.OS != "darwin" {
		return nil
	}

	javaHome := filepath.Join(versionPath, "Contents", "Home")
	if isJavaHome(javaHome) {
		return nil
	}

	entries, err := s.fs.ListDir(versionPath)
	if err != nil {
		return err
	}
	for _, entry := range entries {
		if !entry.IsDir() || !strings.HasSuffix(entry.Name(), ".jdk") {
			continue
		}
		bundleHome := filepath.Join(versionPath, entry.Name(), "Contents", "Home")
		if !isJavaHome(bundleHome) {
			continue
		}
		if err := s.fs.CreateSymlink(javaHome, bundleHome); err != nil {
			return fmt.Errorf("failed to normalize macOS JDK home: %w", err)
		}
		return nil
	}

	return errors.NewValidationError("installed macOS JDK does not contain Contents/Home")
}

func isJavaHome(path string) bool {
	info, err := os.Stat(filepath.Join(path, "bin", "java"))
	return err == nil && !info.IsDir()
}

// runtimeLockName names the Java lock file below $AEM_HOME/locks.
const runtimeLockName = "java"

// lockPath returns $AEM_HOME/locks/java.lock. installDir is
// $AEM_HOME/sys_installed (filesystem.GetInstallDir), so AEM_HOME is its
// parent; deriving it from installDir keeps the lock next to the installs it
// protects even when AEM_HOME changes after the service was created.
func (s *Service) lockPath() string {
	return filepath.Join(filepath.Dir(filepath.Clean(s.installDir)), "locks", runtimeLockName+".lock")
}

// lockRuntime takes the cross-process Java lock held by the mutating entry
// points (Install, Use, InstallAndUse, Uninstall). It is per runtime, so a Node.js
// operation never waits for it. Locks are not re-entrant (see pkg/lock): code
// running under it calls the unexported install/use/uninstall, never the
// locked public methods. Read-only methods (List, ResolveInstalled,
// ResolveUninstall, CurrentAt) do not lock.
func (s *Service) lockRuntime() (*lock.Lock, error) {
	path := s.lockPath()
	return lock.Acquire(path, func() {
		s.logger.Info("Waiting for another aem process to finish with %s (lock: %s)", runtimeLockName, path)
	})
}

func (s *Service) List() ([]string, error) {
	javaPath := filepath.Join(s.installDir, "java")
	if err := s.fs.EnsureDir(javaPath); err != nil {
		return nil, err
	}

	entries, err := s.fs.ListDir(javaPath)
	if err != nil {
		return nil, err
	}

	state, err := s.fs.GetState()
	if err != nil {
		s.logger.Error("Failed to create state reader for JDK: %v", err)
	}

	currentVersion := ""
	if state != nil {
		currentVersion, err = state.CurrentJavaVersion()
		if err != nil {
			s.logger.Error("Failed to get current JDK version: %v", err)
			currentVersion = ""
		}
	}

	var installed []string
	for _, entry := range entries {
		if entry.IsDir() {
			installed = append(installed, entry.Name())
		}
	}

	sort.Slice(installed, func(i, j int) bool {
		return compareVersionStrings(installed[i], installed[j]) < 0
	})

	var versions []string
	for _, version := range installed {
		cleanVersion := strings.TrimPrefix(version, "v")
		prefix := "   "
		if cleanVersion == currentVersion || version == currentVersion {
			prefix = "*  "
		}
		versions = append(versions, prefix+version)
	}

	return versions, nil
}

// azulArchiveType picks the archive format to request. Linux packages for
// aarch64, aarch32hf, i686 and musl are published only as tar.gz, so Linux
// always uses tar.gz; macOS and Windows keep zip, which exists for every
// supported architecture there.
func azulArchiveType(target platform.Info) string {
	if target.OS == "linux" {
		return "tar.gz"
	}
	return "zip"
}

// fetchPackages returns the Zulu JDK packages for javaVersion on target,
// newest first. It first asks for packages flagged latest=true, which is what
// a major or minor spec normally wants; Azul only flags the newest builds that
// way, so an exact pin of an older release (17.0.12) gets no result and is
// retried without the flag. The server's java_version filter, ordering and
// os/libc matching are not trusted: results are filtered on component
// boundaries, by libc, without CRaC builds, and sorted by java_version.
func (s *Service) fetchPackages(javaVersion string, target platform.Info) ([]AzulPackage, error) {
	packages, err := s.queryPackages(javaVersion, target, true)
	if err != nil {
		return nil, err
	}
	packages = selectPackages(packages, javaVersion, target)
	if len(packages) > 0 {
		return packages, nil
	}
	packages, err = s.queryPackages(javaVersion, target, false)
	if err != nil {
		return nil, err
	}
	return selectPackages(packages, javaVersion, target), nil
}

func (s *Service) queryPackages(javaVersion string, target platform.Info, latest bool) ([]AzulPackage, error) {
	osName, arch, err := target.AzulTarget()
	if err != nil {
		return nil, err
	}
	endpoint, err := url.Parse(s.apiURL)
	if err != nil {
		return nil, fmt.Errorf("invalid Azul metadata URL: %w", err)
	}
	query := endpoint.Query()
	query.Set("java_version", javaVersion)
	query.Set("arch", arch)
	query.Set("os", osName)
	if bitness := target.AzulHWBitness(); bitness != "" {
		query.Set("hw_bitness", bitness)
	}
	query.Set("archive_type", azulArchiveType(target))
	query.Set("java_package_type", "jdk")
	query.Set("availability_types", "CA")
	query.Set("release_status", "ga")
	query.Set("javafx_bundled", "false")
	query.Set("crac_supported", "false")
	query.Set("include_fields", "sha256_hash,lib_c_type,crac_supported")
	query.Set("page_size", "1000")
	if latest {
		query.Set("latest", "true")
	}
	endpoint.RawQuery = query.Encode()
	apiURL := endpoint.String()

	s.logger.Debug("Fetching JDK packages from: %s", apiURL)

	body, err := s.downloader.GetBytes(apiURL, maxMetadataBytes)
	if err != nil {
		return nil, errors.NewAPIError("failed to fetch JDK packages", err)
	}

	var packages []AzulPackage
	if err := json.Unmarshal(body, &packages); err != nil {
		return nil, errors.NewAPIError("failed to parse API response", err)
	}

	return packages, nil
}

// selectPackages keeps the packages that match spec on component boundaries
// and the target's libc, drops CRaC builds, and sorts newest first.
func selectPackages(packages []AzulPackage, spec string, target platform.Info) []AzulPackage {
	selected := make([]AzulPackage, 0, len(packages))
	for _, pkg := range packages {
		if len(pkg.JavaVersion) == 0 || pkg.CracSupported || strings.Contains(strings.ToLower(pkg.Name), "-crac-") {
			continue
		}
		if !matchesVersionSpec(joinVersion(pkg.JavaVersion), spec) {
			continue
		}
		if target.OS == "linux" && isMuslPackage(pkg) != target.IsMusl() {
			continue
		}
		selected = append(selected, pkg)
	}
	sort.SliceStable(selected, func(i, j int) bool {
		return compareVersionParts(selected[i].JavaVersion, selected[j].JavaVersion) > 0
	})
	return selected
}

// isMuslPackage reports whether a Linux package is built for musl libc. The
// lib_c_type field is authoritative; the file name is the fallback.
func isMuslPackage(pkg AzulPackage) bool {
	if libc := strings.ToLower(pkg.LibCType); libc != "" {
		return libc == "musl"
	}
	return strings.Contains(strings.ToLower(pkg.Name), "musl")
}

func joinVersion(parts []int) string {
	values := make([]string, len(parts))
	for i, v := range parts {
		values[i] = strconv.Itoa(v)
	}
	return strings.Join(values, ".")
}

// downloadAndInstall downloads pkg into a private staging directory, verifies
// its SHA-256 against the Azul metadata, extracts it and renames the JDK root
// into finalPath. Nothing is written to finalPath unless every step succeeds,
// and concurrent installs never share staging paths.
func (s *Service) downloadAndInstall(pkg AzulPackage, finalPath string) error {
	if err := validateArchiveName(pkg.Name); err != nil {
		return err
	}
	expectedHash := strings.TrimSpace(pkg.SHA256Hash)
	if expectedHash == "" {
		return errors.NewAPIError(fmt.Sprintf("Azul metadata did not provide a sha256_hash for %s; refusing to install an unverified JDK", pkg.Name), nil)
	}
	if pkg.DownloadURL == "" {
		return errors.NewAPIError("Azul metadata did not provide a download_url for "+pkg.Name, nil)
	}

	// Get temp directory from AEM_HOME
	tmpDir, err := s.fs.GetTempDir()
	if err != nil {
		return err
	}
	removeStaleStaging(s.logger, tmpDir, jdkStagingPrefix, staleStagingAge, time.Now())
	stageDir, err := os.MkdirTemp(tmpDir, jdkStagingPrefix)
	if err != nil {
		return errors.NewFileSystemError("failed to create JDK staging directory", err)
	}
	defer func() {
		if err := s.fs.RemoveAll(stageDir); err != nil {
			s.logger.Debug("Failed to clean up %s: %v", stageDir, err)
		}
	}()

	archivePath := filepath.Join(stageDir, pkg.Name)
	extractDir := filepath.Join(stageDir, "extract")

	// Download
	if err := s.downloader.Download(pkg.DownloadURL, archivePath); err != nil {
		return err
	}
	if err := checksum.VerifyFile(archivePath, checksum.SHA256, expectedHash); err != nil {
		return errors.NewDownloadError("Zulu JDK archive failed verification", err)
	}

	// The name was validated above to end in .zip or .tar.gz.
	if strings.HasSuffix(strings.ToLower(pkg.Name), ".zip") {
		if err := s.extractor.Extract(archivePath, extractDir); err != nil {
			return err
		}
	} else {
		if err := s.tarGz.Extract(archivePath, extractDir); err != nil {
			return err
		}
	}

	// Find extracted root directory
	entries, err := s.fs.ListDir(extractDir)
	if err != nil {
		return err
	}

	if len(entries) != 1 || !entries[0].IsDir() {
		return errors.NewExtractionError("expected single root directory in JDK archive", nil)
	}

	extractedRoot := filepath.Join(extractDir, entries[0].Name())

	// Ensure destination directory exists
	if err := s.fs.EnsureDir(filepath.Dir(finalPath)); err != nil {
		return err
	}

	// Rename into place. An existing finalPath is left alone: installs are
	// only ever renamed in complete, so it was put there by a concurrent run.
	if err := s.fs.Move(extractedRoot, finalPath); err != nil {
		if info, statErr := os.Stat(finalPath); statErr == nil && info.IsDir() {
			s.logger.Debug("JDK %s was installed concurrently; keeping it", finalPath)
			return nil
		}
		return err
	}
	return nil
}

// jdkStagingPrefix names the per-install staging directories below
// $AEM_HOME/tmp.
const jdkStagingPrefix = "jdk-"

// staleStagingAge is how old a staging entry must be before a later install
// removes it. A staging directory normally disappears when its install
// returns; one this old was left by a run that was killed or crashed.
const staleStagingAge = 24 * time.Hour

// removeStaleStaging deletes entries of dir whose name starts with prefix and
// that were last modified before now-maxAge. Errors are logged and ignored:
// cleanup must never make an install fail.
func removeStaleStaging(log *logger.Logger, dir, prefix string, maxAge time.Duration, now time.Time) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return
	}
	cutoff := now.Add(-maxAge)
	for _, entry := range entries {
		if !strings.HasPrefix(entry.Name(), prefix) {
			continue
		}
		info, err := entry.Info()
		if err != nil || !info.ModTime().Before(cutoff) {
			continue
		}
		path := filepath.Join(dir, entry.Name())
		if err := os.RemoveAll(path); err != nil {
			log.Debug("Failed to remove stale staging directory %s: %v", path, err)
			continue
		}
		log.Debug("Removed stale staging directory %s", path)
	}
}

func (s *Service) createVersionString(javaVersion []int) string {
	return "v" + joinVersion(javaVersion)
}

// CurrentAt returns the active JDK version (without "v") selected by the link
// at symlinkPath, or by $AEM_HOME/current/java when symlinkPath is empty. It
// returns "" when the link does not exist.
func (s *Service) CurrentAt(symlinkPath string) (string, error) {
	if symlinkPath = strings.TrimSpace(symlinkPath); symlinkPath != "" {
		return state.New(state.NewOSReader(), "").CurrentVersionAt(symlinkPath, "java")
	}
	st, err := s.fs.GetState()
	if err != nil {
		return "", err
	}
	return st.CurrentJavaVersion()
}

// GetCurrentJDKVersion returns the active JDK version, honoring
// AEM_JAVA_SYMLINK.
func (s *Service) GetCurrentJDKVersion() (string, error) {
	return s.CurrentAt(os.Getenv("AEM_JAVA_SYMLINK"))
}

// Uninstall removes the installed JDK that spec resolves to (see
// ResolveUninstall). It fails when nothing matches, when a prefix matches
// several installed versions, and refuses to remove the active version. It
// holds the Java lock and resolves majorVersion after acquiring it.
func (s *Service) Uninstall(majorVersion string) error {
	runtimeLock, err := s.lockRuntime()
	if err != nil {
		return err
	}
	defer runtimeLock.Release()
	return s.uninstall(majorVersion)
}

// uninstall is Uninstall without the lock.
func (s *Service) uninstall(majorVersion string) error {
	resolved, err := s.ResolveUninstall(majorVersion)
	if err != nil {
		return err
	}
	s.logger.Debug("Un-installing JDK version: %s", resolved)

	versionPath, err := filesystem.SafeJoin(s.installDir, "java", resolved)
	if err != nil {
		return err
	}

	// Check if the environment is being set
	currentVersion, err := s.GetCurrentJDKVersion()
	if err != nil {
		return err
	}

	if currentVersion != "" && "v"+strings.TrimPrefix(currentVersion, "v") == resolved {
		return errors.UninstallError(fmt.Sprintf("cannot uninstall version %s as it's the currently active version", strings.TrimPrefix(resolved, "v")), nil)
	}

	// Remove version
	s.logger.Debug("Removing JDK version %s from %s", resolved, versionPath)
	if err := s.fs.RemoveAll(versionPath); err != nil {
		return fmt.Errorf("failed to remove JDK version %s: %w", resolved, err)
	}

	s.logger.Debug("Successfully removed JDK version %s", resolved)
	return nil
}

func normalizeRequestedVersion(version string) string {
	return strings.TrimPrefix(strings.TrimSpace(version), "v")
}
