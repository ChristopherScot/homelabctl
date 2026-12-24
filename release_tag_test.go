package main

import (
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"

	"github.com/ChristopherScot/homelabctl/internal/runtime"
)

// The release action creates a missing tag on the newest commit of the
// default branch, and main can move while the job builds. Each release job
// must push the tag on the commit it built before the release step runs.
func TestReleaseTagsTheCommitItBuilt(t *testing.T) {
	type workflow struct {
		steps []workflowStep
		dir   string
	}
	workflows := map[string]workflow{}
	for _, id := range runtime.Names() {
		r, err := runtime.Get(id)
		if err != nil {
			t.Fatalf("runtime %q: %v", id, err)
		}
		for repo, dir := range map[string]string{"standalone": "", "monorepo": "services/svc"} {
			p := runtime.Params{Name: "svc", Module: "github.com/o/svc", Owner: "o", PathFilter: dir}
			steps := releaseJobSteps(t, r.Artifacts(p).Workflow)
			if publishStep(steps) >= 0 {
				workflows[id+"/"+repo] = workflow{steps, dir}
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
	workflows["homelabctl"] = workflow{releaseJobSteps(t, string(own)), ""}

	for name, wf := range workflows {
		t.Run(name, func(t *testing.T) {
			gate, tag, release := gateTagAndRelease(t, wf.steps)
			if tag.If != release.If {
				t.Errorf("the tag step runs if %q but the release step runs if %q; "+
					"they must run together", tag.If, release.If)
			}

			// Check out the built commit. Then move main past it, as a merge
			// during the job does.
			tmp := t.TempDir()
			origin := filepath.Join(tmp, "origin.git")
			work := filepath.Join(tmp, "work")
			releaseGit(t, tmp, "init", "-q", "--bare", origin)
			releaseGit(t, tmp, "clone", "-q", origin, work)
			writeVersion(t, filepath.Join(work, wf.dir), "v1.2.3")
			releaseGit(t, work, "add", "-A")
			releaseGit(t, work, "commit", "-q", "-m", "built")
			built := releaseGit(t, work, "rev-parse", "HEAD")
			releaseGit(t, work, "push", "-q", "origin", "HEAD:refs/heads/main")
			releaseGit(t, work, "commit", "-q", "--allow-empty", "-m", "later merge")
			later := releaseGit(t, work, "rev-parse", "HEAD")
			releaseGit(t, work, "push", "-q", "origin", "HEAD:refs/heads/main")
			releaseGit(t, work, "checkout", "-q", "--detach", built)

			values := map[string]string{"github.token": "token"}
			outputs := filepath.Join(tmp, "gate-output")
			// gh exits nonzero and prints this body when no release exists.
			const ghNotFound = `gh() { echo '{"message":"Not Found","status":"404"}'; return 1; }` + "\n"
			if out, err := runWorkflowStep(t, work, gate, values, ghNotFound,
				"GITHUB_OUTPUT="+outputs, "GITHUB_REPOSITORY=o/svc", "GITHUB_SHA="+built,
			); err != nil {
				t.Fatalf("gate: %v\n%s", err, out)
			}
			written, err := os.ReadFile(outputs)
			if err != nil {
				t.Fatal(err)
			}
			for _, line := range strings.Split(strings.TrimSpace(string(written)), "\n") {
				k, v, _ := strings.Cut(line, "=")
				values["steps.gate.outputs."+k] = v
			}
			if values["steps.gate.outputs.go"] != "true" {
				t.Fatalf("the gate does not release a version that has no release:\n%s", written)
			}
			tagName, _ := release.With["tag_name"].(string)
			tagName = evaluateWorkflowExpr(t, tagName, values)
			if tagName == "" {
				t.Fatal("the release step names no tag")
			}

			pushTag := func() (string, error) {
				return runWorkflowStep(t, work, tag, values, "", "GITHUB_SHA="+built)
			}
			tagged := func() string {
				cmd := exec.Command("git", "rev-parse", "--verify", "--quiet", "refs/tags/"+tagName+"^{commit}")
				cmd.Dir = origin
				cmd.Env = releaseGitEnv()
				out, _ := cmd.Output()
				return strings.TrimSpace(string(out))
			}

			if out, err := pushTag(); err != nil {
				t.Fatalf("tag step: %v\n%s", err, out)
			}
			if got := tagged(); got != built {
				t.Fatalf("the release would publish %s on %q, but this job built %s", tagName, got, built)
			}

			if out, err := pushTag(); err != nil {
				t.Errorf("a rerun on the same commit fails to tag it: %v\n%s", err, out)
			}

			// Another run tagged this version on a later commit.
			releaseGit(t, work, "push", "-q", "--force", "origin", later+":refs/tags/"+tagName)
			if _, err := pushTag(); err == nil {
				t.Error("the tag step accepted a tag on another commit, so the release " +
					"would attach this build to that commit")
			}
			if got := tagged(); got != later {
				t.Errorf("the tag step moved a tag from another commit to %q", got)
			}
		})
	}
}

type workflowStep struct {
	ID               string            `yaml:"id"`
	If               string            `yaml:"if"`
	Uses             string            `yaml:"uses"`
	Env              map[string]string `yaml:"env"`
	With             map[string]any    `yaml:"with"`
	Run              string            `yaml:"run"`
	WorkingDirectory string            `yaml:"working-directory"`
}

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
	return wf.Jobs["release"].Steps
}

func publishStep(steps []workflowStep) int {
	for i, s := range steps {
		if strings.HasPrefix(s.Uses, "softprops/action-gh-release@") {
			return i
		}
	}
	return -1
}

// gateTagAndRelease returns the gate, the step that pushes the tag and the
// step that publishes the release. They must run in that order.
func gateTagAndRelease(t *testing.T, steps []workflowStep) (gate, tag, release workflowStep) {
	t.Helper()
	gateAt, tagAt, releaseAt := -1, -1, publishStep(steps)
	for i, s := range steps {
		switch s.ID {
		case "gate":
			gateAt = i
		case "tag":
			tagAt = i
		}
	}
	switch {
	case gateAt < 0:
		t.Fatal("the release job has no step with id gate")
	case releaseAt < 0:
		t.Fatal("the release job has no softprops/action-gh-release step")
	case tagAt < 0:
		t.Fatal("the release job has no step with id tag. The release action then " +
			"creates the tag on the newest commit of main, which can be a later merge " +
			"than the commit this job built")
	case !(gateAt < tagAt && tagAt < releaseAt):
		t.Fatalf("steps gate, tag and release are at %d, %d and %d; they must run in that order",
			gateAt, tagAt, releaseAt)
	}
	return steps[gateAt], steps[tagAt], steps[releaseAt]
}

// runWorkflowStep runs the step's script with the shell GitHub Actions uses,
// after it replaces expressions with values. The prelude goes before the
// script, for example to replace a command.
func runWorkflowStep(t *testing.T, checkout string, s workflowStep, values map[string]string, prelude string, env ...string) (string, error) {
	t.Helper()
	if s.Run == "" {
		t.Fatalf("step %q has no script", s.ID)
	}
	cmd := exec.Command("bash", "--noprofile", "--norc", "-eo", "pipefail", "-c",
		prelude+evaluateWorkflowExpr(t, s.Run, values))
	cmd.Dir = filepath.Join(checkout, s.WorkingDirectory)
	cmd.Env = append(releaseGitEnv(), env...)
	for k, v := range s.Env {
		cmd.Env = append(cmd.Env, k+"="+evaluateWorkflowExpr(t, v, values))
	}
	out, err := cmd.CombinedOutput()
	return string(out), err
}

var workflowExpr = regexp.MustCompile(`\$\{\{\s*(.*?)\s*\}\}`)

func evaluateWorkflowExpr(t *testing.T, s string, values map[string]string) string {
	t.Helper()
	return workflowExpr.ReplaceAllStringFunc(s, func(m string) string {
		key := workflowExpr.FindStringSubmatch(m)[1]
		v, ok := values[key]
		if !ok {
			t.Fatalf("no earlier step sets ${{ %s }}", key)
		}
		return v
	})
}

func writeVersion(t *testing.T, dir, version string) {
	t.Helper()
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "VERSION"), []byte(version+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
}

// releaseGitEnv leaves out the developer's git configuration, such as commit
// signing, and the variables of a GitHub Actions run that executes this test.
func releaseGitEnv() []string {
	return []string{
		"PATH=" + os.Getenv("PATH"), "HOME=" + os.Getenv("HOME"),
		"GIT_CONFIG_GLOBAL=" + os.DevNull, "GIT_CONFIG_NOSYSTEM=1",
		"GIT_AUTHOR_NAME=test", "GIT_AUTHOR_EMAIL=test@example.com",
		"GIT_COMMITTER_NAME=test", "GIT_COMMITTER_EMAIL=test@example.com",
	}
}

func releaseGit(t *testing.T, dir string, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", args...)
	cmd.Dir = dir
	cmd.Env = releaseGitEnv()
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %s: %v\n%s", strings.Join(args, " "), err, out)
	}
	return strings.TrimSpace(string(out))
}
