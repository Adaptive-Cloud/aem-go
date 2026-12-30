package setup

import (
	"aem/internal/config"
	"aem/pkg/logger"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"sort"
	"strings"
	"testing"
)

func TestHookEnvironmentPrependsActiveRuntimesOnPOSIX(t *testing.T) {
	base := []string{"HOME=/home/u", "PATH=/usr/bin:/bin", "JAVA_HOME=/old/jdk", "ANDROID_HOME=/old/sdk"}
	got := hookEnvironment(base, activeRuntimes{nodeBin: "/aem/current/node/bin", javaHome: "/aem/current/java"}, "/aem/android/sdk", false)
	want := []string{
		"HOME=/home/u",
		"PATH=/aem/current/node/bin:" + filepath.Join("/aem/current/java", "bin") + ":/usr/bin:/bin",
		"JAVA_HOME=/aem/current/java",
		"ANDROID_HOME=/aem/android/sdk",
		"ANDROID_SDK_ROOT=/aem/android/sdk",
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("hookEnvironment() = %q, want %q", got, want)
	}
}

func TestHookEnvironmentKeepsInheritedValuesForUnconfiguredRuntimes(t *testing.T) {
	base := []string{"PATH=/usr/bin", "JAVA_HOME=/old/jdk", "ANDROID_HOME=/old/sdk"}
	got := hookEnvironment(base, activeRuntimes{nodeBin: "/aem/node/bin"}, "", false)
	want := []string{"JAVA_HOME=/old/jdk", "ANDROID_HOME=/old/sdk", "PATH=/aem/node/bin:/usr/bin"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("hookEnvironment() = %q, want %q", got, want)
	}

	if got := hookEnvironment(base, activeRuntimes{}, "", false); !reflect.DeepEqual(sortedCopy(got), sortedCopy(base)) {
		t.Fatalf("hookEnvironment() with nothing active = %q, want %q", got, base)
	}
}

func TestHookEnvironmentAddsPathWhenMissing(t *testing.T) {
	got := hookEnvironment([]string{"HOME=/h"}, activeRuntimes{javaHome: "/jdk"}, "", false)
	want := []string{"HOME=/h", "PATH=" + filepath.Join("/jdk", "bin"), "JAVA_HOME=/jdk"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("hookEnvironment() = %q, want %q", got, want)
	}
}

func TestHookEnvironmentTreatsWindowsNamesCaseInsensitively(t *testing.T) {
	base := []string{`Path=C:\Windows\system32`, `java_home=C:\old`, `SystemRoot=C:\Windows`}
	got := hookEnvironment(base, activeRuntimes{nodeBin: `C:\aem\current\node`, javaHome: `C:\aem\current\java`}, "", true)
	javaBin := filepath.Join(`C:\aem\current\java`, "bin")
	want := []string{
		`SystemRoot=C:\Windows`,
		`Path=C:\aem\current\node;` + javaBin + `;C:\Windows\system32`,
		`JAVA_HOME=C:\aem\current\java`,
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("hookEnvironment() = %q, want %q", got, want)
	}
}

func TestNodeBinDir(t *testing.T) {
	if got := nodeBinDir(filepath.Join("a", "node"), "linux"); got != filepath.Join("a", "node", "bin") {
		t.Fatalf("nodeBinDir(linux) = %q", got)
	}
	if got := nodeBinDir(filepath.Join("a", "node"), "windows"); got != filepath.Join("a", "node") {
		t.Fatalf("nodeBinDir(windows) = %q", got)
	}
}

func TestRunHooksUsesProvidedEnvironment(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("uses a POSIX shell script as a fake runtime")
	}
	dir := t.TempDir()
	nodeBin := filepath.Join(t.TempDir(), "node", "bin")
	writeExecutable(t, filepath.Join(nodeBin, "node"), "#!/bin/sh\necho fake-node\n")

	env := hookEnvironment(os.Environ(), activeRuntimes{nodeBin: nodeBin, javaHome: "/opt/jdk"}, "", false)
	hooks := config.StringList{`node > result && printf '%s\n' "$JAVA_HOME" >> result`}
	if err := runHooks(hooks, dir, "postSetup", env); err != nil {
		t.Fatalf("runHooks() error = %v", err)
	}
	data, err := os.ReadFile(filepath.Join(dir, "result"))
	if err != nil {
		t.Fatal(err)
	}
	if got, want := string(data), "fake-node\n/opt/jdk\n"; got != want {
		t.Fatalf("hook output = %q, want %q", got, want)
	}
}

// TestSetupRunsPostSetupHooksWithActivatedRuntimes drives a whole setup run
// against already-installed runtimes (no network): postSetup hooks must find
// the activated node and java first on PATH and JAVA_HOME set, while
// preSetup hooks still see the caller's environment.
func TestSetupRunsPostSetupHooksWithActivatedRuntimes(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("uses POSIX shell scripts as fake runtimes")
	}
	home := t.TempDir()
	t.Setenv("AEM_HOME", home)
	t.Setenv("AEM_NODE_SYMLINK", filepath.Join(home, "links", "node"))
	t.Setenv("AEM_JAVA_SYMLINK", filepath.Join(home, "links", "java"))
	t.Setenv("JAVA_HOME", "/caller/jdk")
	if err := os.MkdirAll(filepath.Join(home, "links"), 0o755); err != nil {
		t.Fatal(err)
	}

	installDir := filepath.Join(home, "sys_installed")
	writeExecutable(t, filepath.Join(installDir, "node", "v20.19.4", "bin", "node"), "#!/bin/sh\necho node-20.19.4\n")
	writeExecutable(t, fakeJavaExecutable(filepath.Join(installDir, "java", "v17.0.12")), "#!/bin/sh\necho java-17.0.12\n")

	project := t.TempDir()
	contents := `{
  "runtime": {"node": "20", "java": "17"},
  "hooks": {
    "preSetup": ["printf '%s\\n' \"$JAVA_HOME\" > pre"],
    "postSetup": ["node > post && java >> post && printf '%s\\n' \"$JAVA_HOME\" >> post"]
  }
}`
	if err := os.WriteFile(filepath.Join(project, config.ProjectConfigFileName), []byte(contents), 0o644); err != nil {
		t.Fatal(err)
	}
	t.Chdir(project)

	if err := NewService(testLogger(), installDir).Setup(); err != nil {
		t.Fatalf("Setup() error = %v", err)
	}

	pre, err := os.ReadFile(filepath.Join(project, "pre"))
	if err != nil {
		t.Fatal(err)
	}
	if got := strings.TrimSpace(string(pre)); got != "/caller/jdk" {
		t.Fatalf("preSetup JAVA_HOME = %q, want the caller's value", got)
	}
	post, err := os.ReadFile(filepath.Join(project, "post"))
	if err != nil {
		t.Fatal(err)
	}
	want := "node-20.19.4\njava-17.0.12\n" + fakeJavaHome(filepath.Join(home, "links", "java")) + "\n"
	if string(post) != want {
		t.Fatalf("postSetup output = %q, want %q", post, want)
	}
}

// fakeJavaHome returns the JAVA_HOME of a JDK installed at dir. macOS JDKs
// use the bundle layout, which the Java service requires on darwin.
func fakeJavaHome(dir string) string {
	if runtime.GOOS == "darwin" {
		return filepath.Join(dir, "Contents", "Home")
	}
	return dir
}

// fakeJavaExecutable returns where a fake JDK at dir keeps bin/java.
func fakeJavaExecutable(dir string) string {
	return filepath.Join(fakeJavaHome(dir), "bin", "java")
}

func writeExecutable(t *testing.T, path, contents string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(contents), 0o755); err != nil {
		t.Fatal(err)
	}
}

func sortedCopy(values []string) []string {
	out := append([]string(nil), values...)
	sort.Strings(out)
	return out
}

func testLogger() *logger.Logger {
	return logger.New(false)
}
