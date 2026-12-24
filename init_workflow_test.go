package main

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"

	"github.com/ChristopherScot/homelabctl/internal/runtime"
)

func TestMonorepoWorkflowRunsOnItsOwnPullRequest(t *testing.T) {
	const name = "svc"
	self := ".github/workflows/" + name + ".yaml"

	for _, runtimeID := range runtime.Names() {
		for _, noSpec := range []bool{false, true} {
			label := runtimeID
			if noSpec {
				label += "-no-spec"
			}
			t.Run(label, func(t *testing.T) {
				t.Chdir(t.TempDir())

				o := initOpts{
					name: name, runtimeID: runtimeID, noSpec: noSpec,
					owner: "o", parentRepo: "mono",
					localOnly: true, yes: true, skipTidy: true,
				}
				if err := runInit(o); err != nil {
					t.Fatalf("runInit = %v", err)
				}

				body, err := os.ReadFile(filepath.Join("mono", filepath.FromSlash(self)))
				if err != nil {
					t.Fatalf("monorepo init wrote no workflow at the repository root: %v", err)
				}
				var wf struct {
					On   map[string]map[string]any `yaml:"on"`
					Jobs struct {
						Changes struct {
							Steps []struct {
								Env map[string]string `yaml:"env"`
							} `yaml:"steps"`
						} `yaml:"changes"`
					} `yaml:"jobs"`
				}
				if err := yaml.Unmarshal(body, &wf); err != nil {
					t.Fatalf("workflow is not YAML: %v", err)
				}
				for _, event := range []string{"push", "pull_request"} {
					if _, ok := wf.On[event]["paths"]; ok {
						t.Errorf("on.%s has a path filter, so a required check from this workflow can stay pending", event)
					}
				}

				var own []string
				for _, s := range wf.Jobs.Changes.Steps {
					if v, ok := s.Env["OWN"]; ok {
						own = strings.Fields(v)
					}
				}
				for _, want := range []string{"services/" + name, self} {
					if !slices.Contains(own, want) {
						t.Errorf("the changes job's OWN paths %q leave out %s, so a pull request that edits only it skips the service", own, want)
					}
				}
			})
		}
	}
}
