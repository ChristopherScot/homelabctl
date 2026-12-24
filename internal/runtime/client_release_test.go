package runtime

import (
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"
)

const clientVersion = "1.2.3"

// Each layout has its own tag, and the tag alone decides what is released.
var releaseLayouts = []struct{ name, path, tag string }{
	{"standalone", "", "v" + clientVersion},
	{"monorepo", "services/svc", "services/svc/v" + clientVersion},
}

func TestTagJobReleasesTheSpecVersion(t *testing.T) {
	for _, tc := range releaseLayouts {
		t.Run(tc.name, func(t *testing.T) {
			r := newRelease(t, tc.path, clientVersion)
			r.mustRunTagJob(t)

			if got := r.tags(t); !slices.Equal(got, []string{tc.tag}) {
				t.Fatalf("tags = %q, want only %q", got, tc.tag)
			}
			if got, want := r.commitOf(t, tc.tag), r.commitOf(t, "main"); got != want {
				t.Errorf("%s points at %s, want the pushed commit %s", tc.tag, got, want)
			}
			r.wantDispatches(t, tc.tag)

			r.pushCommit(t)
			released := r.commitOf(t, tc.tag)
			r.mustRunTagJob(t)
			if got := r.commitOf(t, tc.tag); got != released {
				t.Errorf("a later push moved %s from %s to %s", tc.tag, released, got)
			}
			r.wantDispatches(t, tc.tag)
		})
	}
}

// The quoted version must win over a merged default.
func TestTagJobReadsTheExplicitVersion(t *testing.T) {
	r := newRelease(t, "services/svc", clientVersion)
	r.commitFile(t, "services/svc/openapi.yml", `openapi: 3.0.3
x-build: &defaults
  version: 9.0.0
info:
  title: Widget
  version: "1.2.3-rc.1"
  <<: *defaults
paths: {}
`)
	r.mustRunTagJob(t)
	r.wantDispatches(t, "services/svc/v1.2.3-rc.1")
}

// Another service or an older workflow can own the unprefixed tag.
func TestTagJobIgnoresUnprefixedTagsInAMonorepo(t *testing.T) {
	r := newRelease(t, "services/svc", clientVersion)
	r.git(t, r.origin, "tag", "v"+clientVersion, "main")
	r.pushCommit(t)
	bare := r.commitOf(t, "v"+clientVersion)
	r.mustRunTagJob(t)

	tag := "services/svc/v" + clientVersion
	if got, want := r.commitOf(t, tag), r.commitOf(t, "main"); got != want {
		t.Errorf("%s points at %s, want %s", tag, got, want)
	}
	if got := r.commitOf(t, "v"+clientVersion); got != bare {
		t.Errorf("the unprefixed tag moved from %s to %s", bare, got)
	}
	r.wantDispatches(t, tag)
}

func TestTagJobFailsAndRetriesUntilNpmHasTheClient(t *testing.T) {
	tag := "services/svc/v" + clientVersion
	for _, tc := range []struct {
		name, env string
		// started is how many publish runs exist after the failure.
		started int
	}{
		{"dispatch rejected", "FAKE_DISPATCH=rejected", 0},
		{"no run ID", "FAKE_DISPATCH=no-id", 1},
		{"publish failed", "FAKE_CONCLUSION=failure", 1},
		{"publish cancelled", "FAKE_CONCLUSION=cancelled", 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := newRelease(t, "services/svc", clientVersion)
			if out, err := r.runTagJob(t, tc.env); err == nil {
				t.Fatalf("the tag job passed without the client on npm:\n%s", out)
			}
			r.wantDispatches(t, slices.Repeat([]string{tag}, tc.started)...)

			r.mustRunTagJob(t)
			r.wantDispatches(t, slices.Repeat([]string{tag}, tc.started+1)...)
		})
	}
}

func TestTagJobCanStartPublish(t *testing.T) {
	a := releaseArtifacts(t, "services/svc")
	if got := parseWorkflow(t, a.Workflow).Jobs["tag"].Permissions["actions"]; got != "write" {
		t.Errorf("tag job has actions: %q; starting publish.yaml needs write", got)
	}
	on := parseWorkflow(t, a.PublishWorkflow).On
	if _, ok := on["workflow_dispatch"]; !ok {
		t.Error("publish.yaml does not accept workflow_dispatch")
	}
	if len(on) != 1 {
		t.Errorf("publish.yaml has other triggers: %v", on)
	}
}

func TestPublishReleasesOnlyTheTaggedClient(t *testing.T) {
	for _, tc := range []struct{ name, ref, expected, want string }{
		{"standalone", "refs/tags/v1.2.3", "client", "clients/ts: publish --provenance"},
		{"monorepo", "refs/tags/services/svc/v1.2.3", "client", "services/svc/clients/ts: publish --provenance"},
		{"by hand", "refs/tags/services/svc/v1.2.3", "", "services/svc/clients/ts: publish --provenance"},
		{"prerelease", "refs/tags/services/beta/v2.0.0-rc.1", "client", "services/beta/clients/ts: publish --provenance --tag next"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			out, published, err := runPublish(t, tc.ref, tc.expected)
			if err != nil {
				t.Fatalf("publish failed: %v\n%s", err, out)
			}
			if !slices.Equal(published, []string{tc.want}) {
				t.Errorf("published %q, want only %q", published, tc.want)
			}
		})
	}
}

func TestPublishRefusesOtherRefs(t *testing.T) {
	for _, tc := range []struct{ name, ref, expected string }{
		{"main", "refs/heads/main", ""},
		{"branch named like a tag", "refs/heads/services/svc/v1.2.3", ""},
		{"pull request", "refs/pull/7/merge", ""},
		{"another version", "refs/tags/services/svc/v1.2.2", ""},
		{"a tool's tag", "refs/tags/tool/v1.2.3", ""},
		{"another package", "refs/tags/services/svc/v1.2.3", "other"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			out, published, err := runPublish(t, tc.ref, tc.expected)
			if len(published) > 0 {
				t.Errorf("published %q from %s", published, tc.ref)
			}
			if err == nil || !strings.Contains(out, "::error::") {
				t.Errorf("run on %s did not fail with an error: %v\n%s", tc.ref, err, out)
			}
		})
	}
}

// runPublish runs publish.yaml's script in a repository with several
// unpublished clients and returns the npm publish calls.
func runPublish(t *testing.T, ref, expected string) (string, []string, error) {
	t.Helper()
	if _, err := exec.LookPath("node"); err != nil {
		t.Skip("need node to read package.json")
	}
	repo, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	for dir, version := range map[string]string{
		"clients/ts":                  "1.2.3",
		"services/svc/clients/ts":     "1.2.3",
		"services/sibling/clients/ts": "1.2.3",
		"services/beta/clients/ts":    "2.0.0-rc.1",
	} {
		writeFile(t, filepath.Join(repo, dir, "package.json"), `{"name":"client","version":"`+version+`"}`)
	}
	bin := fakeCommands(t, map[string]string{"npm": `case "$1" in
view) exit 1 ;;
ci | install) ;;
publish) echo "${PWD#"$REPO"/}: $*" >> "$PUBLISHED" ;;
*) exit 64 ;;
esac`})
	log := filepath.Join(t.TempDir(), "published")

	job := parseWorkflow(t, releaseArtifacts(t, "").PublishWorkflow).Jobs["npm"]
	out, err := runSteps(t, job, repo, map[string]string{"inputs.package": expected}, []string{
		"PATH=" + bin + ":" + os.Getenv("PATH"),
		"GITHUB_REF=" + ref, "REPO=" + repo, "PUBLISHED=" + log,
	})
	return out, readLines(t, log), err
}

// release is a service repository with a local remote, plus fake npm and
// GitHub APIs whose state lasts across runs of the tag job.
type release struct {
	origin, path, state, bin string
	job                      workflowJob
}

func newRelease(t *testing.T, path, version string) *release {
	t.Helper()
	requireYQ(t)
	dir := t.TempDir()
	r := &release{
		origin: filepath.Join(dir, "origin.git"),
		path:   path,
		state:  filepath.Join(dir, "state"),
		job:    parseWorkflow(t, releaseArtifacts(t, path).Workflow).Jobs["tag"],
	}
	if err := os.Mkdir(r.state, 0o755); err != nil {
		t.Fatal(err)
	}
	r.bin = fakeCommands(t, map[string]string{
		"sleep": "",
		"npm": `[ "$1" = view ] || exit 64
grep -qxF "$2" "$STATE/npm" 2>/dev/null`,
		// A run reports in_progress once. A successful one adds the
		// dispatched package to the fake npm registry.
		"gh": `[ -n "$GH_TOKEN" ] || exit 4
for arg in "$@"; do
  case "$arg" in
    ref=*) ref=${arg#ref=} ;;
    "inputs[package]="*) package=${arg#*=} ;;
  esac
done
case "$*" in
  *workflows/publish.yaml/dispatches*)
    [ "$FAKE_DISPATCH" != rejected ] || exit 1
    echo "$ref" >> "$STATE/dispatches"
    [ "$FAKE_DISPATCH" != no-id ] || exit 0
    rm -f "$STATE/polled"
    if [ "$FAKE_CONCLUSION" = success ]; then echo "$package@${ref##*v}" >> "$STATE/npm"; fi
    echo 42 ;;
  *"actions/runs/42 --jq .status")
    if [ -e "$STATE/polled" ]; then echo completed; else touch "$STATE/polled"; echo in_progress; fi ;;
  *"actions/runs/42 --jq .conclusion") echo "$FAKE_CONCLUSION" ;;
  *) echo "unexpected gh $*" >&2; exit 64 ;;
esac`,
	})
	r.git(t, dir, "init", "-q", "--bare", "--initial-branch=main", r.origin)
	r.commitFile(t, filepath.Join(path, "openapi.yml"),
		"openapi: 3.0.3\ninfo:\n  title: Widget\n  version: "+version+"\npaths: {}\n")
	return r
}

func (r *release) runTagJob(t *testing.T, env ...string) (string, error) {
	t.Helper()
	// actions/checkout fetches one commit and no tags.
	work := t.TempDir()
	r.git(t, work, "init", "-q")
	r.git(t, work, "remote", "add", "origin", r.origin)
	r.git(t, work, "fetch", "-q", "--no-tags", "--depth=1", "origin", "main")
	r.git(t, work, "checkout", "-q", "FETCH_HEAD")
	return runSteps(t, r.job, work, map[string]string{"github.token": "token"}, slices.Concat(gitEnv(), []string{
		"PATH=" + r.bin + ":" + os.Getenv("PATH"), "STATE=" + r.state,
		"GITHUB_REPOSITORY=o/repo", "GITHUB_SERVER_URL=https://github.com",
		"FAKE_DISPATCH=ok", "FAKE_CONCLUSION=success",
	}, env))
}

func (r *release) mustRunTagJob(t *testing.T) {
	t.Helper()
	if out, err := r.runTagJob(t); err != nil {
		t.Fatalf("tag job failed: %v\n%s", err, out)
	}
}

func (r *release) wantDispatches(t *testing.T, want ...string) {
	t.Helper()
	if got := readLines(t, filepath.Join(r.state, "dispatches")); !slices.Equal(got, want) {
		t.Errorf("publish.yaml started on %q, want %q", got, want)
	}
}

func (r *release) tags(t *testing.T) []string {
	t.Helper()
	return strings.Fields(r.git(t, r.origin, "tag", "--list"))
}

func (r *release) commitOf(t *testing.T, ref string) string {
	t.Helper()
	return strings.TrimSpace(r.git(t, r.origin, "rev-parse", ref+"^{commit}"))
}

func (r *release) pushCommit(t *testing.T) {
	t.Helper()
	r.commitFile(t, "notes.txt", t.Name())
}

func (r *release) commitFile(t *testing.T, path, body string) {
	t.Helper()
	work := t.TempDir()
	r.git(t, work, "init", "-q", "--initial-branch=main")
	r.git(t, work, "remote", "add", "origin", r.origin)
	if r.git(t, r.origin, "branch", "--list", "main") != "" {
		r.git(t, work, "pull", "-q", "origin", "main")
	}
	writeFile(t, filepath.Join(work, path), body)
	r.git(t, work, "add", ".")
	r.git(t, work, "commit", "-q", "-m", "update "+path)
	r.git(t, work, "push", "-q", "origin", "HEAD:main")
}

func (r *release) git(t *testing.T, dir string, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", args...)
	cmd.Dir = dir
	cmd.Env = append(os.Environ(), gitEnv()...)
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %s: %v\n%s", strings.Join(args, " "), err, out)
	}
	return string(out)
}

// gitEnv keeps signing, hooks and other personal settings out of the tests.
func gitEnv() []string {
	return []string{
		"GIT_CONFIG_GLOBAL=" + os.DevNull, "GIT_CONFIG_NOSYSTEM=1",
		"GIT_AUTHOR_NAME=test", "GIT_AUTHOR_EMAIL=test@example.com",
		"GIT_COMMITTER_NAME=test", "GIT_COMMITTER_EMAIL=test@example.com",
	}
}

type workflowFile struct {
	On   map[string]any         `yaml:"on"`
	Jobs map[string]workflowJob `yaml:"jobs"`
}

type workflowJob struct {
	Permissions map[string]string `yaml:"permissions"`
	Steps       []struct {
		ID  string            `yaml:"id"`
		Run string            `yaml:"run"`
		Env map[string]string `yaml:"env"`
	} `yaml:"steps"`
}

func parseWorkflow(t *testing.T, body string) workflowFile {
	t.Helper()
	var wf workflowFile
	if err := yaml.Unmarshal([]byte(body), &wf); err != nil {
		t.Fatal(err)
	}
	return wf
}

func releaseArtifacts(t *testing.T, path string) Artifacts {
	t.Helper()
	r, err := Get("go-service")
	if err != nil {
		t.Fatal(err)
	}
	p := testParams()
	p.PathFilter = path
	return r.Artifacts(p)
}

var workflowExpr = regexp.MustCompile(`\$\{\{\s*(.+?)\s*\}\}`)

// runSteps runs a job's scripts in dir with GitHub's default shell, bash -e.
// It passes step outputs on and stops at the first failure. Expressions it
// doesn't know fail the test.
func runSteps(t *testing.T, job workflowJob, dir string, values map[string]string, env []string) (string, error) {
	t.Helper()
	ran := false
	var log strings.Builder
	for _, step := range job.Steps {
		if step.Run == "" {
			continue
		}
		ran = true
		if workflowExpr.MatchString(step.Run) {
			t.Fatalf("pass expressions to scripts through env:\n%s", step.Run)
		}
		output := filepath.Join(t.TempDir(), "output")
		cmd := exec.Command("bash", "-e", "-c", step.Run)
		cmd.Dir = dir
		cmd.Env = slices.Concat(os.Environ(), env, []string{"GITHUB_OUTPUT=" + output})
		for name, value := range step.Env {
			cmd.Env = append(cmd.Env, name+"="+workflowExpr.ReplaceAllStringFunc(value, func(m string) string {
				key := workflowExpr.FindStringSubmatch(m)[1]
				v, ok := values[key]
				if !ok {
					t.Fatalf("no value for %s", m)
				}
				return v
			}))
		}
		out, err := cmd.CombinedOutput()
		log.Write(out)
		if err != nil {
			return log.String(), err
		}
		for _, line := range readLines(t, output) {
			name, value, _ := strings.Cut(line, "=")
			values["steps."+step.ID+".outputs."+name] = value
		}
	}
	if !ran {
		t.Fatal("the job has no scripts to run")
	}
	return log.String(), nil
}

func fakeCommands(t *testing.T, scripts map[string]string) string {
	t.Helper()
	bin := t.TempDir()
	for name, body := range scripts {
		if err := os.WriteFile(filepath.Join(bin, name), []byte("#!/bin/bash\n"+body+"\n"), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	return bin
}

// readLines returns no lines for a file that was never written.
func readLines(t *testing.T, path string) []string {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil && !os.IsNotExist(err) {
		t.Fatal(err)
	}
	return strings.FieldsFunc(string(b), func(r rune) bool { return r == '\n' })
}

// The generated job uses this yq flag, so CI must have it.
func requireYQ(t *testing.T) {
	t.Helper()
	if err := exec.Command("yq", "--yaml-fix-merge-anchor-to-spec", "-n", "true").Run(); err != nil {
		if os.Getenv("CI") != "" {
			t.Fatalf("yq lacks YAML merge support: %v", err)
		}
		t.Skipf("need yq with YAML merge support: %v", err)
	}
}
