package setup

import (
	"path/filepath"
	"testing"
)

// TestResolveSymlinkPathIsAbsolute guards the hook environment: links are
// created relative to the working directory, but hooks run in the directory
// holding aem.json, so PATH and JAVA_HOME must not carry relative entries.
func TestResolveSymlinkPathIsAbsolute(t *testing.T) {
	t.Chdir(t.TempDir())
	env := map[string]string{}
	original := getEnv
	getEnv = func(key string) string { return env[key] }
	t.Cleanup(func() { getEnv = original })

	tests := []struct {
		name string
		env  map[string]string
		want string
	}{
		{"relative link override", map[string]string{"AEM_NODE_SYMLINK": filepath.Join(".links", "node")}, filepath.Join(".links", "node")},
		{"relative AEM_HOME", map[string]string{"AEM_HOME": "aem-home"}, filepath.Join("aem-home", "current", "node")},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			env = test.env
			got, err := resolveSymlinkPath("AEM_NODE_SYMLINK", "current", "node")
			if err != nil {
				t.Fatal(err)
			}
			want, err := filepath.Abs(test.want)
			if err != nil {
				t.Fatal(err)
			}
			if !filepath.IsAbs(got) || got != want {
				t.Fatalf("resolveSymlinkPath() = %q, want %q", got, want)
			}
		})
	}

	absolute := filepath.Join(t.TempDir(), "links", "java")
	env = map[string]string{"AEM_JAVA_SYMLINK": absolute}
	if got, err := resolveSymlinkPath("AEM_JAVA_SYMLINK", "current", "java"); err != nil || got != absolute {
		t.Fatalf("resolveSymlinkPath(absolute) = %q, %v; want %q", got, err, absolute)
	}
}
