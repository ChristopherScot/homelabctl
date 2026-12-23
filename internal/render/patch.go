package render

import (
	"fmt"
	"sort"
	"strings"

	"gopkg.in/yaml.v3"
)

// Merge patches into yaml.Node trees to preserve key order and comments.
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
		before := containerFields(root.Content[0])
		mergeNodes(root.Content[0], overlay.Content[0])
		if err := checkNothingLost(documentKind(&root), before, containerFields(root.Content[0])); err != nil {
			return "", err
		}

		var b strings.Builder
		enc := yaml.NewEncoder(&b)
		enc.SetIndent(2)
		if err := enc.Encode(root.Content[0]); err != nil {
			return "", fmt.Errorf("re-marshal %s: %w", documentKind(&root), err)
		}
		enc.Close()
		docs[i] = strings.TrimRight(b.String(), "\n")
	}
	out := strings.Join(docs, "\n---\n")
	if !strings.HasSuffix(out, "\n") {
		out += "\n"
	}
	return out, nil
}

// Each generated pod starts with one container. Compare only its top-level
// fields.
func containerFields(doc *yaml.Node) map[string]bool {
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

// Adding DATABASE_URL via a containers patch once erased the pokedex image
// and blocked Argo CD sync.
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

// mergeNodes merges maps in source order. Lists replace the original because
// we have no field-specific merge keys.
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

// documentKinds assumes renderer output and skips malformed documents.
// Validate user input with validManifest first.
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
