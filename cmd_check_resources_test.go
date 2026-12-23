package main

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// A stale kustomization.yaml can omit a new manifest or keep a reference to a
// file the service removed.
func TestCheckResourcesCrossReferences(t *testing.T) {
	const k = `apiVersion: kustomize.config.k8s.io/v1beta1
kind: Kustomization
resources:
  - deployment.yaml
  - service.yaml
`
	for _, tc := range []struct {
		name    string
		files   []string
		kust    string
		wantSub string
	}{
		{
			name:    "a manifest nothing lists is never applied",
			files:   []string{"deployment.yaml", "service.yaml", "db.yaml"},
			kust:    k,
			wantSub: "db.yaml is in",
		},
		{
			name:    "a .yml manifest counts too",
			files:   []string{"deployment.yaml", "service.yaml", "db.yml"},
			kust:    k,
			wantSub: "db.yml is in",
		},
		{
			name:    "a listed file that is absent fails the sync",
			files:   []string{"deployment.yaml"},
			kust:    k,
			wantSub: "lists service.yaml, which is not in",
		},
		{
			name:    "a duplicate entry makes kustomize refuse the directory",
			files:   []string{"deployment.yaml", "service.yaml"},
			kust:    k + "  - service.yaml\n",
			wantSub: "2 times",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			for _, f := range tc.files {
				body := "apiVersion: v1\nkind: ConfigMap\nmetadata:\n  name: x\n"
				if err := os.WriteFile(filepath.Join(dir, f), []byte(body), 0o644); err != nil {
					t.Fatal(err)
				}
			}
			if err := os.WriteFile(filepath.Join(dir, "kustomization.yaml"), []byte(tc.kust), 0o644); err != nil {
				t.Fatal(err)
			}

			var problems []string
			checkResources(dir, tc.kust, func(f string, a ...any) {
				problems = append(problems, strings.TrimSpace(fmt.Sprintf(f, a...)))
			})

			joined := strings.Join(problems, "\n")
			if !strings.Contains(joined, tc.wantSub) {
				t.Errorf("no problem mentioning %q; got:\n%s", tc.wantSub, joined)
			}
		})
	}
}

func TestCheckResourcesQuietWhenConsistent(t *testing.T) {
	dir := t.TempDir()
	const k = `resources:
  - deployment.yaml
  - service.yaml
`
	for _, f := range []string{"deployment.yaml", "service.yaml"} {
		if err := os.WriteFile(filepath.Join(dir, f),
			[]byte("apiVersion: v1\nkind: ConfigMap\nmetadata:\n  name: x\n"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(dir, "kustomization.yaml"), []byte(k), 0o644); err != nil {
		t.Fatal(err)
	}

	var problems []string
	checkResources(dir, k, func(f string, a ...any) {
		problems = append(problems, fmt.Sprintf(f, a...))
	})
	if len(problems) != 0 {
		t.Errorf("a consistent directory reported problems: %v", problems)
	}
}

// The manifests/ directory keeps user files separate from generated files. The
// resource check still has to find an unlisted file there.
func TestCheckResourcesLooksInsideSubdirectories(t *testing.T) {
	dir := t.TempDir()
	if err := os.MkdirAll(filepath.Join(dir, "manifests"), 0o755); err != nil {
		t.Fatal(err)
	}
	const body = "apiVersion: v1\nkind: ConfigMap\nmetadata:\n  name: x\n"
	for _, f := range []string{"deployment.yaml", "manifests/db.yaml", "manifests/orphan.yaml"} {
		if err := os.WriteFile(filepath.Join(dir, f), []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	const k = `resources:
  - deployment.yaml
  - manifests/db.yaml
`
	if err := os.WriteFile(filepath.Join(dir, "kustomization.yaml"), []byte(k), 0o644); err != nil {
		t.Fatal(err)
	}

	var problems []string
	checkResources(dir, k, func(f string, a ...any) {
		problems = append(problems, fmt.Sprintf(f, a...))
	})

	joined := strings.Join(problems, "\n")
	if !strings.Contains(joined, "manifests/orphan.yaml") {
		t.Errorf("a manifest nested in a subdirectory went unseen; got:\n%s", joined)
	}
	if strings.Contains(joined, "manifests/db.yaml") {
		t.Errorf("a correctly listed nested manifest was reported:\n%s", joined)
	}
}

// The resource check compares paths. A placeholder in a user-supplied
// ConfigMap has no bearing on whether the Kustomization lists it.
func TestContentChecksSkipHandWrittenManifests(t *testing.T) {
	dir := t.TempDir()
	if err := os.MkdirAll(filepath.Join(dir, "manifests"), 0o755); err != nil {
		t.Fatal(err)
	}
	const hand = "apiVersion: v1\nkind: ConfigMap\nmetadata:\n  name: db\ndata:\n  note: CHANGEME\n"
	if err := os.WriteFile(filepath.Join(dir, "manifests", "db.yaml"), []byte(hand), 0o644); err != nil {
		t.Fatal(err)
	}
	const k = "resources:\n  - manifests/db.yaml\n"
	if err := os.WriteFile(filepath.Join(dir, "kustomization.yaml"), []byte(k), 0o644); err != nil {
		t.Fatal(err)
	}

	var problems []string
	checkResources(dir, k, func(f string, a ...any) {
		problems = append(problems, fmt.Sprintf(f, a...))
	})
	if len(problems) != 0 {
		t.Errorf("a correctly listed hand-written manifest was reported: %v", problems)
	}
}
