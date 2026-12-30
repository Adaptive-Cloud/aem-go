package node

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
	"fmt"
	"net/url"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"time"

	"golang.org/x/mod/semver"
	"golang.org/x/net/html"
)

type Service struct {
	logger     *logger.Logger
	downloader *downloader.Downloader
	fs         *filesystem.FileSystem
	zipper     *archiver.ZipExtractor
	tarGz      *archiver.TarGzExtractor
	installDir string
	distURL    string
	platform   platform.Info
}

func NewService(logger *logger.Logger, installDir string) *Service {
	return newService(logger, installDir, "https://nodejs.org/dist", platform.GetInfo())
}

// newService permits package-level integration tests to supply a local
// distribution server and an explicit target without changing production API.
func newService(log *logger.Logger, installDir, distURL string, target platform.Info) *Service {
	return &Service{
		logger:     log,
		downloader: downloader.New(log),
		fs:         filesystem.New(log),
		zipper:     archiver.NewZipExtractor(log),
		tarGz:      archiver.NewTarGzExtractor(log),
		installDir: installDir,
		distURL:    strings.TrimSuffix(distURL, "/"),
		platform:   target,
	}
}

// versionSpecPattern accepts a Node.js version or version prefix such as
// "20", "v20.19" or "20.19.4". Anything else (path separators, "..", tags
// like "lts") is rejected before it can reach a filesystem path. The same
// pattern recognises installed version directories ("v20.19.4", or the
// unprefixed form older layouts may contain).
var versionSpecPattern = regexp.MustCompile(`^v?[0-9]+(\.[0-9]+)*$`)

// maxChecksumListBytes bounds the SHASUMS256.txt download. Real lists are a
// few kilobytes.
const maxChecksumListBytes = 1 << 20

// normalizeSpec validates spec and returns it without the leading "v".
func normalizeSpec(spec string) (string, error) {
	spec = strings.TrimSpace(spec)
	if spec == "" {
		return "", errors.NewValidationError("Node.js version is required")
	}
	if !versionSpecPattern.MatchString(spec) {
		return "", errors.NewValidationError(fmt.Sprintf("invalid Node.js version %q: expected digits separated by dots, for example 20 or 20.19.4", spec))
	}
	return strings.TrimPrefix(spec, "v"), nil
}

// matchesSpec reports whether version (with or without "v") satisfies spec
// (without "v") on a version-component boundary, so "18.2" matches 18.2.0
// but not 18.20.0, and "2" matches 2.x but not 20.x.
func matchesSpec(version, spec string) bool {
	version = strings.TrimPrefix(version, "v")
	return version == spec || strings.HasPrefix(version, spec+".")
}

// Install resolves majorVersion (a full version or a prefix such as "20" or
// "20.19") and returns the installed version without the "v" prefix. An
// installed version that satisfies the request is reused without any network
// access, so repeated setup runs are stable and work offline. Otherwise the
// newest matching remote release is downloaded, checksum-verified against the
// release's SHASUMS256.txt, and installed.
//
// Install holds the Node.js lock (see lockRuntime) for its whole run, so
// concurrent aem processes install one after the other; the installed-version
// check runs after the lock is acquired, so a version another process
// installed while this one waited is reused rather than downloaded again.
func (s *Service) Install(majorVersion string) (string, error) {
	s.logger.Debug("Installing Node.js version: %s", majorVersion)

	spec, err := normalizeSpec(majorVersion)
	if err != nil {
		return "", err
	}

	runtimeLock, err := s.lockRuntime()
	if err != nil {
		return "", err
	}
	defer runtimeLock.Release()
	return s.install(spec)
}

// InstallAndUse is Install followed by Use under a single hold of the
// Node.js lock, and returns the version Install would. Taking the lock once
// closes the gap between the two calls, in which another process could
// uninstall the version just installed or reused (it is not linked yet, so
// that process's active-version check does not protect it).
func (s *Service) InstallAndUse(majorVersion, symlinkPath string) (string, error) {
	spec, err := normalizeSpec(majorVersion)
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
	version, err := s.install(spec)
	if err != nil {
		return "", err
	}
	if err := s.use(version, symlinkPath); err != nil {
		return "", err
	}
	return version, nil
}

// install is Install without the lock; spec is validated and has no "v".
func (s *Service) install(spec string) (string, error) {
	// Local first: an installed version that satisfies the request is reused
	// without contacting the distribution server.
	installedDir, err := s.findInstalledDir(spec)
	if err != nil {
		return "", err
	}
	if installedDir != "" {
		s.logger.Debug("Node.js version %s already installed", installedDir)
		return strings.TrimPrefix(installedDir, "v"), nil
	}

	// Get available versions
	versions, err := s.GetVersions()
	if err != nil {
		return "", err
	}

	// GetVersions is sorted ascending, so the last match is the newest.
	latest := ""
	for _, v := range versions {
		if matchesSpec(v, spec) {
			latest = v
		}
	}
	if latest == "" {
		return "", errors.NewValidationError("no Node.js versions found matching: v" + spec)
	}
	s.logger.Debug("Installing latest version: %s", latest)

	// Download and install
	downloadURL, err := s.getDownloadURL(latest)
	if err != nil {
		return "", err
	}

	if err := s.downloadAndInstall(downloadURL, strings.TrimPrefix(latest, "v")); err != nil {
		return "", err
	}

	s.logger.Debug("Successfully installed Node.js version: %s", latest)
	return strings.TrimPrefix(latest, "v"), nil
}

// ResolveInstalled returns the newest installed Node.js version (without the
// "v" prefix, as Install returns it) that matches spec on a version-component
// boundary. spec may be given with or without "v". It returns a validation
// error when spec is invalid or no installed version matches.
func (s *Service) ResolveInstalled(spec string) (string, error) {
	dir, err := s.resolveInstalledDir(spec)
	if err != nil {
		return "", err
	}
	return strings.TrimPrefix(dir, "v"), nil
}

// resolveInstalledDir is ResolveInstalled but returns the directory name
// below <installDir>/node.
func (s *Service) resolveInstalledDir(spec string) (string, error) {
	normalized, err := normalizeSpec(spec)
	if err != nil {
		return "", err
	}
	dir, err := s.findInstalledDir(normalized)
	if err != nil {
		return "", err
	}
	if dir == "" {
		return "", errors.NewValidationError("Node.js version not installed: " + normalized)
	}
	return dir, nil
}

// findInstalledDir returns the directory name of the newest installed version
// matching the already-validated spec (without "v"), or "" when none does.
func (s *Service) findInstalledDir(spec string) (string, error) {
	dirs, err := s.findInstalledDirs(spec)
	if err != nil || len(dirs) == 0 {
		return "", err
	}
	return dirs[0], nil
}

// findInstalledDirs returns the directory names of every installed version
// matching the already-validated spec (without "v"), newest first.
func (s *Service) findInstalledDirs(spec string) ([]string, error) {
	nodeDir := filepath.Join(s.installDir, "node")
	entries, err := os.ReadDir(nodeDir)
	if err != nil {
		if os.IsNotExist(err) {
			return nil, nil
		}
		return nil, errors.NewFileSystemError("failed to read installed Node.js versions", err)
	}

	var dirs []string
	for _, entry := range entries {
		name := entry.Name()
		if !entry.IsDir() || !versionSpecPattern.MatchString(name) || !matchesSpec(name, spec) {
			continue
		}
		dirs = append(dirs, name)
	}
	sort.SliceStable(dirs, func(i, j int) bool {
		return semver.Compare(canonicalVersion(dirs[i]), canonicalVersion(dirs[j])) > 0
	})
	return dirs, nil
}

// ResolveUninstall returns the installed version (without "v") that
// Uninstall would remove for spec. Unlike ResolveInstalled it never guesses:
// when spec is a prefix that several installed versions match (for example
// "20" with 20.1.0 and 20.19.4 installed) it returns a validation error that
// lists them. An installed version equal to spec always wins.
func (s *Service) ResolveUninstall(spec string) (string, error) {
	dir, err := s.resolveUninstallDir(spec)
	if err != nil {
		return "", err
	}
	return strings.TrimPrefix(dir, "v"), nil
}

func (s *Service) resolveUninstallDir(spec string) (string, error) {
	normalized, err := normalizeSpec(spec)
	if err != nil {
		return "", err
	}
	dirs, err := s.findInstalledDirs(normalized)
	if err != nil {
		return "", err
	}
	switch len(dirs) {
	case 0:
		return "", errors.NewValidationError("Node.js version not installed: " + normalized)
	case 1:
		return dirs[0], nil
	}
	// Prefer the "v" directory when an older unprefixed layout also exists.
	for _, exact := range []string{"v" + normalized, normalized} {
		for _, dir := range dirs {
			if dir == exact {
				return dir, nil
			}
		}
	}
	candidates := make([]string, 0, len(dirs))
	seen := map[string]bool{}
	for _, dir := range dirs {
		version := strings.TrimPrefix(dir, "v")
		if !seen[version] {
			seen[version] = true
			candidates = append(candidates, version)
		}
	}
	return "", errors.NewValidationError(fmt.Sprintf("Node.js version %s matches several installed versions (%s); specify the exact version to uninstall", normalized, strings.Join(candidates, ", ")))
}

func canonicalVersion(name string) string {
	return "v" + strings.TrimPrefix(name, "v")
}

// Use activates the installed version matching version (see
// ResolveInstalled) by pointing symlinkPath at it. It holds the Node.js lock,
// so the version cannot be uninstalled between resolving and linking.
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
	s.logger.Debug("Setting Node.js version: %s", version)

	dir, err := s.resolveInstalledDir(version)
	if err != nil {
		return err
	}
	versionPath, err := filesystem.SafeJoin(s.installDir, "node", dir)
	if err != nil {
		return err
	}

	if symlinkPath == "" {
		return errors.NewValidationError("symlink path not configured")
	}

	if err := s.fs.CreateSymlink(symlinkPath, versionPath); err != nil {
		return err
	}

	s.logger.Debug("Successfully set Node.js version: %s", dir)
	return nil
}

// runtimeLockName names the Node.js lock file below $AEM_HOME/locks.
const runtimeLockName = "node"

// lockPath returns $AEM_HOME/locks/node.lock. installDir is
// $AEM_HOME/sys_installed (filesystem.GetInstallDir), so AEM_HOME is its
// parent; deriving it from installDir keeps the lock next to the installs it
// protects even when AEM_HOME changes after the service was created.
func (s *Service) lockPath() string {
	return filepath.Join(filepath.Dir(filepath.Clean(s.installDir)), "locks", runtimeLockName+".lock")
}

// lockRuntime takes the cross-process Node.js lock held by the mutating entry
// points (Install, Use, InstallAndUse, Uninstall). It is per runtime, so a Java operation
// never waits for it. Locks are not re-entrant (see pkg/lock): code running
// under it calls the unexported install/use/uninstall, never the locked
// public methods. Read-only methods (List, ResolveInstalled, CurrentAt,
// GetVersions) do not lock.
func (s *Service) lockRuntime() (*lock.Lock, error) {
	path := s.lockPath()
	return lock.Acquire(path, func() {
		s.logger.Info("Waiting for another aem process to finish with %s (lock: %s)", runtimeLockName, path)
	})
}

func (s *Service) List() ([]string, error) {
	nodePath := filepath.Join(s.installDir, "node")
	if err := s.fs.EnsureDir(nodePath); err != nil {
		return nil, err
	}

	entries, err := s.fs.ListDir(nodePath)
	if err != nil {
		return nil, err
	}

	state, err := s.fs.GetState()
	if err != nil {
		s.logger.Error("Failed to create state reader for Node.js: %v", err)
	}

	currentVersion := ""
	if state != nil {
		currentVersion, err = state.CurrentNodeVersion()
		if err != nil {
			s.logger.Error("Failed to get current Node.js version: %v", err)
			currentVersion = ""
		}
	}

	var versions []string
	for _, entry := range entries {
		if entry.IsDir() {
			version := entry.Name()
			cleanVersion := strings.TrimPrefix(version, "v")
			prefix := "   "
			if cleanVersion == currentVersion || version == currentVersion {
				prefix = "*  "
			}
			versions = append(versions, prefix+version)
		}
	}

	return versions, nil
}

func (s *Service) GetVersions() ([]string, error) {
	s.logger.Debug("Fetching Node.js versions")

	resp, err := s.downloader.GetHTML(s.distURL + "/")
	if err != nil {
		return nil, errors.NewAPIError("failed to fetch Node.js versions", err)
	}
	defer resp.Close()

	doc, err := html.Parse(resp)
	if err != nil {
		return nil, errors.NewAPIError("failed to parse HTML response", err)
	}

	var versions []string
	var f func(*html.Node)
	f = func(n *html.Node) {
		if n.Type == html.ElementNode && n.Data == "a" {
			for _, attr := range n.Attr {
				if attr.Key == "href" &&
					strings.HasPrefix(attr.Val, "v") &&
					strings.HasSuffix(attr.Val, "/") &&
					semver.IsValid(attr.Val[:len(attr.Val)-1]) {
					version := strings.TrimSuffix(attr.Val, "/")
					versions = append(versions, version)
				}
			}
		}
		for c := n.FirstChild; c != nil; c = c.NextSibling {
			f(c)
		}
	}
	f(doc)

	sort.Slice(versions, func(i, j int) bool {
		return semver.Compare(versions[i], versions[j]) < 0
	})

	return versions, nil
}

func (s *Service) getDownloadURL(version string) (string, error) {
	target, err := s.platform.NodeTarget()
	if err != nil {
		return "", err
	}
	archiveSuffix := ".tar.gz"
	if s.platform.OS == "windows" {
		archiveSuffix = ".zip"
	}

	pageURL := s.distURL + "/" + version
	s.logger.Debug("Searching for Node.js binary at: %s", pageURL)

	resp, err := s.downloader.GetHTML(pageURL)
	if err != nil {
		return "", errors.NewAPIError("failed to fetch Node.js download page", err)
	}
	defer resp.Close()

	doc, err := html.Parse(resp)
	if err != nil {
		return "", errors.NewAPIError("failed to parse download page", err)
	}

	var downloadURL string
	var f func(*html.Node)
	f = func(n *html.Node) {
		if n.Type == html.ElementNode && n.Data == "a" {
			for _, attr := range n.Attr {
				if attr.Key == "href" &&
					strings.Contains(attr.Val, target) &&
					strings.HasSuffix(attr.Val, archiveSuffix) {
					downloadURL = resolveDownloadURL(pageURL, attr.Val)
					return
				}
			}
		}
		for c := n.FirstChild; c != nil; c = c.NextSibling {
			f(c)
		}
	}
	f(doc)

	if downloadURL == "" {
		return "", errors.NewValidationError("no suitable Node.js binary found for " + target)
	}

	return downloadURL, nil
}

func resolveDownloadURL(pageURL, reference string) string {
	page, err := url.Parse(pageURL + "/")
	if err != nil {
		return reference
	}
	ref, err := url.Parse(reference)
	if err != nil {
		return reference
	}
	return page.ResolveReference(ref).String()
}

// downloadAndInstall downloads the archive at archiveURL into a private
// staging directory, verifies it against the release's SHASUMS256.txt,
// extracts it there and renames the extracted root into place. The version
// directory therefore appears only once it is complete; on any failure the
// staging directory is removed and no version directory is left behind.
func (s *Service) downloadAndInstall(archiveURL, version string) error {
	finalPath, err := filesystem.SafeJoin(s.installDir, "node", "v"+version)
	if err != nil {
		return err
	}

	fileName := archiveFileName(archiveURL)
	if fileName == "" {
		return errors.NewValidationError("cannot determine Node.js archive name from " + archiveURL)
	}

	// Fetch the checksum list first: it is small and a missing entry should
	// fail before a large download.
	sumsURL := s.distURL + "/v" + version + "/SHASUMS256.txt"
	sums, err := s.downloader.GetBytes(sumsURL, maxChecksumListBytes)
	if err != nil {
		return errors.NewDownloadError("failed to fetch Node.js checksums from "+sumsURL, err)
	}
	expected, err := checksum.Parse(sums, fileName)
	if err != nil {
		return errors.NewValidationError(fmt.Sprintf("cannot verify Node.js archive %s: %v", fileName, err))
	}

	// Get temp directory from AEM_HOME. Each install gets its own staging
	// directory so concurrent runs never touch each other's files.
	tmpDir, err := s.fs.GetTempDir()
	if err != nil {
		return err
	}
	removeStaleStaging(s.logger, tmpDir, nodeStagingPrefix, staleStagingAge, time.Now())
	stagingDir, err := os.MkdirTemp(tmpDir, nodeStagingPrefix+version+"-*")
	if err != nil {
		return errors.NewFileSystemError("failed to create Node.js staging directory", err)
	}
	defer func() {
		if err := os.RemoveAll(stagingDir); err != nil {
			s.logger.Debug("Failed to remove staging directory %s: %v", stagingDir, err)
		}
	}()

	archivePath := filepath.Join(stagingDir, fileName)
	extractDir := filepath.Join(stagingDir, "extract")

	// Download
	if err := s.downloader.Download(archiveURL, archivePath); err != nil {
		return err
	}

	if err := checksum.VerifyFile(archivePath, checksum.SHA256, expected); err != nil {
		return errors.NewValidationError("Node.js archive failed checksum verification: " + err.Error())
	}
	s.logger.Debug("Verified SHA-256 of %s", fileName)

	// Extract
	switch {
	case strings.HasSuffix(fileName, ".zip"):
		if err := s.zipper.Extract(archivePath, extractDir); err != nil {
			return err
		}
	case strings.HasSuffix(fileName, ".tar.gz"):
		if err := s.tarGz.Extract(archivePath, extractDir); err != nil {
			return err
		}
	default:
		return errors.NewExtractionError("unsupported Node.js archive format", nil)
	}

	// Find extracted root directory
	entries, err := s.fs.ListDir(extractDir)
	if err != nil {
		return err
	}

	if len(entries) != 1 || !entries[0].IsDir() {
		return errors.NewExtractionError("expected single root directory in Node.js archive", nil)
	}

	extractedRoot := filepath.Join(extractDir, entries[0].Name())

	// Ensure destination directory exists
	if err := s.fs.EnsureDir(filepath.Dir(finalPath)); err != nil {
		return err
	}

	// Never delete an existing version directory: if another aem process
	// finished installing the same version meanwhile, the rename fails and
	// that complete install is kept.
	if err := s.fs.Move(extractedRoot, finalPath); err != nil {
		if info, statErr := os.Stat(finalPath); statErr == nil && info.IsDir() {
			s.logger.Debug("Node.js %s was installed concurrently; keeping existing %s", version, finalPath)
			return nil
		}
		return err
	}
	return nil
}

// nodeStagingPrefix starts the name of every per-install staging directory
// below $AEM_HOME/tmp ("node-v20.19.4-123456").
const nodeStagingPrefix = "node-v"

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

// archiveFileName returns the last path segment of archiveURL, ignoring any
// query string, which is the name SHASUMS256.txt lists.
func archiveFileName(archiveURL string) string {
	parsed, err := url.Parse(archiveURL)
	if err != nil {
		return ""
	}
	name := path.Base(parsed.Path)
	if name == "." || name == "/" || name == "" {
		return ""
	}
	return name
}

// GetCurrentNodeVersion returns the active version from AEM_NODE_SYMLINK when
// set, otherwise from $AEM_HOME/current/node.
func (s *Service) GetCurrentNodeVersion() (string, error) {
	return s.CurrentAt(strings.TrimSpace(os.Getenv("AEM_NODE_SYMLINK")))
}

// CurrentAt returns the active Node.js version (without "v") selected by the
// link at symlinkPath, or by $AEM_HOME/current/node when symlinkPath is
// empty. A missing link yields "" and no error.
func (s *Service) CurrentAt(symlinkPath string) (string, error) {
	if symlinkPath != "" {
		return state.New(state.NewOSReader(), "").CurrentVersionAt(symlinkPath, "node")
	}
	st, err := s.fs.GetState()
	if err != nil {
		return "", err
	}
	return st.CurrentNodeVersion()
}

// Uninstall removes the installed version matching majorVersion (see
// ResolveUninstall). It returns an error when nothing installed matches, when
// a prefix matches several installed versions, or when the match is the
// active version. It holds the Node.js lock and resolves majorVersion after
// acquiring it.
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
	s.logger.Debug("Un-installing Node version: %s", majorVersion)

	dir, err := s.resolveUninstallDir(majorVersion)
	if err != nil {
		return err
	}
	versionPath, err := filesystem.SafeJoin(s.installDir, "node", dir)
	if err != nil {
		return err
	}
	version := strings.TrimPrefix(dir, "v")

	// Check if the environment is being set
	currentVersion, err := s.GetCurrentNodeVersion()
	if err != nil {
		return err
	}

	if strings.TrimPrefix(currentVersion, "v") == version {
		return errors.UninstallError(fmt.Sprintf("cannot uninstall version %s as it's the currently active version", version), nil)
	}

	// Remove version
	s.logger.Debug("Removing Node version %s from %s", version, versionPath)
	if err := s.fs.RemoveAll(versionPath); err != nil {
		return fmt.Errorf("failed to remove Node version %s: %w", version, err)
	}

	s.logger.Debug("Successfully removed Node version %s", version)
	return nil
}
