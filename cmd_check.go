package main

import (
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"sort"
	"strings"

	"github.com/ChristopherScot/homelabctl/internal/config"
	"github.com/ChristopherScot/homelabctl/internal/render"
	"github.com/spf13/cobra"
	"gopkg.in/yaml.v3"
)

var changeme = regexp.MustCompile(`CHANGEME`)

func checkCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "check [dir]",
		Short: "check deploy manifests and the API spec",
		Long: `Check kustomization.yaml for missing, duplicate or unlisted resources.
Scan generated YAML for syntax errors, CHANGEME placeholders and
image tags that look like abbreviated Git hashes. If kubectl lists
External Secrets resources, check the renderer's API version.

Run from the service directory to check openapi.yml. Go services also
check version fields in existing clients. A directory argument changes
where check looks for manifests. It still reads the spec in the current
directory.`,
		Args: cobra.MaximumNArgs(1),
		RunE: func(_ *cobra.Command, args []string) error {
			if len(args) > 0 {
				return runCheck(args[0])
			}
			cfgPath, err := findConfig()
			if err != nil {
				return err
			}
			c, err := config.Load(cfgPath)
			if err != nil {
				return err
			}
			return runCheck(deployDir(cfgPath, c))
		},
	}
}

// manifestDir descends only if exactly one child contains kustomization.yaml.
// Otherwise it returns dir.
func manifestDir(dir string) string {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return dir
	}
	var found string
	for _, e := range entries {
		if !e.IsDir() {
			continue
		}
		if _, err := os.Stat(filepath.Join(dir, e.Name(), "kustomization.yaml")); err != nil {
			continue
		}
		if found != "" {
			return dir
		}
		found = filepath.Join(dir, e.Name())
	}
	if found != "" {
		return found
	}
	return dir
}

// An unsupported External Secrets API can stop rotation while pods keep using
// the old Secret. Skip discovery when kubectl has no results so CI can run
// offline.
func checkESOVersion(add func(string, ...any)) {
	out, err := exec.Command("kubectl", "api-resources",
		"--api-group=external-secrets.io",
		"--no-headers", "-o", "wide").Output()
	if err != nil || len(strings.TrimSpace(string(out))) == 0 {
		return
	}
	// Match whole fields so v1 cannot match v1beta1.
	for _, line := range strings.Split(string(out), "\n") {
		for _, f := range strings.Fields(line) {
			if f == render.ESOAPIVersion {
				return
			}
		}
	}
	add("the cluster does not serve %s, which every rendered ExternalSecret declares.\n"+
		"    upgrading External Secrets means changing render.ESOAPIVersion and "+
		"re-rendering every service", render.ESOAPIVersion)
}

func manifestFiles(dir string) ([]string, error) {
	var out []string
	err := filepath.WalkDir(dir, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() || !isYAML(d.Name()) {
			return nil
		}
		rel, err := filepath.Rel(dir, p)
		if err != nil {
			return err
		}
		out = append(out, rel)
		return nil
	})
	sort.Strings(out)
	return out, err
}

func isYAML(name string) bool {
	return strings.HasSuffix(name, ".yaml") || strings.HasSuffix(name, ".yml")
}

// Argo CD skips unlisted files. A missing or duplicate resource can block the
// whole sync.
func checkResources(dir, kustomization string, add func(string, ...any)) {
	var k struct {
		Resources []string `yaml:"resources"`
	}
	if err := yaml.Unmarshal([]byte(kustomization), &k); err != nil {
		return // runCheck checks YAML syntax separately
	}

	listed := map[string]int{}
	for _, r := range k.Resources {
		listed[r]++
	}
	for name, n := range listed {
		if n > 1 {
			add("kustomization.yaml lists %s %d times; kustomize refuses a duplicate resource", name, n)
		}
		if _, err := os.Stat(filepath.Join(dir, name)); err != nil {
			add("kustomization.yaml lists %s, which is not in %s - the whole app fails to sync", name, dir)
		}
	}

	found, err := manifestFiles(dir)
	if err != nil {
		return
	}
	for _, rel := range found {
		if rel == "kustomization.yaml" {
			continue
		}
		if listed[rel] == 0 {
			add("%s is in %s but not listed in kustomization.yaml, so Argo never applies it",
				rel, dir)
		}
	}
}

var imagesBlock = regexp.MustCompile(`(?m)^images:`)

func runCheck(dir string) error {

	var problems []string
	add := func(f string, a ...any) { problems = append(problems, fmt.Sprintf(f, a...)) }

	if _, err := os.Stat(dir); err != nil {
		return fmt.Errorf("no %s/ directory", dir)
	}
	dir = manifestDir(dir)

	checkESOVersion(add)

	kPath := filepath.Join(dir, "kustomization.yaml")
	kb, err := os.ReadFile(kPath)
	if err == nil {
		checkResources(dir, string(kb), add)
	}
	switch {
	case err != nil:
		add("%s is missing - argocd-image-updater will silently skip this app and it will stay on a stale image", kPath)
	case !imagesBlock.Match(kb):
		add("%s has no `images:` block", kPath)
	}

	checkSpec(".", add)

	names, err := manifestFiles(dir)
	if err != nil {
		return err
	}
	for _, rel := range names {
		// Check paths under manifests/ but leave the contents alone. A user
		// ConfigMap can contain CHANGEME.
		if strings.HasPrefix(rel, render.ManifestDir+"/") {
			continue
		}
		p := filepath.Join(dir, rel)
		b, err := os.ReadFile(p)
		if err != nil {
			return err
		}
		// Split documents with the decoder. A literal separator misses CRLF
		// and trailing spaces.
		dec := yaml.NewDecoder(strings.NewReader(string(b)))
		for i := 1; ; i++ {
			var doc any
			err := dec.Decode(&doc)
			if errors.Is(err, io.EOF) {
				break
			}
			if err != nil {
				add("%s: document %d is not valid YAML: %v", p, i, err)
				break
			}
		}
		for i, line := range strings.Split(string(b), "\n") {
			if changeme.MatchString(line) {
				add("%s:%d still contains a CHANGEME placeholder", p, i+1)
			}
			if ref, ok := config.ImageRefInLine(line); ok && config.IsAbbreviatedSHA(ref) {
				add("%s:%d image tag looks like an abbreviated SHA; registry tags are full 40-char SHAs", p, i+1)
			}
		}
	}

	if len(problems) > 0 {
		return fmt.Errorf("%d problem(s) in %s:\n  - %s",
			len(problems), dir, strings.Join(problems, "\n  - "))
	}
	fmt.Println("deploy manifests OK")
	return nil
}
