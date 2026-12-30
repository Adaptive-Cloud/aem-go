package android

import (
	"aem/internal/config"
	"aem/internal/platform"
	"aem/pkg/archiver"
	"aem/pkg/checksum"
	"aem/pkg/downloader"
	"aem/pkg/errors"
	"aem/pkg/filesystem"
	"aem/pkg/lock"
	"aem/pkg/logger"
	"aem/pkg/progress"
	"encoding/xml"
	"fmt"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"
)

const androidRepositoryURL = "https://dl.google.com/android/repository/repository2-1.xml"

// maxRepositoryXMLBytes bounds the repository manifest download. The real
// manifest is a few megabytes; the cap only guards against a runaway response.
const maxRepositoryXMLBytes = 64 << 20

type Service struct {
	logger     *logger.Logger
	downloader *downloader.Downloader
	fs         *filesystem.FileSystem
	zipper     *archiver.ZipExtractor
	installDir string
	runCommand func(sdkRoot, javaHome string, args ...string) ([]byte, error)
	// repositoryURL is the Android repository manifest. Archive URLs in it are
	// resolved relative to this URL. Tests point it at a local server.
	repositoryURL string
	// hostOS overrides the repository host-os value; empty means the current
	// platform. Tests use it to exercise other hosts.
	hostOS string
}

type repositoryXML struct {
	Packages []remotePackage `xml:"remotePackage"`
}

type remotePackage struct {
	Path         string           `xml:"path,attr"`
	Archives     archiveContainer `xml:"archives"`
	Revision     revision         `xml:"revision"`
	DisplayName  string           `xml:"display-name"`
	ChannelRef   channelRef       `xml:"channelRef"`
	UsesLicense  usesLicense      `xml:"uses-license"`
	BaseRevision baseRevision     `xml:"base-revision"`
}

type archiveContainer struct {
	Archive []remoteArchive `xml:"archive"`
}

type remoteArchive struct {
	HostOS struct {
		Value string `xml:",chardata"`
	} `xml:"host-os"`
	Complete struct {
		URL      string          `xml:"url"`
		Checksum archiveChecksum `xml:"checksum"`
	} `xml:"complete"`
}

// archiveChecksum is the <checksum> element of an archive. repository2-1.xml
// publishes a bare SHA-1 digest; newer manifests add type="sha1" or
// type="sha-256".
type archiveChecksum struct {
	Type  string `xml:"type,attr"`
	Value string `xml:",chardata"`
}

// commandLineToolsArchive is a resolved command-line tools download together
// with the digest Google publishes for it.
type commandLineToolsArchive struct {
	url       string
	algorithm checksum.Algorithm
	checksum  string
}

type revision struct {
	Major int `xml:"major"`
	Minor int `xml:"minor"`
	Micro int `xml:"micro"`
}

type channelRef struct {
	ID string `xml:"ref,attr"`
}

type usesLicense struct {
	Ref string `xml:"ref,attr"`
}

type baseRevision struct {
	Major int `xml:"major"`
}

func NewService(logger *logger.Logger, installDir string) *Service {
	s := &Service{
		logger:     logger,
		downloader: downloader.New(logger),
		fs:         filesystem.New(logger),
		zipper:     archiver.NewZipExtractor(logger),
		installDir: installDir,

		repositoryURL: androidRepositoryURL,
	}
	s.runCommand = s.runSDKManagerCommand
	return s
}

// Install installs one Android SDK package using its sdkmanager package ID.
// It owns command-line tools bootstrapping and license acceptance so callers do
// not need to invoke sdkmanager directly.
func (s *Service) Install(packageID, javaHome string) error {
	packageID = strings.TrimSpace(packageID)
	if err := validatePackageID(packageID); err != nil {
		return err
	}

	sdkRoot := s.SDKRoot()
	if s.alreadyInstalled(sdkRoot, packageID) {
		s.logger.Debug("Android SDK package %s is already installed", packageID)
		return nil
	}
	if err := s.fs.EnsureDir(sdkRoot); err != nil {
		return err
	}
	sdkLock, err := s.lockSDK(sdkRoot)
	if err != nil {
		return err
	}
	defer sdkLock.Release()

	if err := s.ensureCommandLineTools(sdkRoot); err != nil {
		return err
	}

	// Checked again under the lock: another process may have installed the
	// package while we waited.
	installed, err := s.packageInstalled(sdkRoot, packageID)
	if err != nil {
		return err
	}
	if installed {
		s.logger.Debug("Android SDK package %s is already installed", packageID)
		return nil
	}

	s.logger.Info("Accepting Android SDK licenses")
	if err := s.acceptLicenses(sdkRoot, javaHome); err != nil {
		return err
	}
	s.logger.Info("Installing Android SDK package: %s", packageID)
	if err := s.installPackages(sdkRoot, javaHome, []string{packageID}); err != nil {
		return err
	}

	s.logger.Debug("Android SDK package %s is ready in %s", packageID, sdkRoot)
	return nil
}

// Uninstall removes one installed Android SDK package using its sdkmanager
// package ID. The command-line tools are retained because AEM needs them to
// manage every other Android SDK component.
func (s *Service) Uninstall(packageID, javaHome string) error {
	packageID = strings.TrimSpace(packageID)
	if err := validatePackageID(packageID); err != nil {
		return err
	}
	if packageID == "cmdline-tools;latest" {
		return fmt.Errorf("cannot uninstall Android command-line tools; they are required to manage Android SDK packages")
	}

	sdkRoot := s.SDKRoot()
	if !s.fs.Exists(sdkRoot) {
		// Nothing is installed, and locking would create the SDK directory.
		s.logger.Debug("Android SDK package %s is not installed", packageID)
		return nil
	}
	if installed, err := s.packageInstalled(sdkRoot, packageID); err == nil && !installed {
		// Nothing to remove, so no lock (which would need a writable SDK
		// root); see alreadyInstalled.
		s.logger.Debug("Android SDK package %s is not installed", packageID)
		return nil
	}
	sdkLock, err := s.lockSDK(sdkRoot)
	if err != nil {
		return err
	}
	defer sdkLock.Release()

	installed, err := s.packageInstalled(sdkRoot, packageID)
	if err != nil {
		return err
	}
	if !installed {
		s.logger.Debug("Android SDK package %s is not installed", packageID)
		return nil
	}

	if !s.fs.Exists(s.sdkManagerPath(sdkRoot)) {
		return fmt.Errorf("Android command-line tools are not installed in %s", sdkRoot)
	}

	s.logger.Info("Removing Android SDK package: %s", packageID)
	args := []string{"--sdk_root=" + sdkRoot, "--uninstall", packageID}
	output, err := s.runCommand(sdkRoot, javaHome, args...)
	if err != nil {
		return commandError("failed to uninstall Android SDK package", err, output)
	}

	s.logger.Debug("Android SDK package %s was removed from %s", packageID, sdkRoot)
	return nil
}

func (s *Service) Setup(cfg config.AndroidConfig, javaHome string) error {
	requestedPackages := requestedAndroidPackages(cfg)
	if len(requestedPackages) == 0 {
		s.logger.Debug("No Android SDK packages requested in aem.json")
		return nil
	}

	sdkRoot := s.SDKRoot()
	if s.fs.Exists(s.sdkManagerPath(sdkRoot)) && len(s.missingPackages(sdkRoot, requestedPackages)) == 0 {
		// Nothing to write, so no lock: see alreadyInstalled.
		s.logger.Debug("Requested Android SDK packages are already installed")
		return nil
	}
	if err := s.fs.EnsureDir(sdkRoot); err != nil {
		return err
	}
	sdkLock, err := s.lockSDK(sdkRoot)
	if err != nil {
		return err
	}
	defer sdkLock.Release()

	if err := s.ensureCommandLineTools(sdkRoot); err != nil {
		return err
	}

	// Checked again under the lock: another process may have installed some
	// of the packages while we waited.
	missingPackages := s.missingPackages(sdkRoot, requestedPackages)
	if len(missingPackages) == 0 {
		s.logger.Debug("Requested Android SDK packages are already installed")
		return nil
	}

	s.logger.Info("Accepting Android SDK licenses")
	if err := s.acceptLicenses(sdkRoot, javaHome); err != nil {
		return err
	}

	s.logger.Info("Installing %d Android SDK package(s): %s", len(missingPackages), strings.Join(missingPackages, ", "))
	if err := s.installPackages(sdkRoot, javaHome, missingPackages); err != nil {
		return err
	}

	s.logger.Debug("Android SDK packages are ready in %s", sdkRoot)
	return nil
}

// List returns package identifiers from the SDK selected through ANDROID_HOME
// (or ANDROID_SDK_ROOT when ANDROID_HOME is not set).
func (s *Service) List() ([]string, error) {
	return s.ListAt(s.SDKRoot())
}

// ListAt returns Android SDK package identifiers found below sdkRoot. It only
// inspects the local filesystem and never queries the Android repository.
func (s *Service) ListAt(sdkRoot string) ([]string, error) {
	if !s.fs.Exists(sdkRoot) {
		return nil, nil
	}

	var packages []string
	if s.fs.Exists(filepath.Join(sdkRoot, "cmdline-tools", "latest")) {
		packages = append(packages, "cmdline-tools;latest")
	}
	if s.fs.Exists(filepath.Join(sdkRoot, "platform-tools")) {
		packages = append(packages, "platform-tools")
	}

	for _, component := range []struct {
		directory string
		prefix    string
	}{
		{"platforms", "platforms;"},
		{"build-tools", "build-tools;"},
		{"ndk", "ndk;"},
		{"cmake", "cmake;"},
	} {
		entries, err := os.ReadDir(filepath.Join(sdkRoot, component.directory))
		if err != nil {
			if os.IsNotExist(err) {
				continue
			}
			return nil, fmt.Errorf("failed to list Android %s components: %w", component.directory, err)
		}
		for _, entry := range entries {
			if entry.IsDir() {
				packages = append(packages, component.prefix+entry.Name())
			}
		}
	}

	systemImagesRoot := filepath.Join(sdkRoot, "system-images")
	apiLevels, err := os.ReadDir(systemImagesRoot)
	if err != nil && !os.IsNotExist(err) {
		return nil, fmt.Errorf("failed to list Android system images: %w", err)
	}
	for _, apiLevel := range apiLevels {
		if !apiLevel.IsDir() {
			continue
		}
		variants, err := os.ReadDir(filepath.Join(systemImagesRoot, apiLevel.Name()))
		if err != nil {
			return nil, fmt.Errorf("failed to list Android system image variants: %w", err)
		}
		for _, variant := range variants {
			if !variant.IsDir() {
				continue
			}
			architectures, err := os.ReadDir(filepath.Join(systemImagesRoot, apiLevel.Name(), variant.Name()))
			if err != nil {
				return nil, fmt.Errorf("failed to list Android system image architectures: %w", err)
			}
			for _, architecture := range architectures {
				if architecture.IsDir() {
					packages = append(packages, strings.Join([]string{"system-images", apiLevel.Name(), variant.Name(), architecture.Name()}, ";"))
				}
			}
		}
	}

	metadataPackages, err := installedPackageMetadata(sdkRoot)
	if err != nil {
		return nil, err
	}
	packages = append(packages, metadataPackages...)
	packages = uniqueStrings(packages)
	sort.Strings(packages)
	return packages, nil
}

// installedPackageMetadata finds packages which may not have a predictable SDK
// directory layout (for example emulator, sources, and extras). Android writes
// a package.xml manifest containing the canonical sdkmanager package ID for
// every installed package.
func installedPackageMetadata(sdkRoot string) ([]string, error) {
	var packages []string
	if err := scanPackageMetadata(sdkRoot, 4, &packages); err != nil {
		return nil, fmt.Errorf("failed to inspect Android SDK packages: %w", err)
	}
	return packages, nil
}

// scanPackageMetadata descends only through SDK package directories. It does
// not walk package contents (which can include multi-gigabyte system images).
// Android's deepest standard package layout is system-images;api;tag;abi.
func scanPackageMetadata(dir string, depthRemaining int, packages *[]string) error {
	manifestPath := filepath.Join(dir, "package.xml")
	data, err := os.ReadFile(manifestPath)
	if err == nil {
		var manifest struct {
			Path string `xml:"path,attr"`
		}
		if err := xml.Unmarshal(data, &manifest); err != nil {
			return fmt.Errorf("failed to read Android package metadata %s: %w", manifestPath, err)
		}
		if manifest.Path != "" {
			*packages = append(*packages, manifest.Path)
		}
		return nil
	}
	if !os.IsNotExist(err) {
		return err
	}
	if depthRemaining == 0 {
		return nil
	}

	entries, err := os.ReadDir(dir)
	if err != nil {
		return err
	}
	for _, entry := range entries {
		if entry.IsDir() {
			if err := scanPackageMetadata(filepath.Join(dir, entry.Name()), depthRemaining-1, packages); err != nil {
				return err
			}
		}
	}
	return nil
}

func uniqueStrings(values []string) []string {
	seen := make(map[string]struct{}, len(values))
	unique := make([]string, 0, len(values))
	for _, value := range values {
		if _, exists := seen[value]; !exists {
			seen[value] = struct{}{}
			unique = append(unique, value)
		}
	}
	return unique
}

// SDKRoot returns the Android SDK configured for the current shell. The
// managed-directory fallback preserves compatibility for installations created
// before Android SDK discovery was configured by the installer.
func (s *Service) SDKRoot() string {
	if androidHome := strings.TrimSpace(os.Getenv("ANDROID_HOME")); androidHome != "" {
		return filepath.Clean(androidHome)
	}
	if androidSDKRoot := strings.TrimSpace(os.Getenv("ANDROID_SDK_ROOT")); androidSDKRoot != "" {
		return filepath.Clean(androidSDKRoot)
	}
	return filepath.Join(s.installDir, "android", "sdk")
}

// lockSDK takes the lock that serialises every sdkmanager run and
// command-line tools install against sdkRoot. Concurrent sdkmanager runs on
// one SDK can corrupt it. The lock lives in the SDK itself so every aem using
// this SDK sees it, whatever its AEM_HOME.
//
// Lock order: the SDK lock is always taken first, by the public entry points
// (Install, Uninstall, Setup), and ensureCommandLineTools then takes the
// cmdline-tools lock inside it. Nothing takes the SDK lock while holding the
// cmdline-tools lock, so the two never deadlock. Locks are not re-entrant
// (see pkg/lock), so no code path below an entry point may call lockSDK again.
func (s *Service) lockSDK(sdkRoot string) (*lock.Lock, error) {
	path := filepath.Join(sdkRoot, sdkLockName)
	return lock.Acquire(path, func() {
		s.logger.Info("Waiting for another aem process to finish with the Android SDK (lock: %s)", path)
	})
}

// ensureCommandLineTools installs cmdline-tools/latest when sdkmanager is
// missing. Callers hold the SDK lock (see lockSDK); this takes the inner
// cmdline-tools lock, which also excludes older aem releases that only knew
// that lock.
func (s *Service) ensureCommandLineTools(sdkRoot string) error {
	binPath := s.sdkManagerPath(sdkRoot)
	if s.fs.Exists(binPath) {
		s.logger.Debug("Android command-line tools already installed")
		return nil
	}

	// Serialize installs into this SDK: replaceDir moves the existing tree
	// aside before renaming the new one in, which two concurrent runs would
	// interleave. The lock lives next to the target so every aem using this
	// SDK sees it, whatever its AEM_HOME.
	toolsDir := filepath.Join(sdkRoot, "cmdline-tools")
	if err := s.fs.EnsureDir(toolsDir); err != nil {
		return err
	}
	toolsLock, err := lock.Acquire(filepath.Join(toolsDir, cmdlineToolsLockName), func() {
		s.logger.Info("Waiting for another aem process to finish installing Android command-line tools")
	})
	if err != nil {
		return err
	}
	defer toolsLock.Release()

	// Another process may have finished the install while we waited.
	if s.fs.Exists(binPath) {
		s.logger.Debug("Android command-line tools were installed by another process")
		return nil
	}

	// With the lock held no other aem is using a staging directory in this
	// SDK, so any left over was abandoned by a killed run.
	removeStaleStaging(s.logger, toolsDir, cmdlineToolsStagingPrefix, 0, time.Now())

	archive, err := s.resolveCommandLineTools()
	if err != nil {
		return err
	}

	tmpDir, err := s.fs.GetTempDir()
	if err != nil {
		return err
	}
	// $AEM_HOME/tmp may be shared by installs into other SDKs, which this
	// lock does not cover, so only old downloads are swept.
	removeStaleStaging(s.logger, tmpDir, cmdlineToolsDownloadPrefix, staleStagingAge, time.Now())

	// A unique directory per run keeps concurrent aem invocations from
	// deleting each other's download.
	downloadDir, err := os.MkdirTemp(tmpDir, cmdlineToolsDownloadPrefix+"*")
	if err != nil {
		return errors.NewFileSystemError("failed to create temporary download directory", err)
	}
	defer func() { _ = os.RemoveAll(downloadDir) }()

	zipPath := filepath.Join(downloadDir, "commandlinetools.zip")
	if err := s.downloader.Download(archive.url, zipPath); err != nil {
		return err
	}
	if err := checksum.VerifyFile(zipPath, archive.algorithm, archive.checksum); err != nil {
		return errors.NewDownloadError("Android command-line tools archive failed verification", err)
	}

	targetDir := filepath.Join(sdkRoot, "cmdline-tools", "latest")
	if err := s.fs.EnsureDir(filepath.Dir(targetDir)); err != nil {
		return err
	}

	// Extract next to the final location so the last step is a rename on the
	// same filesystem, even when ANDROID_HOME is on another volume than
	// AEM_HOME.
	stagingDir, err := os.MkdirTemp(filepath.Dir(targetDir), cmdlineToolsStagingPrefix+"*")
	if err != nil {
		return errors.NewFileSystemError("failed to create Android command-line tools staging directory", err)
	}
	defer func() { _ = os.RemoveAll(stagingDir) }()

	extractDir := filepath.Join(stagingDir, "extract")
	if err := s.zipper.Extract(zipPath, extractDir); err != nil {
		return err
	}

	sourceDir, err := findCmdlineToolsRoot(extractDir)
	if err != nil {
		return err
	}
	if err := ensureExecutable(filepath.Join(sourceDir, "bin")); err != nil {
		return errors.NewFileSystemError("failed to mark Android command-line tools as executable", err)
	}

	return replaceDir(sourceDir, targetDir, filepath.Join(stagingDir, "previous"))
}

const (
	// sdkLockName is the lock file in the SDK root that serialises
	// sdkmanager runs against that SDK.
	sdkLockName = ".aem-sdk.lock"
	// cmdlineToolsLockName is the lock file below $SDK/cmdline-tools that
	// serializes command-line tools installs.
	cmdlineToolsLockName = ".aem-install.lock"
	// cmdlineToolsStagingPrefix names extraction directories below
	// $SDK/cmdline-tools.
	cmdlineToolsStagingPrefix = ".aem-staging-"
	// cmdlineToolsDownloadPrefix names download directories below
	// $AEM_HOME/tmp.
	cmdlineToolsDownloadPrefix = "android-cmdline-tools-"
	// staleStagingAge is how old an unlocked staging entry must be before a
	// later install removes it as abandoned.
	staleStagingAge = 24 * time.Hour
)

// removeStaleStaging deletes entries of dir whose name starts with prefix and
// that were last modified before now-maxAge (maxAge 0 removes them all).
// Errors are logged and ignored: cleanup must never make an install fail.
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
		if maxAge > 0 {
			info, err := entry.Info()
			if err != nil || !info.ModTime().Before(cutoff) {
				continue
			}
		}
		path := filepath.Join(dir, entry.Name())
		if err := os.RemoveAll(path); err != nil {
			log.Debug("Failed to remove stale staging directory %s: %v", path, err)
			continue
		}
		log.Debug("Removed stale staging directory %s", path)
	}
}

// replaceDir moves sourceDir to targetDir. An existing targetDir is first
// moved to backupDir and restored if the final move fails, so a failed update
// never leaves targetDir missing. The caller removes backupDir.
func replaceDir(sourceDir, targetDir, backupDir string) error {
	hadPrevious := false
	if _, err := os.Lstat(targetDir); err == nil {
		if err := os.Rename(targetDir, backupDir); err != nil {
			return errors.NewFileSystemError("failed to move existing Android command-line tools aside", err)
		}
		hadPrevious = true
	} else if !os.IsNotExist(err) {
		return errors.NewFileSystemError("failed to inspect existing Android command-line tools", err)
	}

	if err := os.Rename(sourceDir, targetDir); err != nil {
		if hadPrevious {
			if restoreErr := os.Rename(backupDir, targetDir); restoreErr != nil {
				return errors.NewFileSystemError(
					fmt.Sprintf("failed to install Android command-line tools and to restore the previous copy from %s (%v)", backupDir, restoreErr), err)
			}
		}
		return errors.NewFileSystemError("failed to install Android command-line tools", err)
	}
	return nil
}

func (s *Service) resolveCommandLineTools() (commandLineToolsArchive, error) {
	repositoryURL := s.repositoryURL
	if repositoryURL == "" {
		repositoryURL = androidRepositoryURL
	}
	base, err := url.Parse(repositoryURL)
	if err != nil {
		return commandLineToolsArchive{}, errors.NewAPIError("invalid Android repository URL", err)
	}

	data, err := s.downloader.GetBytes(repositoryURL, maxRepositoryXMLBytes)
	if err != nil {
		return commandLineToolsArchive{}, errors.NewAPIError("failed to fetch Android repository metadata", err)
	}

	var repository repositoryXML
	if err := xml.Unmarshal(data, &repository); err != nil {
		return commandLineToolsArchive{}, errors.NewAPIError("failed to parse Android repository metadata", err)
	}

	hostOS := s.hostOS
	if hostOS == "" {
		hostOS = mapAndroidHostOS(platform.GetInfo().OS)
	}
	type candidate struct {
		archive  remoteArchive
		revision revision
	}

	var candidates []candidate
	for _, pkg := range repository.Packages {
		if pkg.Path != "cmdline-tools;latest" {
			continue
		}
		for _, archive := range pkg.Archives.Archive {
			if strings.TrimSpace(archive.HostOS.Value) != hostOS {
				continue
			}
			if strings.TrimSpace(archive.Complete.URL) == "" {
				continue
			}
			candidates = append(candidates, candidate{archive: archive, revision: pkg.Revision})
		}
	}

	if len(candidates) == 0 {
		return commandLineToolsArchive{}, errors.NewValidationError("no Android command-line tools archive found for " + hostOS)
	}

	sort.SliceStable(candidates, func(i, j int) bool {
		return compareRevision(candidates[i].revision, candidates[j].revision) > 0
	})

	chosen := candidates[0].archive
	archiveURL, err := resolveArchiveURL(base, chosen.Complete.URL)
	if err != nil {
		return commandLineToolsArchive{}, err
	}
	algorithm, digest, err := parseArchiveChecksum(chosen.Complete.Checksum)
	if err != nil {
		return commandLineToolsArchive{}, errors.NewAPIError(
			"Android repository metadata has no usable checksum for "+chosen.Complete.URL, err)
	}

	return commandLineToolsArchive{url: archiveURL, algorithm: algorithm, checksum: digest}, nil
}

// resolveArchiveURL resolves an archive <url> against the repository manifest
// URL. Google publishes bare file names; absolute URLs are only accepted when
// they stay on the manifest's scheme and host.
func resolveArchiveURL(base *url.URL, ref string) (string, error) {
	parsed, err := url.Parse(strings.TrimSpace(ref))
	if err != nil {
		return "", errors.NewAPIError("invalid Android command-line tools archive URL "+ref, err)
	}
	resolved := base.ResolveReference(parsed)
	if resolved.Scheme != base.Scheme || resolved.Host != base.Host {
		return "", errors.NewValidationError(fmt.Sprintf("Android command-line tools archive URL %q is not hosted on %s", ref, base.Host))
	}
	return resolved.String(), nil
}

// parseArchiveChecksum maps a repository <checksum> element to a
// pkg/checksum algorithm. A missing type attribute means SHA-1, which is what
// repository2-1.xml publishes.
func parseArchiveChecksum(c archiveChecksum) (checksum.Algorithm, string, error) {
	digest := strings.ToLower(strings.TrimSpace(c.Value))
	if digest == "" {
		return "", "", fmt.Errorf("checksum is missing")
	}
	switch strings.ToLower(strings.TrimSpace(c.Type)) {
	case "", "sha1", "sha-1":
		return checksum.SHA1, digest, nil
	case "sha256", "sha-256":
		return checksum.SHA256, digest, nil
	default:
		return "", "", fmt.Errorf("unsupported checksum type %q", c.Type)
	}
}

func (s *Service) acceptLicenses(sdkRoot, javaHome string) error {
	output, err := s.runCommand(sdkRoot, javaHome, "--sdk_root="+sdkRoot, "--licenses")
	if err != nil {
		return commandError("failed to accept Android SDK licenses", err, output)
	}

	return nil
}

func (s *Service) installPackages(sdkRoot, javaHome string, packages []string) error {
	args := []string{"--sdk_root=" + sdkRoot}
	args = append(args, packages...)

	output, err := s.runCommand(sdkRoot, javaHome, args...)
	if err != nil {
		return commandError("failed to install Android SDK packages", err, output)
	}

	return nil
}

func (s *Service) runSDKManagerCommand(sdkRoot, javaHome string, args ...string) ([]byte, error) {
	cmd := s.newSDKManagerCommand(sdkRoot, args...)
	cmd.Env = s.commandEnv(sdkRoot, javaHome)
	if len(args) > 1 && args[1] == "--licenses" {
		cmd.Stdin = strings.NewReader(strings.Repeat("y\n", 32))
		return cmd.CombinedOutput()
	}

	// sdkmanager reports progress as terminal-specific bars. Convert those
	// percentages into AEM's shared progress display rather than mixing two UI
	// formats on the same command line.
	label := "Installing Android SDK packages"
	if len(args) > 1 && args[1] == "--uninstall" {
		label = "Removing Android SDK packages"
	}
	tracker := progress.NewPercent(label)
	output := &sdkManagerOutputWriter{tracker: tracker}
	cmd.Stdout = output
	cmd.Stderr = output
	err := cmd.Run()
	if err == nil {
		tracker.Finish()
	}
	return []byte(output.output.String()), err
}

var sdkManagerProgressPattern = regexp.MustCompile(`\[[^\]\r\n]*\]\s*(\d{1,3})%`)

// sdkManagerOutputWriter captures sdkmanager output for error reporting and
// extracts its percentage updates without echoing its terminal-specific bars.
type sdkManagerOutputWriter struct {
	output  strings.Builder
	pending string
	tracker *progress.Tracker
}

func (w *sdkManagerOutputWriter) Write(p []byte) (int, error) {
	text := string(p)
	_, _ = w.output.WriteString(text)

	updates := w.pending + text
	for _, match := range sdkManagerProgressPattern.FindAllStringSubmatch(updates, -1) {
		percentage, err := strconv.ParseInt(match[1], 10, 64)
		if err == nil {
			w.tracker.Set(percentage)
		}
	}

	const maxPendingOutput = 1024
	if len(updates) > maxPendingOutput {
		updates = updates[len(updates)-maxPendingOutput:]
	}
	w.pending = updates
	return len(p), nil
}

func commandError(operation string, err error, output []byte) error {
	if detail := sdkManagerErrorDetail(string(output)); detail != "" {
		return fmt.Errorf("%s: %w: %s", operation, err, detail)
	}
	return fmt.Errorf("%s: %w", operation, err)
}

func sdkManagerErrorDetail(output string) string {
	var details []string
	seen := make(map[string]struct{})
	for _, line := range strings.FieldsFunc(output, func(r rune) bool { return r == '\r' || r == '\n' }) {
		line = strings.TrimSpace(line)
		if !strings.HasPrefix(line, "Warning:") && !strings.HasPrefix(line, "Error:") {
			continue
		}
		if _, exists := seen[line]; exists {
			continue
		}
		seen[line] = struct{}{}
		details = append(details, line)
	}
	return strings.Join(details, " ")
}

func (s *Service) missingPackages(sdkRoot string, packages []string) []string {
	var missing []string
	for _, pkg := range packages {
		path, known := androidPackagePath(sdkRoot, pkg)
		if !known || !s.fs.Exists(path) {
			missing = append(missing, pkg)
		}
	}
	return missing
}

// alreadyInstalled is the unlocked fast path of Install: it reports whether
// the command-line tools and packageID are both present, so there is nothing
// to do. Skipping the SDK lock then keeps a read-only SDK (a preinstalled
// image owned by another user) usable, since taking the lock creates and
// opens a file in the SDK root. A false result, including a failed read,
// only means the caller must take the lock and check again.
func (s *Service) alreadyInstalled(sdkRoot, packageID string) bool {
	if !s.fs.Exists(s.sdkManagerPath(sdkRoot)) {
		return false
	}
	installed, err := s.packageInstalled(sdkRoot, packageID)
	return err == nil && installed
}

func (s *Service) packageInstalled(sdkRoot, packageID string) (bool, error) {
	if path, known := androidPackagePath(sdkRoot, packageID); known && s.fs.Exists(path) {
		return true, nil
	}

	packages, err := s.ListAt(sdkRoot)
	if err != nil {
		return false, err
	}
	for _, installed := range packages {
		if installed == packageID {
			return true, nil
		}
	}
	return false, nil
}

func validatePackageID(packageID string) error {
	if packageID == "" {
		return fmt.Errorf("Android SDK package identifier cannot be empty")
	}
	if strings.HasPrefix(packageID, "-") || strings.ContainsAny(packageID, "\r\n\t ") {
		return fmt.Errorf("invalid Android SDK package identifier %q", packageID)
	}
	return nil
}

func (s *Service) sdkManagerPath(sdkRoot string) string {
	binary := "sdkmanager"
	if platform.GetInfo().OS == "windows" {
		binary = "sdkmanager.bat"
	}
	return filepath.Join(sdkRoot, "cmdline-tools", "latest", "bin", binary)
}

func (s *Service) newSDKManagerCommand(sdkRoot string, args ...string) *exec.Cmd {
	sdkManager := s.sdkManagerPath(sdkRoot)
	if platform.GetInfo().OS == "windows" {
		cmdArgs := append([]string{"/c", sdkManager}, args...)
		return exec.Command("cmd", cmdArgs...)
	}
	return exec.Command(sdkManager, args...)
}

func (s *Service) commandEnv(sdkRoot, javaHome string) []string {
	env := os.Environ()
	env = append(env, "ANDROID_SDK_ROOT="+sdkRoot)
	env = append(env, "ANDROID_HOME="+sdkRoot)
	if javaHome != "" {
		env = append(env, "JAVA_HOME="+javaHome)
	}
	return env
}

func requestedAndroidPackages(cfg config.AndroidConfig) []string {
	seen := make(map[string]struct{})
	var packages []string

	for _, value := range cfg.Platforms {
		value = strings.TrimSpace(value)
		if value == "" {
			continue
		}
		if strings.Contains(value, ";") {
			packages = appendUnique(packages, seen, value)
			continue
		}
		packages = appendUnique(packages, seen, "platforms;android-"+value)
	}

	for _, value := range cfg.BuildTools {
		value = strings.TrimSpace(value)
		if value == "" {
			continue
		}
		if strings.Contains(value, ";") {
			packages = appendUnique(packages, seen, value)
			continue
		}
		packages = appendUnique(packages, seen, "build-tools;"+value)
	}

	for _, value := range cfg.NDK {
		value = strings.TrimSpace(value)
		if value == "" {
			continue
		}
		if strings.Contains(value, ";") {
			packages = appendUnique(packages, seen, value)
			continue
		}
		packages = appendUnique(packages, seen, "ndk;"+value)
	}

	for _, value := range cfg.CMake {
		value = strings.TrimSpace(value)
		if value == "" {
			continue
		}
		if strings.Contains(value, ";") {
			packages = appendUnique(packages, seen, value)
			continue
		}
		packages = appendUnique(packages, seen, "cmake;"+value)
	}

	for _, image := range cfg.SystemImages {
		if image.Package != "" {
			packages = appendUnique(packages, seen, image.Package)
			continue
		}
		packages = appendUnique(packages, seen, fmt.Sprintf("system-images;android-%d;%s;%s", image.APILevel, image.Variant, image.Architecture))
	}

	packages = appendUnique(packages, seen, "platform-tools")
	return packages
}

// androidPackagePath maps a package identifier to its expected local SDK
// location. Unknown package formats remain installable, but cannot be treated
// as present based on an unrelated filesystem path.
func androidPackagePath(sdkRoot, pkg string) (string, bool) {
	parts := strings.Split(pkg, ";")
	validParts := func(count int) bool {
		if len(parts) != count {
			return false
		}
		for _, part := range parts {
			if part == "" || part == "." || part == ".." || strings.ContainsAny(part, "/\\") {
				return false
			}
		}
		return true
	}

	switch {
	case pkg == "platform-tools":
		return filepath.Join(sdkRoot, "platform-tools"), true
	case validParts(2) && (parts[0] == "platforms" || parts[0] == "build-tools" || parts[0] == "ndk" || parts[0] == "cmake"):
		return filepath.Join(sdkRoot, parts[0], parts[1]), true
	case validParts(4) && parts[0] == "system-images":
		return filepath.Join(sdkRoot, parts[0], parts[1], parts[2], parts[3]), true
	default:
		return "", false
	}
}

func appendUnique(values []string, seen map[string]struct{}, value string) []string {
	if _, exists := seen[value]; exists {
		return values
	}
	seen[value] = struct{}{}
	return append(values, value)
}

func compareRevision(a, b revision) int {
	if a.Major != b.Major {
		return a.Major - b.Major
	}
	if a.Minor != b.Minor {
		return a.Minor - b.Minor
	}
	return a.Micro - b.Micro
}

func mapAndroidHostOS(goos string) string {
	switch goos {
	case "darwin":
		return "macosx"
	case "windows":
		return "windows"
	default:
		return "linux"
	}
}

func findCmdlineToolsRoot(base string) (string, error) {
	candidates := []string{
		filepath.Join(base, "cmdline-tools"),
		filepath.Join(base, "cmdline-tools", "cmdline-tools"),
	}

	for _, candidate := range candidates {
		if _, err := os.Stat(filepath.Join(candidate, "bin")); err == nil {
			return candidate, nil
		}
	}

	return "", errors.NewExtractionError("android command-line tools archive layout was not recognized", nil)
}

func ensureExecutable(binDir string) error {
	entries, err := os.ReadDir(binDir)
	if err != nil {
		return err
	}

	for _, entry := range entries {
		if entry.IsDir() {
			continue
		}
		if strings.HasSuffix(entry.Name(), ".bat") {
			continue
		}
		if err := os.Chmod(filepath.Join(binDir, entry.Name()), 0755); err != nil {
			return err
		}
	}

	return nil
}
