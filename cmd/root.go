package cmd

import (
	"aem/assets"
	javaext "aem/extensions/java"
	nodeext "aem/extensions/node"
	androidsvc "aem/internal/android"
	javasvc "aem/internal/java"
	"aem/internal/manager"
	nodesvc "aem/internal/node"
	"aem/internal/setup"
	"aem/pkg/errors"
	"aem/pkg/filesystem"
	"aem/pkg/logger"
	"aem/pkg/process"
	"context"
	stderrors "errors"
	"fmt"
	"io"
	"os"
	"os/signal"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"syscall"

	"github.com/spf13/cobra"
)

var (
	debug bool
	log   *logger.Logger
	fs    *filesystem.FileSystem
)

var extensionMgr = manager.NewExtensionManager()

var rootCmd = &cobra.Command{
	Use: "aem",
	// Errors are reported once, by Execute, on stderr. Usage is not printed
	// for runtime failures such as a missing version or a network error.
	SilenceUsage:  true,
	SilenceErrors: true,
	PersistentPreRun: func(cmd *cobra.Command, args []string) {
		log = logger.New(debug)
		fs = filesystem.New(log)

		if debug {
			log.Debug("AEM verbose mode enabled")
			log.Debug("Operating System: %s", runtime.GOOS)
			log.Debug("Architecture: %s", runtime.GOARCH)
		}
	},
	Run: func(cmd *cobra.Command, args []string) {
		fmt.Print(assets.Banner)
		cmd.Help()
	},
}

var availableCmd = &cobra.Command{
	Use:   "available [module] [version-prefix]",
	Short: "List remotely available versions",
	Args:  cobra.RangeArgs(1, 2),
	RunE: func(cmd *cobra.Command, args []string) error {
		module := args[0]
		var version *string

		if len(args) == 2 {
			version = &args[1]
		}

		extension, exists := extensionMgr.GetExtension(module)
		if !exists {
			if module == "android" {
				return fmt.Errorf("available does not support android; run sdkmanager --list to see Android SDK packages")
			}
			return fmt.Errorf("%s module does not exist", module)
		}

		versions, err := extension.ListVersions(version)
		if err != nil {
			return err
		}

		return printAvailableVersions(cmd.OutOrStdout(), cmd.ErrOrStderr(), module, version, versions)
	},
}

// maxAvailableVersions is how many remote versions `available` prints. The
// extensions return every match, so the truncation note reports the real
// total.
const maxAvailableVersions = 10

// printAvailableVersions writes up to maxAvailableVersions versions to out,
// one per line. When more matched, a note naming the total goes to errOut so
// that the version list on stdout stays machine-readable. No match is an
// error so that scripts get a non-zero exit status.
func printAvailableVersions(out, errOut io.Writer, module string, prefix *string, versions []string) error {
	if len(versions) == 0 {
		if prefix != nil && strings.TrimSpace(*prefix) != "" {
			return errors.NewValidationError(fmt.Sprintf("no %s versions available matching %s", module, strings.TrimSpace(*prefix)))
		}
		return errors.NewValidationError(fmt.Sprintf("no %s versions available for this platform", module))
	}

	shown := versions
	if len(shown) > maxAvailableVersions {
		shown = shown[:maxAvailableVersions]
	}
	for _, v := range shown {
		fmt.Fprintln(out, v)
	}
	if len(shown) < len(versions) {
		fmt.Fprintf(errOut, "(showing %d of %d; pass a version prefix to narrow)\n", len(shown), len(versions))
	}
	return nil
}

var listCmd = &cobra.Command{
	Use:   "list [module]",
	Short: "List installed runtime versions or Android components",
	Args:  cobra.ExactArgs(1),
	RunE: func(cmd *cobra.Command, args []string) error {
		installDir, err := fs.GetInstallDir()
		if err != nil {
			return err
		}

		var versions []string
		switch args[0] {
		case "node":
			versions, err = nodesvc.NewService(log, installDir).List()
		case "java":
			versions, err = javasvc.NewService(log, installDir).List()
		case "android":
			versions, err = androidsvc.NewService(log, installDir).List()
		default:
			return fmt.Errorf("%s module does not exist", args[0])
		}
		if err != nil {
			return err
		}
		if len(versions) == 0 {
			if args[0] == "android" {
				fmt.Println("No Android components installed")
				return nil
			}
			fmt.Printf("No %s versions installed\n", args[0])
			return nil
		}
		for _, version := range versions {
			fmt.Println(version)
		}
		return nil
	},
}

var installCmd = &cobra.Command{
	Use:   "install [module] [version]",
	Short: "Install a Node or Java version, or an Android SDK package",
	Args:  cobra.ExactArgs(2),
	RunE: func(cmd *cobra.Command, args []string) error {
		module := args[0]
		version := args[1]

		installDir, err := fs.GetInstallDir()
		if err != nil {
			return err
		}

		switch module {
		case "node":
			service := nodesvc.NewService(log, installDir)
			installedVersion, err := service.Install(version)
			if err != nil {
				return err
			}
			fmt.Printf("Installed node %s\n", installedVersion)
			return nil
		case "java":
			service := javasvc.NewService(log, installDir)
			installedVersion, err := service.Install(version)
			if err != nil {
				return err
			}
			fmt.Printf("Installed java %s\n", strings.TrimPrefix(installedVersion, "v"))
			return nil
		case "android":
			service := androidsvc.NewService(log, installDir)
			if err := service.Install(version, os.Getenv("JAVA_HOME")); err != nil {
				return err
			}
			fmt.Printf("Installed Android SDK package %s\n", version)
			return nil
		default:
			return fmt.Errorf("%s module does not exist", module)
		}
	},
}

var useCmd = &cobra.Command{
	Use:     "use [module] [version]",
	Aliases: []string{"set"},
	Short:   "Switch the active Java or Node version",
	Args:    cobra.ExactArgs(2),
	RunE: func(cmd *cobra.Command, args []string) error {
		module := args[0]
		version := args[1]

		installDir, err := fs.GetInstallDir()
		if err != nil {
			return err
		}

		switch module {
		case "node":
			service := nodesvc.NewService(log, installDir)
			symlinkPath, err := resolveRuntimeSymlinkPath("AEM_NODE_SYMLINK", "node")
			if err != nil {
				return err
			}
			resolved, err := service.ResolveInstalled(version)
			if err != nil {
				return err
			}
			if err := service.Use(resolved, symlinkPath); err != nil {
				return err
			}
			fmt.Printf("Using node %s\n", strings.TrimPrefix(resolved, "v"))
			return nil
		case "java":
			service := javasvc.NewService(log, installDir)
			symlinkPath, err := resolveRuntimeSymlinkPath("AEM_JAVA_SYMLINK", "java")
			if err != nil {
				return err
			}
			resolved, err := service.ResolveInstalled(version)
			if err != nil {
				return err
			}
			if err := service.Use(resolved, symlinkPath); err != nil {
				return err
			}
			fmt.Printf("Using java %s\n", strings.TrimPrefix(resolved, "v"))
			return nil
		default:
			return fmt.Errorf("%s module does not exist", module)
		}
	},
}

var uninstallCmd = &cobra.Command{
	Use:   "uninstall [module] [version]",
	Short: "Remove an installed runtime or Android SDK package",
	Args:  cobra.ExactArgs(2),
	RunE: func(cmd *cobra.Command, args []string) error {
		installDir, err := fs.GetInstallDir()
		if err != nil {
			return err
		}

		// Runtimes resolve the argument against installed versions first, so
		// the message names what was actually removed ("20" -> 20.19.4).
		// Unlike `use`, a prefix must match exactly one installed version:
		// ResolveUninstall lists the candidates instead of picking the
		// newest, and fails when nothing installed matches.
		resolved := args[1]
		switch args[0] {
		case "node":
			service := nodesvc.NewService(log, installDir)
			if resolved, err = service.ResolveUninstall(args[1]); err != nil {
				return err
			}
			err = service.Uninstall(resolved)
		case "java":
			service := javasvc.NewService(log, installDir)
			if resolved, err = service.ResolveUninstall(args[1]); err != nil {
				return err
			}
			err = service.Uninstall(resolved)
		case "android":
			err = androidsvc.NewService(log, installDir).Uninstall(args[1], os.Getenv("JAVA_HOME"))
		default:
			return fmt.Errorf("%s module does not exist", args[0])
		}
		if err != nil {
			return err
		}
		if args[0] == "android" {
			fmt.Printf("Uninstalled Android SDK package %s\n", args[1])
			return nil
		}
		fmt.Printf("Uninstalled %s %s\n", args[0], strings.TrimPrefix(resolved, "v"))
		return nil
	},
}

var currentCmd = &cobra.Command{
	Use:   "current",
	Short: "Show the current active runtimes",
	RunE: func(cmd *cobra.Command, args []string) error {
		current, err := currentRuntimes()
		if err != nil {
			return err
		}

		printCurrent("node", current.nodeVersion)
		printCurrent("java", current.javaVersion)

		return nil
	},
}

var doctorCmd = &cobra.Command{
	Use:   "doctor",
	Short: "Show local AEM state and health checks",
	RunE: func(cmd *cobra.Command, args []string) error {
		aemHome, err := fs.GetAEMHome()
		if err != nil {
			return err
		}
		installDir, err := fs.GetInstallDir()
		if err != nil {
			return err
		}
		currentRoot, err := fs.GetCurrentRoot()
		if err != nil {
			return err
		}
		current, err := currentRuntimes()
		if err != nil {
			return err
		}
		fmt.Printf("AEM home: %s\n", aemHome)
		fmt.Printf("Install dir: %s\n", installDir)
		fmt.Printf("Current links: %s\n", currentRoot)
		fmt.Printf("Node installed: %d\n", countInstalledDirs(filepath.Join(installDir, "node")))
		fmt.Printf("Java installed: %d\n", countInstalledDirs(filepath.Join(installDir, "java")))
		printDoctorRuntime("node", current.nodeVersion, current.nodeLink)
		printDoctorRuntime("java", current.javaVersion, current.javaLink)
		androidService := androidsvc.NewService(log, installDir)
		components, err := androidService.List()
		if err != nil {
			return err
		}
		fmt.Printf("Android SDK: %s\n", androidService.SDKRoot())
		fmt.Printf("Android components installed: %d\n", len(components))
		for _, component := range components {
			fmt.Printf("  %s\n", component)
		}
		if legacyVersionsExists(aemHome) {
			fmt.Printf("versions.json: present (%s)\n", filepath.Join(aemHome, "versions.json"))
		} else {
			fmt.Println("versions.json: absent")
		}

		return nil
	},
}

// Exit codes returned by Execute.
const (
	exitOK          = 0
	exitFailure     = 1
	exitUsage       = 2
	exitInvalid     = 3 // invalid, unknown, ambiguous or uninstalled version
	exitNetwork     = 4 // download or remote metadata failure; may be transient
	exitInterrupted = 130
)

var registerOnce sync.Once

// registerCommands wires extensions, flags and subcommands into rootCmd. It
// is idempotent so tests can drive rootCmd directly.
func registerCommands() {
	registerOnce.Do(func() {
		extensionMgr.RegisterExtension("node", nodeext.NewNodeExtension())
		extensionMgr.RegisterExtension("java", javaext.NewJavaExtension())

		rootCmd.PersistentFlags().BoolVarP(&debug, "debug", "d", false, "enable verbose mode")

		rootCmd.AddCommand(newInitCmd())
		rootCmd.AddCommand(newVersionCmd())
		rootCmd.AddCommand(newSetupCmd())
		rootCmd.AddCommand(availableCmd)
		rootCmd.AddCommand(listCmd)
		rootCmd.AddCommand(installCmd)
		rootCmd.AddCommand(useCmd)
		rootCmd.AddCommand(uninstallCmd)
		rootCmd.AddCommand(currentCmd)
		rootCmd.AddCommand(doctorCmd)
		rootCmd.AddCommand(newUpdateCmd())

		markUsageErrors(rootCmd)
	})
}

func Execute() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	process.SetContext(ctx)
	registerCommands()

	code := runCommand(ctx, rootCmd, os.Stderr)
	stop()
	if code != exitOK {
		os.Exit(code)
	}
}

// runCommand executes root and reports a failure once, as a single
// "aem: <message>" line on stderr, and returns the process exit code.
// Argument and flag mistakes add a pointer to --help and exit with 2; an
// interrupted command exits with 130; validation errors (an invalid,
// unknown, ambiguous or uninstalled version) exit with 3; download and
// remote API errors exit with 4; every other failure exits with 1.
func runCommand(ctx context.Context, root *cobra.Command, stderr io.Writer) int {
	executed, err := root.ExecuteContextC(ctx)
	if err == nil {
		return exitOK
	}

	fmt.Fprintf(stderr, "aem: %v\n", err)
	var usage *usageError
	switch {
	case stderrors.As(err, &usage) || strings.HasPrefix(err.Error(), "unknown command "):
		if executed == nil {
			executed = root
		}
		fmt.Fprintf(stderr, "Run '%s --help' for usage.\n", executed.CommandPath())
		return exitUsage
	// A cancelled download surfaces as a DOWNLOAD_ERROR, and a killed child
	// process as "signal: killed", so cancellation is checked before the
	// error kinds and also inferred from the cancelled context.
	case isCancellation(err) || ctx.Err() != nil:
		return exitInterrupted
	}
	switch aemErrorType(err) {
	case "VALIDATION_ERROR":
		return exitInvalid
	case "DOWNLOAD_ERROR", "API_ERROR":
		return exitNetwork
	default:
		return exitFailure
	}
}

// isCancellation reports whether err is, or wraps, context.Canceled. It also
// follows AEMError causes, which do not implement Unwrap.
func isCancellation(err error) bool {
	for err != nil {
		if stderrors.Is(err, context.Canceled) {
			return true
		}
		var aemErr *errors.AEMError
		if !stderrors.As(err, &aemErr) {
			return false
		}
		err = aemErr.Cause
	}
	return false
}

// aemErrorType returns the Type of the outermost AEMError in err's chain, or
// "" when there is none.
func aemErrorType(err error) string {
	var aemErr *errors.AEMError
	if stderrors.As(err, &aemErr) {
		return aemErr.Type
	}
	return ""
}

// usageError marks a command-line mistake (wrong argument count, unknown
// flag) as opposed to a failure while running the command.
type usageError struct {
	err error
}

func (e *usageError) Error() string { return e.err.Error() }
func (e *usageError) Unwrap() error { return e.err }

// markUsageErrors wraps the argument validators of cmd and its children and
// installs a flag error handler so that both kinds of mistakes are reported
// as usage errors.
func markUsageErrors(cmd *cobra.Command) {
	cmd.SetFlagErrorFunc(func(_ *cobra.Command, err error) error {
		return &usageError{err: err}
	})
	if validate := cmd.Args; validate != nil {
		cmd.Args = func(c *cobra.Command, args []string) error {
			if err := validate(c, args); err != nil {
				return &usageError{err: err}
			}
			return nil
		}
	}
	for _, child := range cmd.Commands() {
		markUsageErrors(child)
	}
}

type runtimeState struct {
	nodeVersion, nodeLink string
	javaVersion, javaLink string
}

// currentRuntimes reads the active Node.js and Java versions from the same
// links `use` and `setup` write, so AEM_NODE_SYMLINK and AEM_JAVA_SYMLINK
// are honored.
func currentRuntimes() (runtimeState, error) {
	installDir, err := fs.GetInstallDir()
	if err != nil {
		return runtimeState{}, err
	}

	var current runtimeState
	if current.nodeLink, err = resolveRuntimeSymlinkPath("AEM_NODE_SYMLINK", "node"); err != nil {
		return runtimeState{}, err
	}
	if current.nodeVersion, err = nodesvc.NewService(log, installDir).CurrentAt(current.nodeLink); err != nil {
		return runtimeState{}, err
	}
	if current.javaLink, err = resolveRuntimeSymlinkPath("AEM_JAVA_SYMLINK", "java"); err != nil {
		return runtimeState{}, err
	}
	if current.javaVersion, err = javasvc.NewService(log, installDir).CurrentAt(current.javaLink); err != nil {
		return runtimeState{}, err
	}
	return current, nil
}

func printCurrent(name, version string) {
	if version == "" {
		fmt.Printf("%s: none\n", name)
		return
	}
	fmt.Printf("%s: %s\n", name, version)
}

func printDoctorRuntime(name, version, linkPath string) {
	if version == "" {
		fmt.Printf("%s current: missing (%s)\n", name, linkPath)
		return
	}
	fmt.Printf("%s current: %s\n", name, version)
}

func countInstalledDirs(path string) int {
	entries, err := fs.ListDir(path)
	if err != nil {
		return 0
	}

	total := 0
	for _, entry := range entries {
		if entry.IsDir() {
			total++
		}
	}
	return total
}

func legacyVersionsExists(aemHome string) bool {
	return fs.Exists(filepath.Join(aemHome, "versions.json"))
}

func resolveRuntimeSymlinkPath(envName, module string) (string, error) {
	if value := strings.TrimSpace(os.Getenv(envName)); value != "" {
		return value, nil
	}

	currentRoot, err := fs.GetCurrentRoot()
	if err != nil {
		return "", err
	}

	return filepath.Join(currentRoot, module), nil
}

func newSetupCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "setup",
		Short: "Setup development environment from the nearest aem.json",
		RunE: func(cmd *cobra.Command, args []string) error {
			installDir, err := fs.GetInstallDir()
			if err != nil {
				return err
			}

			setupService := setup.NewService(log, installDir)
			return setupService.Setup()
		},
	}
}

// func newJavaCmd() *cobra.Command {
// 	javaCmd := &cobra.Command{
// 		Use:   "java",
// 		Short: "Manage JDK versions",
// 		Run: func(cmd *cobra.Command, args []string) {
// 			cmd.Help()
// 		},
// 	}

// 	installCmd := &cobra.Command{
// 		Use:   "install [major version]",
// 		Short: "Install a specific major version of JDK",
// 		Args:  cobra.ExactArgs(1),
// 		RunE: func(cmd *cobra.Command, args []string) error {
// 			installDir, dirErr := getInstallDir()
// 			if dirErr != nil {
// 				return dirErr
// 			}
// 			javaService := java.NewService(log, installDir)
// 			_, err := javaService.Install(args[0])
// 			return err
// 		},
// 	}

// 	useCmd := &cobra.Command{
// 		Use:     "use [version]",
// 		Short:   "Use a specific version of JDK",
// 		Aliases: []string{"set"},
// 		Args:    cobra.ExactArgs(1),
// 		RunE: func(cmd *cobra.Command, args []string) error {
// 			installDir, dirErr := getInstallDir()
// 			if dirErr != nil {
// 				return dirErr
// 			}
// 			javaService := java.NewService(log, installDir)
// 			symlinkPath := os.Getenv("AEM_JAVA_SYMLINK")
// 			return javaService.Use(args[0], symlinkPath)
// 		},
// 	}

// 	listCmd := &cobra.Command{
// 		Use:     "list",
// 		Short:   "List installed JDK versions",
// 		Aliases: []string{"ls"},
// 		RunE: func(cmd *cobra.Command, args []string) error {
// 			installDir, dirErr := getInstallDir()
// 			if dirErr != nil {
// 				return dirErr
// 			}
// 			javaService := java.NewService(log, installDir)
// 			versions, err := javaService.List()
// 			if err != nil {
// 				return err
// 			}

// 			if len(versions) == 0 {
// 				fmt.Println("No JDK versions installed")
// 				return nil
// 			}

// 			for _, version := range versions {
// 				fmt.Println(version)
// 			}
// 			return nil
// 		},
// 	}

// 	currentCmd := &cobra.Command{
// 		Use:   "current",
// 		Short: "List the current JDK versions",
// 		RunE: func(cmd *cobra.Command, args []string) error {
// 			installDir, dirErr := getInstallDir()
// 			if dirErr != nil {
// 				return dirErr
// 			}
// 			javaService := java.NewService(log, installDir)
// 			version, err := javaService.GetCurrentJDKVersion()
// 			if err != nil {
// 				return err
// 			}
// 			fmt.Printf("*  %s", version)
// 			return nil
// 		},
// 	}

// 	removeCmd := &cobra.Command{
// 		Use:     "remove",
// 		Short:   "Remove the installed JDK version",
// 		Aliases: []string{"rm"},
// 		Args:    cobra.ExactArgs(1),
// 		RunE: func(cmd *cobra.Command, args []string) error {
// 			installDir, dirErr := getInstallDir()
// 			if dirErr != nil {
// 				return dirErr
// 			}
// 			javaService := java.NewService(log, installDir)
// 			err := javaService.Uninstall(args[0])
// 			if err != nil {
// 				return err
// 			}

// 			return nil
// 		},
// 	}

// 	javaCmd.AddCommand(installCmd)
// 	javaCmd.AddCommand(useCmd)
// 	javaCmd.AddCommand(listCmd)
// 	javaCmd.AddCommand(currentCmd)
// 	javaCmd.AddCommand(removeCmd)

// 	return javaCmd
// }

// func newNodeCmd() *cobra.Command {

// 	nodeCmd := &cobra.Command{
// 		Use:   "node",
// 		Short: "Manage Node.js versions",
// 		Run: func(cmd *cobra.Command, args []string) {
// 			cmd.Help()
// 		},
// 	}

// 	installCmd := &cobra.Command{
// 		Use:   "install [major version]",
// 		Short: "Install a specific major version of Node.js",
// 		Args:  cobra.ExactArgs(1),
// 		RunE: func(cmd *cobra.Command, args []string) error {
// 			installDir, dirErr := getInstallDir()
// 			if dirErr != nil {
// 				return dirErr
// 			}
// 			nodeService := node.NewService(log, installDir)
// 			_, err := nodeService.Install(args[0])
// 			return err
// 		},
// 	}

// 	useCmd := &cobra.Command{
// 		Use:     "use [version]",
// 		Short:   "Use a specific version of Node.js",
// 		Aliases: []string{"set"},
// 		Args:    cobra.ExactArgs(1),
// 		RunE: func(cmd *cobra.Command, args []string) error {
// 			installDir, dirErr := getInstallDir()
// 			if dirErr != nil {
// 				return dirErr
// 			}
// 			nodeService := node.NewService(log, installDir)
// 			symlinkPath := os.Getenv("AEM_NODE_SYMLINK")
// 			return nodeService.Use(args[0], symlinkPath)
// 		},
// 	}

// 	listCmd := &cobra.Command{
// 		Use:     "list",
// 		Short:   "List installed NodeJS versions",
// 		Aliases: []string{"ls"},
// 		RunE: func(cmd *cobra.Command, args []string) error {
// 			installDir, dirErr := getInstallDir()
// 			if dirErr != nil {
// 				return dirErr
// 			}
// 			nodeService := node.NewService(log, installDir)
// 			versions, err := nodeService.List()
// 			if err != nil {
// 				return err
// 			}

// 			if len(versions) == 0 {
// 				fmt.Println("No NodeJS versions installed")
// 				return nil
// 			}

// 			for _, version := range versions {
// 				fmt.Println(version)
// 			}
// 			return nil
// 		},
// 	}

// 	currentCmd := &cobra.Command{
// 		Use:   "current",
// 		Short: "List the current NodeJS versions",
// 		RunE: func(cmd *cobra.Command, args []string) error {
// 			installDir, dirErr := getInstallDir()
// 			if dirErr != nil {
// 				return dirErr
// 			}
// 			nodeService := node.NewService(log, installDir)
// 			version, err := nodeService.GetCurrentNodeVersion()
// 			if err != nil {
// 				return err
// 			}
// 			fmt.Printf("*  %s", version)
// 			return nil
// 		},
// 	}

// 	removeCmd := &cobra.Command{
// 		Use:     "remove",
// 		Short:   "Remove the installed NodeJS version",
// 		Aliases: []string{"rm"},
// 		Args:    cobra.ExactArgs(1),
// 		RunE: func(cmd *cobra.Command, args []string) error {
// 			installDir, dirErr := getInstallDir()
// 			if dirErr != nil {
// 				return dirErr
// 			}
// 			nodeService := node.NewService(log, installDir)
// 			err := nodeService.Uninstall(args[0])
// 			if err != nil {
// 				return err
// 			}

// 			return nil
// 		},
// 	}

// 	nodeCmd.AddCommand(installCmd)
// 	nodeCmd.AddCommand(useCmd)
// 	nodeCmd.AddCommand(listCmd)
// 	nodeCmd.AddCommand(currentCmd)
// 	nodeCmd.AddCommand(removeCmd)

// 	return nodeCmd

// }

// func newSetupCmd() *cobra.Command {

// 	setupCmd := &cobra.Command{
// 		Use:   "setup",
// 		Short: "Setup development environment from aem.json",
// 		RunE: func(cmd *cobra.Command, args []string) error {
// 			installDir, dirErr := getInstallDir()
// 			if dirErr != nil {
// 				return dirErr
// 			}
// 			setupService := setup.NewService(log, installDir)
// 			return setupService.Setup()
// 		},
// 	}

// 	return setupCmd
// }

// func getInstallDir() (string, error) {
// 	return fs.GetInstallDir()
// }
