package config

import (
	"fmt"
	"os"
	"path/filepath"
)

// SchemaFileName names the editor copy of [Schema] beside config.yaml.
const SchemaFileName = "config.schema.json"

// WriteSchema refreshes the editor copy in dir, replacing local edits. [Load]
// always uses the embedded [Schema].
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
