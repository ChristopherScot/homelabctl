package runtime

import (
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"
)

// The tag job is where a spec-first service releases both of its clients:
// the tag it pushes is the Go module's version, and the publish.yaml run
// it starts is the npm release. So these tests run the job's own shell
// steps, as rendered, against a real git remote - a string match on the
// template would pass for a tag Go cannot resolve.
func TestTagJobReleasesBothClients(t *testing.T) {
	for _, tc := range []struct {
		name       string
		pathFilter string
		module     string
		wantTag    string
	}{
		{"single repo", "", "github.com/o/svc", "v0.2.0"},
		// Go resolves a version of a module in a subdirectory only from a
		// tag prefixed with that directory.
		{"monorepo", "services/svc", "github.com/o/repo/services/svc", "services/svc/v0.2.0"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p := testParams()
			p.PathFilter = tc.pathFilter
			p.Module = tc.module
			r, err := Get("go-service")
			if err != nil {
				t.Fatal(err)
			}
			a := r.Artifacts(p)
			job := renderedJob(t, a.Workflow, "tag")

			if job.Permissions["actions"] != "write" {
				t.Errorf("tag job permissions = %v; starting publish.yaml needs actions: write", job.Permissions)
			}

			origin, work := repoWithSpec(t, tc.pathFilter, "0.2.0")
			gh := runJob(t, job, work)
			if got := remoteTags(t, origin); len(got) != 1 || got[0] != tc.wantTag {
				t.Fatalf("tags on origin = %q, want [%q]", got, tc.wantTag)
			}
			// The tag's own name: GitHub documents a dispatch's ref as "a
			// branch or tag name", and nothing about refs/tags/<name>.
			want := "workflow run publish.yaml --ref " + tc.wantTag
			if len(gh) != 1 || gh[0] != want {
				t.Fatalf("gh calls = %q, want [%q]", gh, want)
			}

			// Again, as the next push to main would: the tag stays as it
			// is, and publish.yaml is started again so a dispatch that
			// failed last time is retried.
			gh = runJob(t, job, work)
			if got := remoteTags(t, origin); len(got) != 1 || got[0] != tc.wantTag {
				t.Fatalf("second run: tags on origin = %q, want [%q]", got, tc.wantTag)
			}
			if len(gh) != 1 || gh[0] != want {
				t.Fatalf("second run: gh calls = %q, want [%q]", gh, want)
			}

			// The dispatched workflow has to accept the dispatch, and a
			// person pushing the same tag by hand has to start it too.
			pub := renderedOn(t, a.PublishWorkflow)
			if _, ok := pub["workflow_dispatch"]; !ok {
				t.Error("publish.yaml has no workflow_dispatch trigger to start")
			}
			if !tagTriggers(t, pub, tc.wantTag) {
				t.Errorf("publish.yaml's tag patterns do not match %q", tc.wantTag)
			}
		})
	}
}

type workflowStep struct {
	ID   string            `yaml:"id"`
	Uses string            `yaml:"uses"`
	Run  string            `yaml:"run"`
	Env  map[string]string `yaml:"env"`
}

type workflowJob struct {
	Permissions map[string]string `yaml:"permissions"`
	Steps       []workflowStep    `yaml:"steps"`
}

func renderedJob(t *testing.T, workflow, name string) workflowJob {
	t.Helper()
	var wf struct {
		Jobs map[string]workflowJob `yaml:"jobs"`
	}
	if err := yaml.Unmarshal([]byte(workflow), &wf); err != nil {
		t.Fatalf("workflow is not YAML: %v", err)
	}
	job, ok := wf.Jobs[name]
	if !ok {
		t.Fatalf("workflow has no %q job", name)
	}
	return job
}

func renderedOn(t *testing.T, workflow string) map[string]yaml.Node {
	t.Helper()
	var wf struct {
		On map[string]yaml.Node `yaml:"on"`
	}
	if err := yaml.Unmarshal([]byte(workflow), &wf); err != nil {
		t.Fatalf("workflow is not YAML: %v", err)
	}
	return wf.On
}

// tagTriggers applies GitHub's tag filter, where * stops at a slash -
// the same rule as path.Match.
func tagTriggers(t *testing.T, on map[string]yaml.Node, tag string) bool {
	t.Helper()
	push, ok := on["push"]
	if !ok {
		return false
	}
	var filter struct {
		Tags []string `yaml:"tags"`
	}
	if err := push.Decode(&filter); err != nil {
		t.Fatal(err)
	}
	for _, pattern := range filter.Tags {
		if ok, _ := path.Match(pattern, tag); ok {
			return true
		}
	}
	return false
}

// repoWithSpec is a clone of a bare origin, holding one commit with an
// openapi.yml at the service's path - what actions/checkout leaves.
func repoWithSpec(t *testing.T, pathFilter, version string) (origin, work string) {
	t.Helper()
	dir := t.TempDir()
	origin = filepath.Join(dir, "origin.git")
	work = filepath.Join(dir, "work")
	git(t, dir, "init", "-q", "--bare", origin)
	git(t, dir, "clone", "-q", origin, work)
	spec := filepath.Join(work, pathFilter, "openapi.yml")
	if err := os.MkdirAll(filepath.Dir(spec), 0o755); err != nil {
		t.Fatal(err)
	}
	body := "openapi: 3.1.0\ninfo:\n  title: svc\n  version: " + version + "\npaths: {}\n"
	if err := os.WriteFile(spec, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
	git(t, work, "add", ".")
	git(t, work, "commit", "-q", "-m", "spec")
	git(t, work, "push", "-q", "origin", "HEAD:refs/heads/main")
	return origin, work
}

func remoteTags(t *testing.T, origin string) []string {
	t.Helper()
	out := git(t, origin, "tag", "--list")
	return strings.Fields(out)
}

// runJob runs every `run:` step of job in work, the way a runner does:
// bash -eo pipefail, GITHUB_OUTPUT per step, and step outputs available
// to later steps' env through ${{ steps.<id>.outputs.<name> }}. `gh` is
// a stub that records its arguments, and they are what this returns.
func runJob(t *testing.T, job workflowJob, work string) []string {
	t.Helper()
	dir := t.TempDir()
	bin := filepath.Join(dir, "bin")
	if err := os.MkdirAll(bin, 0o755); err != nil {
		t.Fatal(err)
	}
	ghLog := filepath.Join(dir, "gh.log")
	stub := "#!/bin/sh\n" +
		"[ -n \"$GH_TOKEN\" ] || { echo 'gh: GH_TOKEN is not set' >&2; exit 4; }\n" +
		"echo \"$*\" >> \"$GH_LOG\"\n"
	if err := os.WriteFile(filepath.Join(bin, "gh"), []byte(stub), 0o755); err != nil {
		t.Fatal(err)
	}

	outputs := map[string]map[string]string{}
	expr := regexp.MustCompile(`\$\{\{\s*([^}]+?)\s*\}\}`)
	expand := func(s string) string {
		return expr.ReplaceAllStringFunc(s, func(m string) string {
			ref := expr.FindStringSubmatch(m)[1]
			if ref == "github.token" {
				return "test-token"
			}
			if parts := strings.Split(ref, "."); len(parts) == 4 && parts[0] == "steps" && parts[2] == "outputs" {
				return outputs[parts[1]][parts[3]]
			}
			t.Fatalf("test runner cannot evaluate ${{ %s }}", ref)
			return ""
		})
	}

	for i, step := range job.Steps {
		if step.Run == "" {
			continue
		}
		script := filepath.Join(dir, "step.sh")
		if err := os.WriteFile(script, []byte(expand(step.Run)), 0o644); err != nil {
			t.Fatal(err)
		}
		out := filepath.Join(dir, "output")
		if err := os.WriteFile(out, nil, 0o644); err != nil {
			t.Fatal(err)
		}
		cmd := exec.Command("bash", "--noprofile", "--norc", "-eo", "pipefail", script)
		cmd.Dir = work
		cmd.Env = append(isolatedGitEnv(),
			"PATH="+bin+string(os.PathListSeparator)+os.Getenv("PATH"),
			"GH_LOG="+ghLog,
			"GITHUB_OUTPUT="+out,
			"GITHUB_REPOSITORY=o/repo",
		)
		for k, v := range step.Env {
			cmd.Env = append(cmd.Env, k+"="+expand(v))
		}
		if b, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("step %d (%s) failed: %v\n%s", i, step.ID, err, b)
		}
		if step.ID != "" {
			outputs[step.ID] = readOutputs(t, out)
		}
	}

	b, err := os.ReadFile(ghLog)
	if os.IsNotExist(err) {
		return nil
	}
	if err != nil {
		t.Fatal(err)
	}
	return strings.Split(strings.TrimRight(string(b), "\n"), "\n")
}

func readOutputs(t *testing.T, file string) map[string]string {
	t.Helper()
	b, err := os.ReadFile(file)
	if err != nil {
		t.Fatal(err)
	}
	got := map[string]string{}
	for _, line := range strings.Split(string(b), "\n") {
		if k, v, ok := strings.Cut(line, "="); ok {
			got[k] = v
		}
	}
	return got
}

func git(t *testing.T, dir string, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", args...)
	cmd.Dir = dir
	cmd.Env = isolatedGitEnv()
	b, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %s: %v\n%s", strings.Join(args, " "), err, b)
	}
	return string(b)
}

// isolatedGitEnv keeps the developer's own git config - signing, hooks,
// a default branch name - out of a test that only wants plain git.
func isolatedGitEnv() []string {
	env := []string{
		"HOME=" + os.TempDir(),
		"GIT_CONFIG_GLOBAL=" + os.DevNull,
		"GIT_CONFIG_NOSYSTEM=1",
		"GIT_AUTHOR_NAME=test", "GIT_AUTHOR_EMAIL=test@example.com",
		"GIT_COMMITTER_NAME=test", "GIT_COMMITTER_EMAIL=test@example.com",
	}
	for _, k := range []string{"PATH", "TMPDIR"} {
		if v, ok := os.LookupEnv(k); ok {
			env = append(env, k+"="+v)
		}
	}
	return env
}
