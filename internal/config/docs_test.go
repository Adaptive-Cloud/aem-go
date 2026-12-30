package config

import (
	"bytes"
	"os"
	"path/filepath"
	"regexp"
	"testing"
)

var jsonBlockPattern = regexp.MustCompile("(?s)```json\n(.*?)```")

// TestDocumentedConfigurationsLoad keeps the aem.json examples in the README
// and contributor guide valid under the strict parser.
func TestDocumentedConfigurationsLoad(t *testing.T) {
	for _, doc := range []string{"readme.md", "agents.md"} {
		data, err := os.ReadFile(filepath.Join("..", "..", doc))
		if err != nil {
			t.Fatal(err)
		}
		// Windows checkouts may convert the docs to CRLF line endings.
		data = bytes.ReplaceAll(data, []byte("\r\n"), []byte("\n"))
		blocks := jsonBlockPattern.FindAllSubmatch(data, -1)
		if len(blocks) == 0 {
			t.Fatalf("%s has no JSON examples", doc)
		}
		for index, block := range blocks {
			path := filepath.Join(t.TempDir(), ProjectConfigFileName)
			if err := os.WriteFile(path, block[1], 0o644); err != nil {
				t.Fatal(err)
			}
			if _, err := LoadProjectConfig(path); err != nil {
				t.Errorf("%s JSON example %d does not load: %v", doc, index+1, err)
			}
		}
	}
}
