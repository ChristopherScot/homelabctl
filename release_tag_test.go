package main

import (
	"os"
	"regexp"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"

	"github.com/ChristopherScot/homelabctl/internal/runtime"
)

// pushBuiltTag pushes the tag on the commit that the job checked out. A plain
// push does not move a tag that is already on another commit.
const pushBuiltTag = `git push origin "HEAD:refs/tags/$TAG"`

var gateOutput = regexp.MustCompile(`^\$\{\{\s*steps\.gate\.outputs\.([\w-]+)\s*\}\}$`)

// If the tag does not exist, GitHub creates it when the release action
// publishes its draft, on the newest commit of the default branch. That
// branch can move while the job builds, so each release job must push the
// tag on the commit it built before the release step runs.
func TestReleaseTagsTheCommitItBuilt(t *testing.T) {
	workflows := map[string]string{}
	for _, id := range runtime.Names() {
		r, err := runtime.Get(id)
		if err != nil {
			t.Fatalf("runtime %q: %v", id, err)
		}
		for repo, dir := range map[string]string{"standalone": "", "monorepo": "services/svc"} {
			p := runtime.Params{Name: "svc", Module: "github.com/o/svc", Owner: "o", PathFilter: dir}
			body := r.Artifacts(p).Workflow
			if publishStep(releaseJobSteps(t, body)) >= 0 {
				workflows[id+"/"+repo] = body
			}
		}
	}
	if len(workflows) == 0 {
		t.Fatal("no runtime workflow publishes a release, so this test checks nothing")
	}
	own, err := os.ReadFile(".github/workflows/build.yaml")
	if err != nil {
		t.Fatal(err)
	}
	workflows["homelabctl"] = string(own)

	for name, body := range workflows {
		t.Run(name, func(t *testing.T) {
			steps := releaseJobSteps(t, body)
			gateAt, tagAt, releaseAt := -1, -1, publishStep(steps)
			for i, s := range steps {
				switch {
				case s.ID == "gate":
					gateAt = i
				case strings.TrimSpace(s.Run) == pushBuiltTag:
					tagAt = i
				}
			}
			switch {
			case gateAt < 0:
				t.Fatal("the release job has no step with id gate")
			case releaseAt < 0:
				t.Fatal("the release job has no softprops/action-gh-release step")
			case tagAt < 0:
				t.Fatalf("no step in the release job runs exactly %s. GitHub then creates the tag "+
					"when the release is published, on the newest commit of main, which can be "+
					"a later merge than the commit this job built", pushBuiltTag)
			case !(gateAt < tagAt && tagAt < releaseAt):
				t.Fatalf("the gate, the tag step and the release step are steps %d, %d and %d; "+
					"they must run in that order", gateAt, tagAt, releaseAt)
			}
			gate, tag, release := steps[gateAt], steps[tagAt], steps[releaseAt]

			if tag.If != release.If {
				t.Errorf("the tag step runs if %q but the release step runs if %q; "+
					"they must run together", tag.If, release.If)
			}
			tagName, _ := release.With["tag_name"].(string)
			if tag.Env["TAG"] != tagName {
				t.Errorf("the tag step pushes TAG %q but the release step publishes tag_name %q",
					tag.Env["TAG"], tagName)
			}
			m := gateOutput.FindStringSubmatch(tag.Env["TAG"])
			if m == nil {
				t.Fatalf("TAG is %q; it must be one gate output, ${{ steps.gate.outputs.<name> }}",
					tag.Env["TAG"])
			}
			writes := regexp.MustCompile(`(?m)^\s*echo "` + regexp.QuoteMeta(m[1]) +
				`=[^"]*" >> "?\$GITHUB_OUTPUT"?\s*$`)
			if !writes.MatchString(gate.Run) {
				t.Errorf("the gate does not write %s to $GITHUB_OUTPUT, so the tag step pushes an empty tag", m[1])
			}
		})
	}
}

type workflowStep struct {
	ID   string            `yaml:"id"`
	If   string            `yaml:"if"`
	Uses string            `yaml:"uses"`
	Env  map[string]string `yaml:"env"`
	With map[string]any    `yaml:"with"`
	Run  string            `yaml:"run"`
}

// releaseJobSteps returns the steps of the job that publishes the release,
// whatever that job is called, or nil if no job publishes one.
func releaseJobSteps(t *testing.T, workflow string) []workflowStep {
	t.Helper()
	var wf struct {
		Jobs map[string]struct {
			Steps []workflowStep `yaml:"steps"`
		} `yaml:"jobs"`
	}
	if err := yaml.Unmarshal([]byte(workflow), &wf); err != nil {
		t.Fatalf("the workflow is not YAML: %v", err)
	}
	for _, job := range wf.Jobs {
		if publishStep(job.Steps) >= 0 {
			return job.Steps
		}
	}
	return nil
}

func publishStep(steps []workflowStep) int {
	for i, s := range steps {
		if strings.HasPrefix(s.Uses, "softprops/action-gh-release@") {
			return i
		}
	}
	return -1
}
