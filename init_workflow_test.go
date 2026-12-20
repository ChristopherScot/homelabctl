package main

import (
	"os"
	"path/filepath"
	"slices"
	"testing"

	"gopkg.in/yaml.v3"

	"github.com/ChristopherScot/homelabctl/internal/runtime"
)

// A pull request must run a monorepo service's workflow on everything a
// merge to main would run it on. A path only push lists is a change that
// reaches main without having run on its PR - and the workflow file is
// the change that most needs it, since nothing else tests an edit to CI.
//
// Read from the file init writes, at the repository root where GitHub
// looks, rather than from Artifacts(): that is what a service ends up
// with, and the specless go-service renders a different template.
func TestMonorepoWorkflowRunsOnItsOwnPullRequest(t *testing.T) {
	type variant struct {
		runtime string
		noSpec  bool
	}
	var variants []variant
	for _, name := range runtime.Names() {
		variants = append(variants, variant{runtime: name})
	}
	variants = append(variants, variant{runtime: "go-service", noSpec: true})

	for _, v := range variants {
		label := v.runtime
		if v.noSpec {
			label += "/no-spec"
		}
		t.Run(label, func(t *testing.T) {
			dir := t.TempDir()
			wd, err := os.Getwd()
			if err != nil {
				t.Fatal(err)
			}
			if err := os.Chdir(dir); err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = os.Chdir(wd) })

			o := initOpts{
				name: "svc", runtimeID: v.runtime, noSpec: v.noSpec,
				owner: "o", parentRepo: "mono",
				localOnly: true, yes: true, skipTidy: true,
			}
			if err := runInit(o); err != nil {
				t.Fatalf("runInit = %v", err)
			}

			body, err := os.ReadFile(filepath.Join("mono", ".github", "workflows", "svc.yaml"))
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
			if self := ".github/workflows/svc.yaml"; !slices.Contains(pr, self) {
				t.Errorf("pull_request paths %q leave out %s, so a PR that edits only the workflow does not run it", pr, self)
			}
			if !slices.Equal(slices.Sorted(slices.Values(push)), slices.Sorted(slices.Values(pr))) {
				t.Errorf("push paths %q and pull_request paths %q differ: a change to what only push lists is first run after it merges", push, pr)
			}
		})
	}
}
