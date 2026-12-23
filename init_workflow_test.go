package main

import (
	"os"
	"path/filepath"
	"slices"
	"testing"

	"gopkg.in/yaml.v3"

	"github.com/ChristopherScot/homelabctl/internal/runtime"
)

// A workflow-only change should run on its own pull request. Compare the push
// and pull_request filters in the workflow that init writes at the monorepo
// root.
func TestMonorepoWorkflowRunsOnItsOwnPullRequest(t *testing.T) {
	const name = "svc"
	self := ".github/workflows/" + name + ".yaml"

	// A runtime can use a different workflow when the project has no spec.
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
					On struct {
						Push        struct{ Paths []string } `yaml:"push"`
						PullRequest struct{ Paths []string } `yaml:"pull_request"`
					} `yaml:"on"`
				}
				if err := yaml.Unmarshal(body, &wf); err != nil {
					t.Fatalf("workflow is not YAML: %v", err)
				}
				push, pr := wf.On.Push.Paths, wf.On.PullRequest.Paths

				if len(push) == 0 {
					t.Fatal("push has no path filter, so this test checks nothing; " +
						"see TestMonorepoWorkflowIsPathFiltered")
				}
				if !slices.Contains(pr, self) {
					t.Errorf("pull_request paths %q leave out %s, so a PR that edits only the workflow does not run it", pr, self)
				}
				if !slices.Equal(slices.Sorted(slices.Values(push)), slices.Sorted(slices.Values(pr))) {
					t.Errorf("push paths %q and pull_request paths %q differ: a change to what only push lists is first run after it merges", push, pr)
				}
			})
		}
	}
}
