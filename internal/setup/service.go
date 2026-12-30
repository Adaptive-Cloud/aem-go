package setup

import (
	"aem/internal/android"
	"aem/internal/config"
	"aem/internal/java"
	"aem/internal/node"
	"aem/pkg/logger"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
)

type Service struct {
	logger  *logger.Logger
	node    *node.Service
	java    *java.Service
	android *android.Service
}

func NewService(logger *logger.Logger, installDir string) *Service {
	return &Service{
		logger:  logger,
		node:    node.NewService(logger, installDir),
		java:    java.NewService(logger, installDir),
		android: android.NewService(logger, installDir),
	}
}

func (s *Service) Setup() error {
	s.logger.Info("Starting environment setup")

	configPath, err := config.FindProjectConfig("")
	if err != nil {
		return err
	}
	s.logger.Debug("Using project config: %s", configPath)

	projectConfig, err := config.LoadProjectConfig(configPath)
	if err != nil {
		return err
	}
	for _, warning := range projectConfig.MigrationWarnings() {
		s.logger.Info("Configuration migration: %s", warning)
	}

	projectDir := filepath.Dir(configPath)
	if err := runHooks(projectConfig.Hooks.PreSetup, projectDir, "preSetup", os.Environ()); err != nil {
		return err
	}

	runtimes, err := s.setupCoreRuntimes(projectConfig)
	if err != nil {
		return err
	}

	androidHome, err := s.setupAndroid(projectConfig.Android, runtimes.javaHome)
	if err != nil {
		return err
	}

	// postSetup hooks see the toolchain this run activated even when the
	// caller's shell integration is not loaded (CI, first run).
	env := hookEnvironment(os.Environ(), runtimes, androidHome, runtime.GOOS == "windows")
	if err := runHooks(projectConfig.Hooks.PostSetup, projectDir, "postSetup", env); err != nil {
		return err
	}

	s.logger.Info("Environment setup completed successfully")
	return nil
}

// activeRuntimes describes what setupCoreRuntimes activated. Empty fields
// mean the runtime was not configured.
type activeRuntimes struct {
	nodeBin  string
	javaHome string
}

func (s *Service) setupCoreRuntimes(projectConfig *config.ProjectConfig) (activeRuntimes, error) {
	var wg sync.WaitGroup

	nodeErrCh := make(chan error, 1)
	javaErrCh := make(chan error, 1)
	nodeBinCh := make(chan string, 1)
	javaHomeCh := make(chan string, 1)

	if projectConfig.Runtime.Node != "" {
		wg.Add(1)
		go func(version string) {
			defer wg.Done()
			nodeBin, err := s.setupNode(version)
			if err != nil {
				nodeErrCh <- err
				return
			}
			nodeBinCh <- nodeBin
			nodeErrCh <- nil
		}(projectConfig.Runtime.Node)
	} else {
		s.logger.Debug("No Node.js version specified in config")
	}

	if projectConfig.Runtime.Java != "" {
		wg.Add(1)
		go func(version string) {
			defer wg.Done()
			javaHome, err := s.setupJava(version)
			if err != nil {
				javaErrCh <- err
				return
			}
			javaHomeCh <- javaHome
			javaErrCh <- nil
		}(projectConfig.Runtime.Java)
	} else {
		s.logger.Debug("No JDK version specified in config")
	}

	wg.Wait()
	close(nodeErrCh)
	close(javaErrCh)
	close(nodeBinCh)
	close(javaHomeCh)

	for err := range nodeErrCh {
		if err != nil {
			return activeRuntimes{}, err
		}
	}

	for err := range javaErrCh {
		if err != nil {
			return activeRuntimes{}, err
		}
	}

	var active activeRuntimes
	for nodeBin := range nodeBinCh {
		active.nodeBin = nodeBin
	}
	for javaHome := range javaHomeCh {
		active.javaHome = javaHome
	}
	return active, nil
}

// setupNode installs and activates version and returns the directory that
// holds the node executable behind the active link.
func (s *Service) setupNode(version string) (string, error) {
	s.logger.Debug("Setting up Node.js version: %s", version)

	// Normalize version format
	if !strings.HasPrefix(version, "v") {
		version = "v" + version
	}

	symlinkPath, err := resolveSymlinkPath("AEM_NODE_SYMLINK", "current", "node")
	if err != nil {
		return "", err
	}

	// Install and link under one hold of the Node.js lock, so another
	// process cannot uninstall the version between the two steps.
	installed, err := s.node.InstallAndUse(version, symlinkPath)
	if err != nil {
		return "", fmt.Errorf("failed to install and activate Node.js %s: %w", version, err)
	}
	s.logger.Debug("Activated Node.js %s", installed)

	return nodeBinDir(symlinkPath, runtime.GOOS), nil
}

// nodeBinDir returns the directory containing the node executable. Official
// Windows archives place node.exe at the root; the others use bin/.
func nodeBinDir(runtimePath, goos string) string {
	if goos == "windows" {
		return runtimePath
	}
	return filepath.Join(runtimePath, "bin")
}

func (s *Service) setupJava(version string) (string, error) {
	s.logger.Debug("Setting up JDK version: %s", version)

	symlinkPath, err := resolveSymlinkPath("AEM_JAVA_SYMLINK", "current", "java")
	if err != nil {
		return "", err
	}

	// Install and link under one hold of the Java lock, so another process
	// cannot uninstall the JDK between the two steps.
	installed, err := s.java.InstallAndUse(version, symlinkPath)
	if err != nil {
		return "", fmt.Errorf("failed to install and activate JDK %s: %w", version, err)
	}
	s.logger.Debug("Activated JDK %s", installed)

	javaHome, err := resolveJavaHome(symlinkPath)
	if err != nil {
		return "", err
	}
	return javaHome, nil
}

// resolveJavaHome finds the directory expected by Java tooling. macOS JDK
// bundles place it below Contents/Home, while Linux and Windows JDK archives
// normally expose bin directly from the installation root.
func resolveJavaHome(runtimePath string) (string, error) {
	runtimePath = filepath.Clean(runtimePath)
	candidates := []string{
		filepath.Join(runtimePath, "Contents", "Home"),
		runtimePath,
	}
	for _, candidate := range candidates {
		if info, err := os.Stat(filepath.Join(candidate, "bin", javaExecutableName())); err == nil && !info.IsDir() {
			return candidate, nil
		}
	}
	return "", fmt.Errorf("active JDK at %s does not contain %s", runtimePath, filepath.Join("bin", javaExecutableName()))
}

func javaExecutableName() string {
	if runtime.GOOS == "windows" {
		return "java.exe"
	}
	return "java"
}

// setupAndroid installs the configured Android packages and returns the SDK
// root it used, or "" when the project configures no Android packages.
func (s *Service) setupAndroid(cfg config.AndroidConfig, javaHome string) (string, error) {
	if len(cfg.Platforms) == 0 && len(cfg.NDK) == 0 && len(cfg.BuildTools) == 0 && len(cfg.CMake) == 0 && len(cfg.SystemImages) == 0 {
		s.logger.Debug("No Android SDK configuration specified in config")
		return "", nil
	}

	s.logger.Debug("Setting up Android SDK packages")
	if err := s.android.Setup(cfg, javaHome); err != nil {
		return "", err
	}

	// Hooks run in the project directory, so a relative ANDROID_HOME is
	// resolved against the working directory setup used.
	sdkRoot, err := filepath.Abs(s.android.SDKRoot())
	if err != nil {
		return "", fmt.Errorf("failed to resolve the Android SDK path: %w", err)
	}
	return sdkRoot, nil
}

// hookEnvironment returns base with the activated runtimes applied: the Node
// and Java bin directories go first on PATH, JAVA_HOME points at the active
// JDK, and ANDROID_HOME/ANDROID_SDK_ROOT name the SDK setup used. Values for
// runtimes that were not configured are left as inherited. Windows variable
// names are case-insensitive (the PATH variable is usually spelled "Path").
func hookEnvironment(base []string, runtimes activeRuntimes, androidHome string, windows bool) []string {
	var prepend []string
	if runtimes.nodeBin != "" {
		prepend = append(prepend, runtimes.nodeBin)
	}
	vars := map[string]string{}
	if runtimes.javaHome != "" {
		prepend = append(prepend, filepath.Join(runtimes.javaHome, "bin"))
		vars["JAVA_HOME"] = runtimes.javaHome
	}
	if androidHome != "" {
		vars["ANDROID_HOME"] = androidHome
		vars["ANDROID_SDK_ROOT"] = androidHome
	}

	sameName := func(a, b string) bool {
		if windows {
			return strings.EqualFold(a, b)
		}
		return a == b
	}
	listSeparator := ":"
	if windows {
		listSeparator = ";"
	}

	env := make([]string, 0, len(base)+len(vars)+1)
	pathName, pathValue, pathSeen := "PATH", "", false
	for _, entry := range base {
		name, value, _ := strings.Cut(entry, "=")
		if sameName(name, "PATH") {
			if !pathSeen {
				pathName, pathValue, pathSeen = name, value, true
			}
			continue
		}
		overridden := false
		for key := range vars {
			if sameName(name, key) {
				overridden = true
				break
			}
		}
		if !overridden {
			env = append(env, entry)
		}
	}

	if len(prepend) > 0 {
		parts := append([]string(nil), prepend...)
		if pathValue != "" {
			parts = append(parts, pathValue)
		}
		pathValue, pathSeen = strings.Join(parts, listSeparator), true
	}
	if pathSeen {
		env = append(env, pathName+"="+pathValue)
	}
	for _, key := range []string{"JAVA_HOME", "ANDROID_HOME", "ANDROID_SDK_ROOT"} {
		if value, ok := vars[key]; ok {
			env = append(env, key+"="+value)
		}
	}
	return env
}

// resolveSymlinkPath returns the absolute path of the runtime link named by
// envName, or <AEM_HOME>/<defaults...> when it is unset. The result is made
// absolute against the working directory, where the link is created, because
// hooks run in the project directory and receive paths below it in PATH and
// JAVA_HOME.
func resolveSymlinkPath(envName string, defaults ...string) (string, error) {
	path := strings.TrimSpace(getEnv(envName))
	if path == "" {
		aemHome := strings.TrimSpace(getEnv("AEM_HOME"))
		if aemHome == "" {
			homeDir, err := os.UserHomeDir()
			if err != nil {
				return "", fmt.Errorf("%s and AEM_HOME are not configured", envName)
			}
			aemHome = filepath.Join(homeDir, ".aem")
		}
		path = filepath.Join(append([]string{aemHome}, defaults...)...)
	}

	absolute, err := filepath.Abs(path)
	if err != nil {
		return "", fmt.Errorf("failed to resolve %s path %s: %w", envName, path, err)
	}
	return absolute, nil
}

var getEnv = func(key string) string {
	return os.Getenv(key)
}

// runHooks runs each hook through the platform shell in dir with env as its
// environment and stops at the first failure.
func runHooks(hooks config.StringList, dir, phase string, env []string) error {
	for _, hook := range hooks {
		cmd := hookCommand(hook)
		cmd.Dir = dir
		cmd.Env = env
		cmd.Stdout = os.Stdout
		cmd.Stderr = os.Stderr
		cmd.Stdin = os.Stdin
		if err := cmd.Run(); err != nil {
			return fmt.Errorf("%s hook %q failed: %w", phase, hook, err)
		}
	}
	return nil
}
