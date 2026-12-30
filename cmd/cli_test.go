package cmd

import (
	"aem/pkg/errors"
	"bytes"
	"context"
	stderrors "errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/spf13/cobra"
)

type fakeExtension struct {
	versions []string
}

func (f fakeExtension) ListVersions(prefix *string) ([]string, error) {
	var out []string
	for _, v := range f.versions {
		if prefix == nil || v == *prefix || strings.HasPrefix(v, *prefix+".") {
			out = append(out, v)
		}
	}
	return out, nil
}
func (f fakeExtension) CheckVersion(string) (bool, error)     { return false, nil }
func (f fakeExtension) GetDownloadURL(string) (string, error) { return "", nil }

type cliResult struct {
	code           int
	stdout, stderr string
}

// runCLI runs the real root command with args and captures what it writes to
// the process stdout and stderr.
func runCLI(t *testing.T, args ...string) cliResult {
	t.Helper()
	registerCommands()

	capture := func(target **os.File) (func() string, error) {
		r, w, err := os.Pipe()
		if err != nil {
			return nil, err
		}
		original := *target
		*target = w
		done := make(chan string)
		go func() {
			data, _ := io.ReadAll(r)
			done <- string(data)
		}()
		return func() string {
			*target = original
			w.Close()
			out := <-done
			r.Close()
			return out
		}, nil
	}
	stopStdout, err := capture(&os.Stdout)
	if err != nil {
		t.Fatal(err)
	}
	stopStderr, err := capture(&os.Stderr)
	if err != nil {
		stopStdout()
		t.Fatal(err)
	}

	rootCmd.SetArgs(args)
	var errBuf bytes.Buffer
	code := runCommand(context.Background(), rootCmd, &errBuf)
	stdout := stopStdout()
	stderr := stopStderr() + errBuf.String()
	return cliResult{code: code, stdout: stdout, stderr: stderr}
}

func setupAEMHome(t *testing.T) (home string) {
	t.Helper()
	home = t.TempDir()
	t.Setenv("AEM_HOME", home)
	t.Setenv("AEM_NODE_SYMLINK", "")
	t.Setenv("AEM_JAVA_SYMLINK", "")
	return home
}

// fakeJDK creates a minimal JDK at dir. On macOS the Java service requires
// the Contents/Home bundle layout.
func fakeJDK(t *testing.T, dir string) {
	t.Helper()
	home := dir
	if runtime.GOOS == "darwin" {
		home = filepath.Join(dir, "Contents", "Home")
	}
	java := filepath.Join(home, "bin", "java")
	if runtime.GOOS == "windows" {
		java += ".exe"
	}
	mkdirs(t, filepath.Dir(java))
	if err := os.WriteFile(java, nil, 0o755); err != nil {
		t.Fatal(err)
	}
}

func mkdirs(t *testing.T, paths ...string) {
	t.Helper()
	for _, path := range paths {
		if err := os.MkdirAll(path, 0o755); err != nil {
			t.Fatal(err)
		}
	}
}

func TestRuntimeErrorIsPrintedOnceToStderrWithoutUsage(t *testing.T) {
	setupAEMHome(t)
	got := runCLI(t, "list", "bun")
	if got.code != exitFailure {
		t.Fatalf("exit code = %d, want %d", got.code, exitFailure)
	}
	if got.stdout != "" {
		t.Fatalf("stdout = %q, want nothing", got.stdout)
	}
	if got.stderr != "aem: bun module does not exist\n" {
		t.Fatalf("stderr = %q, want one error line and no usage", got.stderr)
	}
}

func TestArgumentErrorPointsToHelp(t *testing.T) {
	setupAEMHome(t)
	got := runCLI(t, "use", "node")
	if got.code != exitUsage {
		t.Fatalf("exit code = %d, want %d", got.code, exitUsage)
	}
	if got.stdout != "" || strings.Count(got.stderr, "aem: ") != 1 || !strings.Contains(got.stderr, "Run 'aem use --help' for usage.") {
		t.Fatalf("stdout = %q, stderr = %q", got.stdout, got.stderr)
	}

	got = runCLI(t, "list", "--bogus")
	if got.code != exitUsage || !strings.Contains(got.stderr, "unknown flag") {
		t.Fatalf("flag error: code = %d, stderr = %q", got.code, got.stderr)
	}

	got = runCLI(t, "bogus")
	if got.code != exitUsage || !strings.Contains(got.stderr, "unknown command") {
		t.Fatalf("unknown command: code = %d, stderr = %q", got.code, got.stderr)
	}
}

// newTestRoot returns a root command with one "run" subcommand whose RunE
// returns err.
func newTestRoot(err error) *cobra.Command {
	root := &cobra.Command{Use: "aem", SilenceUsage: true, SilenceErrors: true}
	root.AddCommand(&cobra.Command{
		Use:  "run",
		Args: cobra.NoArgs,
		RunE: func(*cobra.Command, []string) error { return err },
	})
	markUsageErrors(root)
	root.SetArgs([]string{"run"})
	return root
}

func TestCancelledCommandExitsWith130(t *testing.T) {
	// A cancellation error from a running command is recognised by itself,
	// on a live context, including inside an AEMError cause (which does not
	// implement Unwrap) and behind fmt.Errorf wrapping.
	for name, err := range map[string]error{
		"wrapped":           fmt.Errorf("download: %w", context.Canceled),
		"AEMError cause":    errors.NewDownloadError("download cancelled", context.Canceled),
		"wrapped AEMError":  fmt.Errorf("failed to install Node.js: %w", errors.NewDownloadError("download cancelled", fmt.Errorf("copy: %w", context.Canceled))),
		"nested AEMError":   errors.NewAPIError("failed to fetch", errors.NewDownloadError("download cancelled", context.Canceled)),
		"bare cancellation": context.Canceled,
	} {
		if code := runCommand(context.Background(), newTestRoot(err), io.Discard); code != exitInterrupted {
			t.Errorf("%s: exit code = %d, want %d", name, code, exitInterrupted)
		}
	}

	// A failure without a recognisable cause (for example a child process
	// reporting "signal: killed") counts as interrupted once the context is
	// cancelled.
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if code := runCommand(ctx, newTestRoot(stderrors.New("signal: killed")), io.Discard); code != exitInterrupted {
		t.Fatalf("killed child on cancelled context: exit code = %d, want %d", code, exitInterrupted)
	}
	// A command that finishes successfully still exits 0.
	if code := runCommand(ctx, newTestRoot(nil), io.Discard); code != exitOK {
		t.Fatalf("successful command on cancelled context: exit code = %d, want %d", code, exitOK)
	}
}

func TestErrorKindsMapToExitCodes(t *testing.T) {
	tests := []struct {
		name string
		err  error
		want int
	}{
		{"plain failure", stderrors.New("boom"), exitFailure},
		{"filesystem", errors.NewFileSystemError("failed to read", nil), exitFailure},
		{"validation", errors.NewValidationError("Node.js version not installed: 18"), exitInvalid},
		{"wrapped validation", fmt.Errorf("failed to install Node.js: %w", errors.NewValidationError("no Node.js versions found matching: v99")), exitInvalid},
		{"download", errors.NewDownloadError("HTTP request failed with status: 503", nil), exitNetwork},
		{"api", fmt.Errorf("setup: %w", errors.NewAPIError("failed to fetch JDK packages", stderrors.New("dial tcp: timeout"))), exitNetwork},
		{"usage", &usageError{err: stderrors.New("accepts 2 arg(s)")}, exitUsage},
	}
	for _, test := range tests {
		if code := runCommand(context.Background(), newTestRoot(test.err), io.Discard); code != test.want {
			t.Errorf("%s: exit code = %d, want %d", test.name, code, test.want)
		}
	}
}

func TestUseResolvesPrefixAndCurrentHonorsSymlinkOverrides(t *testing.T) {
	home := setupAEMHome(t)
	links := filepath.Join(t.TempDir(), "links")
	mkdirs(t,
		links,
		filepath.Join(home, "sys_installed", "node", "v20.19.4"),
		filepath.Join(home, "sys_installed", "node", "v20.9.0"),
		filepath.Join(home, "sys_installed", "node", "v22.11.0"),
	)
	fakeJDK(t, filepath.Join(home, "sys_installed", "java", "v17.0.12"))
	fakeJDK(t, filepath.Join(home, "sys_installed", "java", "v21.0.5"))
	t.Setenv("AEM_NODE_SYMLINK", filepath.Join(links, "node"))
	t.Setenv("AEM_JAVA_SYMLINK", filepath.Join(links, "java"))

	if got := runCLI(t, "use", "node", "20"); got.code != 0 || got.stdout != "Using node 20.19.4\n" {
		t.Fatalf("use node 20: %+v", got)
	}
	if got := runCLI(t, "use", "java", "v17"); got.code != 0 || got.stdout != "Using java 17.0.12\n" {
		t.Fatalf("use java v17: %+v", got)
	}
	if _, err := os.Lstat(filepath.Join(home, "current", "node")); err == nil {
		t.Fatal("use wrote the default link although AEM_NODE_SYMLINK is set")
	}

	if got := runCLI(t, "current"); got.code != 0 || got.stdout != "node: 20.19.4\njava: 17.0.12\n" {
		t.Fatalf("current: %+v", got)
	}

	got := runCLI(t, "doctor")
	if got.code != 0 || !strings.Contains(got.stdout, "node current: 20.19.4\n") || !strings.Contains(got.stdout, "java current: 17.0.12\n") {
		t.Fatalf("doctor: %+v", got)
	}

	if got := runCLI(t, "use", "node", "18"); got.code != exitInvalid || got.stdout != "" || !strings.Contains(got.stderr, "not installed") {
		t.Fatalf("use node 18: %+v", got)
	}
}

func TestUninstallPrintsResolvedVersionAndFailsWhenNothingMatches(t *testing.T) {
	home := setupAEMHome(t)
	mkdirs(t,
		filepath.Join(home, "sys_installed", "node", "v18.20.4"),
		filepath.Join(home, "sys_installed", "java", "v17.0.12"),
	)

	if got := runCLI(t, "uninstall", "node", "18"); got.code != 0 || got.stdout != "Uninstalled node 18.20.4\n" {
		t.Fatalf("uninstall node 18: %+v", got)
	}
	if _, err := os.Stat(filepath.Join(home, "sys_installed", "node", "v18.20.4")); !os.IsNotExist(err) {
		t.Fatalf("node 18.20.4 still installed: %v", err)
	}
	if got := runCLI(t, "uninstall", "java", "17"); got.code != 0 || got.stdout != "Uninstalled java 17.0.12\n" {
		t.Fatalf("uninstall java 17: %+v", got)
	}

	for _, args := range [][]string{{"uninstall", "node", "99.9.9"}, {"uninstall", "java", "99"}} {
		got := runCLI(t, args...)
		if got.code != exitInvalid || got.stdout != "" || !strings.Contains(got.stderr, "not installed") {
			t.Fatalf("%v: %+v", args, got)
		}
	}
}

func TestUninstallRefusesAmbiguousPrefix(t *testing.T) {
	home := setupAEMHome(t)
	nodeDir := filepath.Join(home, "sys_installed", "node")
	javaDir := filepath.Join(home, "sys_installed", "java")
	mkdirs(t,
		filepath.Join(nodeDir, "v20.9.0"),
		filepath.Join(nodeDir, "v20.19.4"),
		filepath.Join(javaDir, "v17.0.10"),
		filepath.Join(javaDir, "v17.0.12"),
	)

	for _, test := range []struct {
		args       []string
		candidates string
	}{
		{[]string{"uninstall", "node", "20"}, "20.19.4, 20.9.0"},
		{[]string{"uninstall", "java", "17"}, "17.0.12, 17.0.10"},
	} {
		got := runCLI(t, test.args...)
		if got.code != exitInvalid || got.stdout != "" || !strings.Contains(got.stderr, test.candidates) {
			t.Fatalf("%v: %+v, want an error listing %s", test.args, got, test.candidates)
		}
	}
	for _, dir := range []string{"v20.9.0", "v20.19.4"} {
		if _, err := os.Stat(filepath.Join(nodeDir, dir)); err != nil {
			t.Fatalf("ambiguous uninstall removed node %s: %v", dir, err)
		}
	}
	for _, dir := range []string{"v17.0.10", "v17.0.12"} {
		if _, err := os.Stat(filepath.Join(javaDir, dir)); err != nil {
			t.Fatalf("ambiguous uninstall removed java %s: %v", dir, err)
		}
	}

	// Exact versions and unambiguous prefixes still work.
	if got := runCLI(t, "uninstall", "node", "20.9"); got.code != exitOK || got.stdout != "Uninstalled node 20.9.0\n" {
		t.Fatalf("uninstall node 20.9: %+v", got)
	}
	if got := runCLI(t, "uninstall", "java", "17.0.10"); got.code != exitOK || got.stdout != "Uninstalled java 17.0.10\n" {
		t.Fatalf("uninstall java 17.0.10: %+v", got)
	}
	if _, err := os.Stat(filepath.Join(nodeDir, "v20.19.4")); err != nil {
		t.Fatalf("node 20.19.4 removed: %v", err)
	}
	if _, err := os.Stat(filepath.Join(javaDir, "v17.0.12")); err != nil {
		t.Fatalf("java 17.0.12 removed: %v", err)
	}
}

func TestAvailableNotesTruncationAndFailsWhenNothingMatches(t *testing.T) {
	setupAEMHome(t)
	registerCommands()
	versions := make([]string, 0, 25)
	for i := 25; i > 0; i-- {
		versions = append(versions, fmt.Sprintf("20.%d.0", i))
	}
	extensionMgr.RegisterExtension("fake", fakeExtension{versions: versions})

	got := runCLI(t, "available", "fake")
	if got.code != 0 {
		t.Fatalf("available fake: %+v", got)
	}
	if want := strings.Join(versions[:10], "\n") + "\n"; got.stdout != want {
		t.Fatalf("stdout = %q, want first ten versions", got.stdout)
	}
	if got.stderr != "(showing 10 of 25; pass a version prefix to narrow)\n" {
		t.Fatalf("stderr = %q, want truncation note", got.stderr)
	}

	got = runCLI(t, "available", "fake", "20.3")
	if got.code != 0 || got.stdout != "20.3.0\n" || got.stderr != "" {
		t.Fatalf("available fake 20.3: %+v", got)
	}

	got = runCLI(t, "available", "fake", "99")
	if got.code != exitInvalid || got.stdout != "" || !strings.Contains(got.stderr, "no fake versions available matching 99") {
		t.Fatalf("available fake 99: %+v", got)
	}

	got = runCLI(t, "available", "android")
	if got.code != exitFailure || !strings.Contains(got.stderr, "sdkmanager --list") {
		t.Fatalf("available android: %+v", got)
	}
}

func TestParseJavaVersionOutput(t *testing.T) {
	tests := []struct {
		name   string
		output string
		want   string
	}{
		{"openjdk", "openjdk version \"17.0.2\" 2022-01-18\nOpenJDK Runtime Environment (build 17.0.2+8-86)\nOpenJDK 64-Bit Server VM (build 17.0.2+8-86, mixed mode, sharing)\n", "17.0.2"},
		{"oracle java 8", "java version \"1.8.0_392\"\nJava(TM) SE Runtime Environment (build 1.8.0_392-b08)\nJava HotSpot(TM) 64-Bit Server VM (build 25.392-b08, mixed mode)\n", "8.0.392"},
		{"oracle java 21", "java version \"21.0.5\" 2024-10-15 LTS\nJava(TM) SE Runtime Environment (build 21.0.5+9-LTS-239)\n", "21.0.5"},
		{"zulu", "openjdk version \"17.0.12\" 2024-07-16 LTS\nOpenJDK Runtime Environment Zulu17.52+17-CA (build 17.0.12+7-LTS)\nOpenJDK 64-Bit Server VM Zulu17.52+17-CA (build 17.0.12+7-LTS, mixed mode, sharing)\n", "17.0.12"},
		{"zulu 8", "openjdk version \"1.8.0_422\"\nOpenJDK Runtime Environment (Zulu 8.80.0.17-CA-linux64) (build 1.8.0_422-b05)\n", "8.0.422"},
		{"temurin", "openjdk version \"21.0.5\" 2024-10-15 LTS\nOpenJDK Runtime Environment Temurin-21.0.5+11 (build 21.0.5+11-LTS)\nOpenJDK 64-Bit Server VM Temurin-21.0.5+11 (build 21.0.5+11-LTS, mixed mode, sharing)\n", "21.0.5"},
		{"initial GA release", "openjdk version \"21\" 2023-09-19\n", "21"},
		{"early access", "openjdk version \"24-ea\" 2025-03-18\n", "24"},
		{"java 8 without update", "java version \"1.8.0\"\n", "8"},
		{"tool options banner", "Picked up JAVA_TOOL_OPTIONS: -Dfile.encoding=UTF-8\r\nopenjdk version \"11.0.25\" 2024-10-15\r\n", "11.0.25"},
		{"no version", "Error: could not find libjava.so\n", ""},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			if got := parseJavaVersionOutput(test.output); got != test.want {
				t.Fatalf("parseJavaVersionOutput() = %q, want %q", got, test.want)
			}
		})
	}
}

func TestNormalizeJavaRuntimeVersion(t *testing.T) {
	for input, want := range map[string]string{
		"1.8.0_392": "8.0.392",
		"1.7.0_80":  "7.0.80",
		"1.8.0":     "8",
		"17.0.12+7": "17.0.12",
		"17":        "17",
		"1.":        "",
		"abc":       "",
	} {
		if got := normalizeJavaRuntimeVersion(input); got != want {
			t.Errorf("normalizeJavaRuntimeVersion(%q) = %q, want %q", input, got, want)
		}
	}
}
