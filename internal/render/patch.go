package render

import (
	"fmt"
	"sort"
	"strings"

	"gopkg.in/yaml.v3"
)

// applyPatches merges a patch into each generated document of the matching
// kind. Editing yaml.Node preserves key order and comments that a map round
// trip would lose.
func applyPatches(body string, patches map[string]string, imageRef string) (string, error) {
	if len(patches) == 0 {
		return body, nil
	}

	docs := strings.Split(body, "\n---\n")
	for i, doc := range docs {
		if strings.TrimSpace(doc) == "" {
			continue
		}
		var root yaml.Node
		if err := yaml.Unmarshal([]byte(doc), &root); err != nil {
			return "", fmt.Errorf("parse generated document %d: %w", i+1, err)
		}
		if len(root.Content) == 0 {
			continue
		}
		patch, ok := patches[documentKind(&root)]
		if !ok {
			continue
		}

		var overlay yaml.Node
		text := strings.ReplaceAll(patch, ImagePlaceholder, imageRef)
		if err := yaml.Unmarshal([]byte(text), &overlay); err != nil {
			return "", fmt.Errorf("parse patch for kind %s: %w", documentKind(&root), err)
		}
		if len(overlay.Content) == 0 {
			continue
		}
		// Record the generated fields before mergeNodes replaces any
		// lists.
		before := containerFields(root.Content[0])
		mergeNodes(root.Content[0], overlay.Content[0])
		if err := checkNothingLost(documentKind(&root), before, containerFields(root.Content[0])); err != nil {
			return "", err
		}

		var b strings.Builder
		enc := yaml.NewEncoder(&b)
		// Match the two-space indent in the generated manifests.
		enc.SetIndent(2)
		if err := enc.Encode(root.Content[0]); err != nil {
			return "", fmt.Errorf("re-marshal %s: %w", documentKind(&root), err)
		}
		enc.Close()
		docs[i] = strings.TrimRight(b.String(), "\n")
	}
	// Restore the final newline that TrimRight removed.
	out := strings.Join(docs, "\n---\n")
	if !strings.HasSuffix(out, "\n") {
		out += "\n"
	}
	return out, nil
}

// containerFields returns the top-level keys of the first container, or nil if
// it finds no container mapping. Each generated pod starts with one container.
func containerFields(doc *yaml.Node) map[string]bool {
	// Deployment and CronJob nest their pod templates at different depths.
	for _, path := range [][]string{
		{"spec", "template", "spec", "containers"},
		{"spec", "jobTemplate", "spec", "template", "spec", "containers"},
	} {
		node := doc
		for _, key := range path {
			if node = mappingNode(node, key); node == nil {
				break
			}
		}
		if node == nil || node.Kind != yaml.SequenceNode || len(node.Content) == 0 {
			continue
		}
		first := node.Content[0]
		if first.Kind != yaml.MappingNode {
			continue
		}
		out := map[string]bool{}
		for i := 0; i+1 < len(first.Content); i += 2 {
			out[first.Content[i].Value] = true
		}
		return out
	}
	return nil
}

// checkNothingLost reports fields missing from the first container after a
// patch. It compares top-level keys when both versions have a container
// mapping. A patch that added DATABASE_URL to pokedex once replaced the
// containers list and dropped the image, blocking Argo CD sync.
func checkNothingLost(kind string, before, after map[string]bool) error {
	if before == nil || after == nil {
		return nil
	}
	var lost []string
	for field := range before {
		if !after[field] {
			lost = append(lost, field)
		}
	}
	if len(lost) == 0 {
		return nil
	}
	sort.Strings(lost)
	return fmt.Errorf(
		"the %s patch removed %s from the container.\n"+
			"  A patched list replaces the generated one rather than merging into it,\n"+
			"  so a patch naming `containers` has to restate every field it wants kept.\n"+
			"  For an environment variable, use `env:` in config.yaml instead - it merges.",
		kind, strings.Join(lost, ", "))
}

// documentKind reads the kind of a parsed document.
func documentKind(root *yaml.Node) string {
	if len(root.Content) == 0 {
		return ""
	}
	return mappingValue(root.Content[0], "kind")
}

func mappingValue(m *yaml.Node, key string) string {
	if m.Kind != yaml.MappingNode {
		return ""
	}
	for i := 0; i+1 < len(m.Content); i += 2 {
		if m.Content[i].Value == key {
			return m.Content[i+1].Value
		}
	}
	return ""
}

// mergeNodes overlays src onto dst in place. It merges mappings by key and
// appends new keys in source order. Sequences replace the whole list because
// the renderer has no field-specific merge keys.
func mergeNodes(dst, src *yaml.Node) {
	if dst.Kind != yaml.MappingNode || src.Kind != yaml.MappingNode {
		*dst = *src
		return
	}
	for i := 0; i+1 < len(src.Content); i += 2 {
		key, val := src.Content[i], src.Content[i+1]
		if existing := mappingNode(dst, key.Value); existing != nil {
			mergeNodes(existing, val)
			continue
		}
		dst.Content = append(dst.Content, key, val)
	}
}

// mappingNode returns the value node for key, or nil.
func mappingNode(m *yaml.Node, key string) *yaml.Node {
	for i := 0; i+1 < len(m.Content); i += 2 {
		if m.Content[i].Value == key {
			return m.Content[i+1]
		}
	}
	return nil
}

// PatchedKinds lists distinct resource kinds in sorted order for patch
// diagnostics.
func PatchedKinds(outs []Output) []string {
	seen := map[string]bool{}
	for _, o := range outs {
		for _, k := range documentKinds(o.Body) {
			seen[k] = true
		}
	}
	kinds := make([]string, 0, len(seen))
	for k := range seen {
		kinds = append(kinds, k)
	}
	sort.Strings(kinds)
	return kinds
}

// documentKinds lists kinds in document order. It recognises the separators
// the renderer writes and skips malformed documents. Use validManifest to
// check user-supplied streams.
func documentKinds(body string) []string {
	var kinds []string
	for _, doc := range strings.Split(body, "\n---\n") {
		var node map[string]any
		if yaml.Unmarshal([]byte(doc), &node) != nil {
			continue
		}
		if k, ok := node["kind"].(string); ok && k != "" {
			kinds = append(kinds, k)
		}
	}
	return kinds
}
