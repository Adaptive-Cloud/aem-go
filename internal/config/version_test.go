package config

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// TestLoadProjectConfigRejectsNonNumericRuntimeVersions makes sure a version
// the node and java services would reject fails while loading aem.json,
// before any preSetup hook runs.
func TestLoadProjectConfigRejectsNonNumericRuntimeVersions(t *testing.T) {
	for _, contents := range []string{
		`{"runtime": {"node": "lts"}, "hooks": {"preSetup": ["./migrate-db.sh"]}}`,
		`{"runtime": {"node": "^20"}}`,
		`{"runtime": {"node": ">=18"}}`,
		`{"runtime": {"node": "20.x"}}`,
		`{"runtime": {"node": "20."}}`,
		`{"runtime": {"node": "../20"}}`,
		`{"runtime": {"node": "v"}}`,
		`{"runtime": {"java": "17-ea"}}`,
		`{"runtime": {"java": "zulu17"}}`,
		`{"runtime": {"java": "17_3"}}`,
		`{"runtime": {"java": "1.8_392"}}`,
		`{"node": "lts"}`,
		`{"jdk": "latest"}`,
	} {
		_, err := LoadProjectConfig(writeConfig(t, contents))
		if err == nil || !strings.Contains(err.Error(), "is not a version") {
			t.Errorf("LoadProjectConfig(%s) error = %v, want a version grammar error", contents, err)
		}
	}
}

func TestLoadProjectConfigAcceptsNumericRuntimeVersions(t *testing.T) {
	for _, contents := range []string{
		`{"runtime": {"node": "20", "java": "17"}}`,
		`{"runtime": {"node": "v20.19.4", "java": "v17.0.12"}}`,
		`{"runtime": {"node": "20.19", "java": "17.0.21.1"}}`,
		`{"runtime": {"java": "1.8"}}`,
		`{"runtime": {"java": "1.8.0_392"}}`,
		`{"runtime": {"java": "v1.8.0_392"}}`,
		`{"node": "18", "jdk": "11"}`,
	} {
		if _, err := LoadProjectConfig(writeConfig(t, contents)); err != nil {
			t.Errorf("LoadProjectConfig(%s) error = %v", contents, err)
		}
	}
}

// TestSchemaVersionPatternsMatchParser keeps the runtime version patterns in
// aem.schema.json identical to the ones Validate applies.
func TestSchemaVersionPatternsMatchParser(t *testing.T) {
	data, err := os.ReadFile(filepath.Join("..", "..", "aem.schema.json"))
	if err != nil {
		t.Fatal(err)
	}
	var schema struct {
		Properties struct {
			Runtime struct {
				Properties map[string]struct {
					Pattern string `json:"pattern"`
				} `json:"properties"`
			} `json:"runtime"`
		} `json:"properties"`
	}
	if err := json.Unmarshal(data, &schema); err != nil {
		t.Fatal(err)
	}
	for key, want := range map[string]string{
		"node": nodeVersionPattern.String(),
		"java": javaVersionPattern.String(),
	} {
		if got := schema.Properties.Runtime.Properties[key].Pattern; got != want {
			t.Errorf("schema runtime.%s pattern = %q, parser pattern = %q", key, got, want)
		}
	}
}
