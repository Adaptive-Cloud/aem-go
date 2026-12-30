package config

import (
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"sort"
	"strings"
	"testing"
)

func writeConfig(t *testing.T, contents string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), ProjectConfigFileName)
	if err := os.WriteFile(path, []byte(contents), 0o644); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestLoadProjectConfigRejectsUnknownKeys(t *testing.T) {
	tests := []struct {
		name     string
		contents string
		want     string
	}{
		{"top level typo", `{"runtme": {"node": "20"}}`, `unknown field "runtme" at the top level`},
		{"runtime typo", `{"runtime": {"nodejs": "20"}}`, `unknown field "nodejs" in runtime`},
		{"android typo", `{"android": {"buildtools": ["35.0.0"]}}`, `unknown field "buildtools" in android (did you mean "buildTools"?)`},
		{"hooks case", `{"hooks": {"postsetup": ["echo"]}}`, `unknown field "postsetup" in hooks (did you mean "postSetup"?)`},
		{"system image", `{"android": {"systemImages": [{"apiLevel": 35, "variant": "google_apis", "architecture": "x86_64", "abi": "x"}]}}`, `unknown field "abi" in android.systemImages`},
		{"legacy runtime key inside runtime", `{"runtime": {"jdk": "17"}}`, `unknown field "jdk" in runtime`},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			_, err := LoadProjectConfig(writeConfig(t, test.contents))
			if err == nil || !strings.Contains(err.Error(), test.want) {
				t.Fatalf("LoadProjectConfig() error = %v, want it to contain %q", err, test.want)
			}
		})
	}
}

func TestLoadProjectConfigStillAcceptsEveryLegacyShape(t *testing.T) {
	path := writeConfig(t, `{"node": "20", "jdk": "17", "android": {"sdk": ["35"], "build-tool": "35.0.0", "ndk": ["27.0.12077973"]}, "hooks": {"preSetup": ["echo"]}}`)
	cfg, err := LoadProjectConfig(path)
	if err != nil {
		t.Fatalf("LoadProjectConfig() error = %v", err)
	}
	if cfg.Runtime.Node != "20" || cfg.Runtime.Java != "17" {
		t.Fatalf("runtime = %+v", cfg.Runtime)
	}
	if got := []string(cfg.Android.Platforms); !reflect.DeepEqual(got, []string{"35"}) {
		t.Fatalf("platforms = %q", got)
	}
	if got := []string(cfg.Android.BuildTools); !reflect.DeepEqual(got, []string{"35.0.0"}) {
		t.Fatalf("buildTools = %q", got)
	}
	if len(cfg.MigrationWarnings()) != 1 {
		t.Fatalf("MigrationWarnings() = %v", cfg.MigrationWarnings())
	}
}

func TestLoadProjectConfigAcceptsNullAndEmptySections(t *testing.T) {
	for _, contents := range []string{
		`{}`,
		`{"runtime": {}, "android": {}, "hooks": {}}`,
		`{"runtime": null, "android": null, "hooks": null}`,
	} {
		if _, err := LoadProjectConfig(writeConfig(t, contents)); err != nil {
			t.Fatalf("LoadProjectConfig(%s) error = %v", contents, err)
		}
	}
}

func TestLoadProjectConfigRejectsEmptyRuntimeVersions(t *testing.T) {
	for _, contents := range []string{
		`{"runtime": {"node": ""}}`,
		`{"runtime": {"java": "  "}}`,
	} {
		_, err := LoadProjectConfig(writeConfig(t, contents))
		if err == nil || !strings.Contains(err.Error(), "cannot be empty") {
			t.Fatalf("LoadProjectConfig(%s) error = %v, want empty-version error", contents, err)
		}
	}
}

func TestWrittenConfigRoundTripsThroughStrictParser(t *testing.T) {
	cfg := NewProjectConfig()
	cfg.Runtime = RuntimeConfig{Node: "20.19.4", Java: "17"}
	cfg.Android = AndroidConfig{
		Platforms:    StringList{"35"},
		SystemImages: []SystemImage{{APILevel: 35, Variant: "google_apis", Architecture: "arm64-v8a", Package: "system-images;android-35;google_apis;arm64-v8a"}},
	}
	path := filepath.Join(t.TempDir(), ProjectConfigFileName)
	if err := WriteProjectConfig(path, cfg, false); err != nil {
		t.Fatalf("WriteProjectConfig() error = %v", err)
	}
	loaded, err := LoadProjectConfig(path)
	if err != nil {
		t.Fatalf("LoadProjectConfig() error = %v", err)
	}
	if !reflect.DeepEqual(loaded.Android.SystemImages, cfg.Android.SystemImages) || loaded.Runtime != cfg.Runtime {
		t.Fatalf("round trip = %+v, want %+v", loaded, cfg)
	}
}

// schemaObject is the subset of JSON Schema used by aem.schema.json.
type schemaObject struct {
	AdditionalProperties *bool                   `json:"additionalProperties"`
	Properties           map[string]schemaObject `json:"properties"`
	Items                *schemaObject           `json:"items"`
}

func loadSchema(t *testing.T) schemaObject {
	t.Helper()
	data, err := os.ReadFile(filepath.Join("..", "..", "aem.schema.json"))
	if err != nil {
		t.Fatal(err)
	}
	var schema schemaObject
	if err := json.Unmarshal(data, &schema); err != nil {
		t.Fatalf("aem.schema.json is not valid JSON: %v", err)
	}
	return schema
}

func schemaKeys(object schemaObject) []string {
	keys := make([]string, 0, len(object.Properties))
	for key := range object.Properties {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	return keys
}

// jsonKeys returns the exported JSON field names of a struct type.
func jsonKeys(value any) []string {
	typ := reflect.TypeOf(value)
	var keys []string
	for i := 0; i < typ.NumField(); i++ {
		field := typ.Field(i)
		if !field.IsExported() {
			continue
		}
		name, _, _ := strings.Cut(field.Tag.Get("json"), ",")
		if name == "" || name == "-" {
			continue
		}
		keys = append(keys, name)
	}
	sort.Strings(keys)
	return keys
}

func sorted(values []string) []string {
	out := append([]string(nil), values...)
	sort.Strings(out)
	return out
}

// TestSchemaMatchesParser fails when aem.schema.json, the Go structs, and the
// keys the strict parser accepts drift apart.
func TestSchemaMatchesParser(t *testing.T) {
	schema := loadSchema(t)
	systemImages := schema.Properties["android"].Properties["systemImages"].Items
	if systemImages == nil {
		t.Fatal("schema android.systemImages has no items")
	}

	sections := []struct {
		name    string
		schema  schemaObject
		goType  any
		allowed []string
	}{
		{"(root)", schema, ProjectConfig{}, projectKeys},
		{"runtime", schema.Properties["runtime"], RuntimeConfig{}, runtimeKeys},
		{"android", schema.Properties["android"], AndroidConfig{}, androidKeys},
		{"android.systemImages[]", *systemImages, SystemImage{}, systemImageKeys},
		{"hooks", schema.Properties["hooks"], HooksConfig{}, hooksKeys},
	}
	for _, section := range sections {
		want := schemaKeys(section.schema)
		if len(want) == 0 {
			t.Fatalf("schema section %s has no properties", section.name)
		}
		if got := jsonKeys(section.goType); !reflect.DeepEqual(got, want) {
			t.Errorf("%s: Go struct keys = %q, schema properties = %q", section.name, got, want)
		}
		if got := sorted(section.allowed); !reflect.DeepEqual(got, want) {
			t.Errorf("%s: parser keys = %q, schema properties = %q", section.name, got, want)
		}
		if section.schema.AdditionalProperties == nil || *section.schema.AdditionalProperties {
			t.Errorf("%s: schema must set additionalProperties to false, as the parser rejects unknown keys", section.name)
		}
	}
}
