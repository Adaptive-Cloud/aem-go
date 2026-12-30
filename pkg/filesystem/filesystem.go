package filesystem

import (
	"aem/pkg/errors"
	"aem/pkg/logger"
	"aem/pkg/state"
	"aem/pkg/version"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
)

type FileSystem struct {
	logger     *logger.Logger
	versionMgr *version.Manager
}

func New(logger *logger.Logger) *FileSystem {
	aemHome := resolveAEMHome()
	var configPath string
	if aemHome != "" {
		configPath = filepath.Join(aemHome, "versions.json")
	}

	return &FileSystem{
		logger:     logger,
		versionMgr: version.NewManager(logger, configPath),
	}
}

func (fs *FileSystem) EnsureDir(path string) error {
	fs.logger.Debug("Creating directory: %s", path)
	if err := os.MkdirAll(path, 0755); err != nil {
		return errors.NewFileSystemError("failed to create directory", err)
	}
	return nil
}

func (fs *FileSystem) Exists(path string) bool {
	_, err := os.Stat(path)
	return err == nil
}

func (fs *FileSystem) RemoveAll(path string) error {
	fs.logger.Debug("Removing directory: %s", path)
	if err := os.RemoveAll(path); err != nil {
		return errors.NewFileSystemError("failed to remove directory", err)
	}
	return nil
}

func (fs *FileSystem) Move(src, dst string) error {
	fs.logger.Debug("Moving %s to %s", src, dst)
	if err := os.Rename(src, dst); err != nil {
		return errors.NewFileSystemError("failed to move file/directory", err)
	}
	return nil
}

// CreateSymlink points link at target, replacing an existing link without a
// window in which link is missing. On POSIX systems the new link is created at
// a temporary sibling name and renamed over the old one, which is atomic. On
// Windows the replacement is created before the old link is removed and the
// previous target is restored if the swap fails, so a failed switch never
// leaves the path without a link.
func (fs *FileSystem) CreateSymlink(link, target string) error {
	fs.logger.Debug("Creating symlink: %s -> %s", link, target)

	if err := os.MkdirAll(filepath.Dir(link), 0755); err != nil {
		return errors.NewFileSystemError("failed to create symlink parent directory", err)
	}

	// Replace an existing link, but never remove a regular file or directory at
	// the configured link path. A custom AEM_*_SYMLINK path may point anywhere
	// on disk, so treating every existing path as replaceable would be unsafe.
	existing := false
	if info, err := os.Lstat(link); err == nil {
		if !isReplaceableLink(link, info) {
			return errors.NewFileSystemError("refusing to replace non-symlink path", nil)
		}
		existing = true
	} else if !os.IsNotExist(err) {
		return errors.NewFileSystemError("failed to inspect existing symlink path", err)
	}

	// Get absolute path for target
	absTarget, err := filepath.Abs(target)
	if err != nil {
		return errors.NewFileSystemError("failed to get absolute path", err)
	}

	if err := replaceLink(link, absTarget, existing); err != nil {
		return errors.NewFileSystemError("failed to create symlink", err)
	}

	return nil
}

var tempLinkCounter atomic.Uint64

// tempLinkName returns a sibling path of link that is unique to this process
// and call, used to stage a replacement link before swapping it in.
func tempLinkName(link string) string {
	return fmt.Sprintf("%s.aem-tmp-%d-%d", link, os.Getpid(), tempLinkCounter.Add(1))
}

// SafeJoin joins elem onto root and returns the cleaned result. It returns an
// error when any element is absolute, or when the result is not strictly
// inside root (for example because of ".." components, or because the result
// is root itself). It is a lexical check and does not resolve symlinks.
func SafeJoin(root string, elem ...string) (string, error) {
	if strings.TrimSpace(root) == "" {
		return "", errors.NewValidationError("path root must not be empty")
	}
	cleanRoot := filepath.Clean(root)
	for _, e := range elem {
		if filepath.IsAbs(e) || filepath.VolumeName(e) != "" || strings.HasPrefix(e, "/") || strings.HasPrefix(e, `\`) {
			return "", errors.NewValidationError(fmt.Sprintf("path element %q must be relative", e))
		}
	}

	joined := filepath.Join(append([]string{cleanRoot}, elem...)...)
	rel, err := filepath.Rel(cleanRoot, joined)
	if err != nil || rel == "." || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) || filepath.IsAbs(rel) {
		return "", errors.NewValidationError(fmt.Sprintf("path %q is not inside %q", filepath.Join(elem...), cleanRoot))
	}
	return joined, nil
}

func (fs *FileSystem) extractModuleVersion(target string) (string, string) {
	// Normalize path separators
	normalizedPath := filepath.ToSlash(target)
	pathParts := strings.Split(normalizedPath, "/")

	// Look for module and version in path
	for i, part := range pathParts {
		if (part == "node" || part == "java") && i+1 < len(pathParts) {
			module := part
			version := pathParts[i+1]
			// Clean version string (remove 'v' prefix if present)
			if strings.HasPrefix(version, "v") {
				version = strings.TrimPrefix(version, "v")
			}
			return module, version
		}
	}
	return "", ""
}

func (fs *FileSystem) updateVersionManager(module, version string) error {
	switch module {
	case "node":
		return fs.versionMgr.SetNodeVersion(version)
	case "java":
		return fs.versionMgr.SetJavaVersion(version)
	default:
		fs.logger.Debug("Unknown module type: %s", module)
		return nil
	}
}

func (fs *FileSystem) ListDir(path string) ([]os.DirEntry, error) {
	fs.logger.Debug("Listing directory: %s", path)
	entries, err := os.ReadDir(path)
	if err != nil {
		return nil, errors.NewFileSystemError("failed to read directory", err)
	}
	return entries, nil
}

// GetAEMHome returns the AEM_HOME directory, creating it if necessary
func (fs *FileSystem) GetAEMHome() (string, error) {
	aemHome := resolveAEMHome()
	if aemHome == "" {
		return "", errors.NewValidationError("unable to determine AEM home directory")
	}

	if err := fs.EnsureDir(aemHome); err != nil {
		return "", err
	}

	return aemHome, nil
}

// GetTempDir returns the temporary directory within AEM_HOME
func (fs *FileSystem) GetTempDir() (string, error) {
	aemHome, err := fs.GetAEMHome()
	if err != nil {
		return "", err
	}

	tmpDir := filepath.Join(aemHome, "tmp")
	if err := fs.EnsureDir(tmpDir); err != nil {
		return "", err
	}

	return tmpDir, nil
}

// GetInstallDir returns the installation directory within AEM_HOME
func (fs *FileSystem) GetInstallDir() (string, error) {
	aemHome, err := fs.GetAEMHome()
	if err != nil {
		return "", err
	}

	installDir := filepath.Join(aemHome, "sys_installed")
	if err := fs.EnsureDir(installDir); err != nil {
		return "", err
	}

	return installDir, nil
}

func (fs *FileSystem) GetCurrentRoot() (string, error) {
	aemHome, err := fs.GetAEMHome()
	if err != nil {
		return "", err
	}

	currentRoot := filepath.Join(aemHome, "current")
	if err := fs.EnsureDir(currentRoot); err != nil {
		return "", err
	}

	return currentRoot, nil
}

func (fs *FileSystem) GetState() (*state.State, error) {
	currentRoot, err := fs.GetCurrentRoot()
	if err != nil {
		return nil, err
	}

	return state.New(state.NewOSReader(), currentRoot), nil
}

// GetVersionManager returns the version manager instance
func (fs *FileSystem) GetVersionManager() *version.Manager {
	return fs.versionMgr
}

func resolveAEMHome() string {
	if value := strings.TrimSpace(os.Getenv("AEM_HOME")); value != "" {
		return value
	}

	homeDir, err := os.UserHomeDir()
	if err != nil {
		return ""
	}

	return filepath.Join(homeDir, ".aem")
}
