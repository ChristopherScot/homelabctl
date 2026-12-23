package config

import (
	"fmt"
	"os"
	"path/filepath"
)

// SchemaFileName names the editor schema referenced by config.yaml.
const SchemaFileName = "config.schema.json"

// WriteSchema creates or refreshes the editor's copy of [Schema] in dir. It
// replaces local edits but skips an identical file. [Load] uses the embedded
// schema.
func WriteSchema(dir string) error {
	path := filepath.Join(dir, SchemaFileName)
	if current, err := os.ReadFile(path); err == nil && string(current) == Schema {
		return nil
	}
	if err := os.WriteFile(path, []byte(Schema), 0o644); err != nil {
		return fmt.Errorf("writing %s: %w", path, err)
	}
	return nil
}
