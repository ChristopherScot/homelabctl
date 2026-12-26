package runtime

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"
)

type workflowFile struct {
	On          map[string]map[string]any `yaml:"on"`
	Concurrency map[string]any            `yaml:"concurrency"`
	Jobs        map[string]workflowJob    `yaml:"jobs"`
}

type workflowJob struct {
	Name        string            `yaml:"name"`
	Needs       jobNeeds          `yaml:"needs"`
	If          string            `yaml:"if"`
	Concurrency map[string]any    `yaml:"concurrency"`
	Outputs     map[string]string `yaml:"outputs"`
	Permissions map[string]string `yaml:"permissions"`
	Steps       []workflowStep    `yaml:"steps"`
}

type workflowStep struct {
	ID   string            `yaml:"id"`
	If   string            `yaml:"if"`
	Uses string            `yaml:"uses"`
	With map[string]any    `yaml:"with"`
	Env  map[string]string `yaml:"env"`
	Run  string            `yaml:"run"`
}

// jobNeeds accepts both forms of needs: one job name or a list.
type jobNeeds []string

func (n *jobNeeds) UnmarshalYAML(v *yaml.Node) error {
	if v.Kind == yaml.ScalarNode {
		*n = jobNeeds{v.Value}
		return nil
	}
	var list []string
	if err := v.Decode(&list); err != nil {
		return err
	}
	*n = list
	return nil
}

func parseWorkflow(t *testing.T, body string) workflowFile {
	t.Helper()
	var wf workflowFile
	if err := yaml.Unmarshal([]byte(body), &wf); err != nil {
		t.Fatalf("the workflow is not YAML: %v", err)
	}
	return wf
}

// layouts renders each runtime's workflow with and without a spec, in a
// monorepo and in a dedicated repository.
func layouts(t *testing.T, each func(t *testing.T, p Params, a Artifacts)) {
	for _, name := range Names() {
		r, err := Get(name)
		if err != nil {
			t.Fatalf("Get(%q) = %v", name, err)
		}
		for _, spec := range []bool{true, false} {
			for _, dir := range []string{"", "services/svc"} {
				p := testParams()
				p.Spec = spec
				p.PathFilter = dir
				label := fmt.Sprintf("%s/spec=%t/monorepo=%t", name, spec, dir != "")
				t.Run(label, func(t *testing.T) { each(t, p, r.Artifacts(p)) })
			}
		}
	}
}

// Required checks name jobs, so a monorepo workflow must start on every
// change and let its jobs skip. GitHub leaves a check pending when path
// filters skip the whole workflow. Only a change to the service's own files
// may publish it. A sibling change runs only the tests.
func TestWorkflowJobsRunWhenTheirServiceChanges(t *testing.T) {
	const (
		outsidePullRequests = "github.event_name != 'pull_request'"
		// A failed changes job runs the tests, so a required check cannot
		// pass without them.
		testGate = "${{ !cancelled() && needs.changes.outputs.test != 'false' }}"
		// A failed changes job publishes nothing.
		publishGate = "needs.changes.outputs.publish == 'true'"
	)
	layouts(t, func(t *testing.T, p Params, a Artifacts) {
		wf := parseWorkflow(t, a.Workflow)
		for event, filter := range wf.On {
			for _, key := range []string{"paths", "paths-ignore"} {
				if _, ok := filter[key]; ok {
					t.Errorf("on.%s has %s, so GitHub can skip the workflow and leave its required checks pending", event, key)
				}
			}
		}

		changes, hasChanges := wf.Jobs["changes"]
		if p.PathFilter == "" {
			if hasChanges {
				t.Error("a dedicated repository has a changes job, but every change belongs to its one service")
			}
			if strings.Contains(a.Workflow, "needs.changes") {
				t.Error("a dedicated repository's workflow refers to a changes job")
			}
			for id, job := range wf.Jobs {
				// Existing required checks use the job id as the check name.
				if job.Name != "" {
					t.Errorf("job %s is renamed to %q, which breaks required checks named %q", id, job.Name, id)
				}
			}
			return
		}

		if !hasChanges {
			t.Fatal("no changes job: every job runs on every change to the repository")
		}
		for _, out := range []string{"test", "publish"} {
			if got, want := changes.Outputs[out], "${{ steps.diff.outputs."+out+" }}"; got != want {
				t.Errorf("the changes job's %s output is %q, want %q", out, got, want)
			}
		}

		testJobs := map[string]bool{}
		for id, job := range wf.Jobs {
			if job.If == testGate {
				testJobs[id] = true
			}
		}
		if len(testJobs) == 0 {
			t.Fatalf("no job has if: %s", testGate)
		}
		for id, job := range wf.Jobs {
			switch {
			case id == "changes":
			case testJobs[id]:
				if !slices.Contains(job.Needs, "changes") {
					t.Errorf("job %s tests the service but does not need the changes job", id)
				}
				// Two workflows with a job named build make a required
				// check named build ambiguous.
				if want := id + " " + p.Name; job.Name != want {
					t.Errorf("job %s is named %q, want %q", id, job.Name, want)
				}
				for _, s := range job.Steps {
					for field, cond := range map[string]string{"if": s.If, "push": fmt.Sprint(s.With["push"])} {
						if strings.Contains(cond, outsidePullRequests) && !strings.Contains(cond, publishGate) {
							t.Errorf("job %s step %s: %s %q publishes after a sibling change", id, s.Uses+s.Run, field, cond)
						}
					}
				}
			default:
				// Every other job publishes. It must wait for the tests and
				// skip when only a sibling changed.
				if !slices.ContainsFunc(job.Needs, func(n string) bool { return testJobs[n] }) {
					t.Errorf("job %s needs %q, none of which tests the service", id, job.Needs)
				}
				if !slices.Contains(job.Needs, "changes") || !strings.Contains(job.If, publishGate) {
					t.Errorf("job %s has if: %q and needs %q, so it can publish after a sibling change", id, job.If, job.Needs)
				}
				// Each of these lets the job run after a skipped test.
				for _, f := range []string{"always()", "cancelled()", "failure()"} {
					if strings.Contains(job.If, f) {
						t.Errorf("job %s uses %s in if: %q and can run after a skipped test", id, f, job.If)
					}
				}
			}
		}
	})
}

// A merge's build and tag must finish. A cancelled build publishes no
// image, and Image Updater deploys whichever build pushed :latest last.
func TestMergesNeverCancelBuildsOrTags(t *testing.T) {
	const (
		// Runs of one pull request share a group. Every other run has its own.
		runGroup = "${{ github.workflow }}-${{ github.event_name == 'pull_request' && github.ref || github.run_id }}"
		// Builds of one ref share a group, so they run one at a time.
		buildGroup = "${{ github.workflow }}-publish-${{ github.ref }}"
	)
	layouts(t, func(t *testing.T, p Params, a Artifacts) {
		wf := parseWorkflow(t, a.Workflow)

		if wf.Concurrency != nil {
			if got := wf.Concurrency["group"]; got != runGroup {
				t.Errorf("workflow concurrency group is %q, want %q", got, runGroup)
			}
		}
		for id, job := range wf.Jobs {
			if job.Concurrency == nil {
				continue
			}
			if c := job.Concurrency["cancel-in-progress"]; c != nil && c != false {
				t.Errorf("job %s sets cancel-in-progress: %v and can cancel a merge's build", id, c)
			}
			// The default queue cancels a waiting job when the next one arrives.
			if q := job.Concurrency["queue"]; q != "max" {
				t.Errorf("job %s has concurrency queue %v, want max", id, q)
			}
			if got := job.Concurrency["group"]; got != buildGroup {
				t.Errorf("job %s has concurrency group %q, want %q", id, got, buildGroup)
			}
		}
		if a.Deployable && wf.Jobs["build"].Concurrency == nil {
			t.Error("the build job has no concurrency group, so builds of one ref can race to push :latest")
		}
	})
}

// changesStep is the rendered script and the inputs the workflow gives it.
type changesStep struct {
	run, own, siblings string
	depth              string
}

func renderedChangesStep(t *testing.T, a Artifacts) changesStep {
	t.Helper()
	job, ok := parseWorkflow(t, a.Workflow).Jobs["changes"]
	if !ok {
		t.Fatal("the monorepo workflow has no changes job")
	}
	var c changesStep
	for _, s := range job.Steps {
		if strings.HasPrefix(s.Uses, "actions/checkout@") {
			c.depth = fmt.Sprint(s.With["fetch-depth"])
		}
		if s.ID != "diff" {
			continue
		}
		// The test supplies these expressions' values itself.
		for key, want := range map[string]string{
			"EVENT":  "${{ github.event_name }}",
			"BEFORE": "${{ github.event.before }}",
		} {
			if got := s.Env[key]; got != want {
				t.Fatalf("the diff step sets %s=%q, want %q", key, got, want)
			}
		}
		c.run, c.own, c.siblings = s.Run, s.Env["OWN"], s.Env["SIBLINGS"]
	}
	if c.run == "" || c.depth == "" {
		t.Fatalf("the changes job has no diff step or no checkout depth: %+v", c)
	}
	return c
}

// gitRepos stands in for GitHub: origin holds the history, and each check
// starts from a shallow fetch as actions/checkout does.
type gitRepos struct {
	t      *testing.T
	env    []string
	origin string
	dev    string
	prs    int
}

func newGitRepos(t *testing.T) *gitRepos {
	home := t.TempDir()
	g := &gitRepos{t: t, origin: filepath.Join(t.TempDir(), "origin.git"), dev: t.TempDir()}
	// A git hook sets GIT_DIR and GIT_INDEX_FILE, which would point these
	// commands at the caller's repository.
	env := slices.DeleteFunc(os.Environ(), func(kv string) bool { return strings.HasPrefix(kv, "GIT_") })
	g.env = append(env,
		"HOME="+home, "GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL=/dev/null",
		"GIT_AUTHOR_NAME=t", "GIT_AUTHOR_EMAIL=t@example.com",
		"GIT_COMMITTER_NAME=t", "GIT_COMMITTER_EMAIL=t@example.com")
	g.git("", "init", "--quiet", "--bare", "--initial-branch=main", g.origin)
	// GitHub serves any reachable commit by its SHA.
	g.git(g.origin, "config", "uploadpack.allowReachableSHA1InWant", "true")
	g.git(g.dev, "init", "--quiet", "--initial-branch=main")
	g.git(g.dev, "remote", "add", "origin", g.origin)
	g.commit("services/svc/main.go", "services/svc-web/main.go", "services/lib/lib.go",
		"docs/README.md", ".github/workflows/svc.yaml")
	g.git(g.dev, "push", "--quiet", "origin", "main")
	return g
}

func (g *gitRepos) git(dir string, args ...string) string {
	g.t.Helper()
	cmd := exec.Command("git", args...)
	cmd.Dir = dir
	cmd.Env = g.env
	out, err := cmd.CombinedOutput()
	if err != nil {
		g.t.Fatalf("git %s: %v\n%s", strings.Join(args, " "), err, out)
	}
	return strings.TrimSpace(string(out))
}

// commit appends a line to each file and commits on dev's current branch.
func (g *gitRepos) commit(files ...string) {
	g.t.Helper()
	for _, f := range files {
		full := filepath.Join(g.dev, filepath.FromSlash(f))
		if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
			g.t.Fatal(err)
		}
		fh, err := os.OpenFile(full, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o644)
		if err != nil {
			g.t.Fatal(err)
		}
		fmt.Fprintln(fh, "change")
		fh.Close()
	}
	g.git(g.dev, "add", "-A")
	g.git(g.dev, "commit", "--quiet", "-m", "change")
}

// push commits each group of files to main and returns main before the
// push, as a push event reports it.
func (g *gitRepos) push(commits ...[]string) (before string) {
	g.t.Helper()
	g.git(g.dev, "checkout", "--quiet", "main")
	before = g.git(g.dev, "rev-parse", "HEAD")
	for _, files := range commits {
		g.commit(files...)
	}
	g.git(g.dev, "push", "--quiet", "origin", "main")
	return before
}

// pullRequest commits each group of files on a branch from main, then
// commits mainFiles to main. It returns the ref of GitHub's merge commit.
func (g *gitRepos) pullRequest(mainFiles []string, commits ...[]string) string {
	g.t.Helper()
	g.prs++
	branch := fmt.Sprintf("pr%d", g.prs)
	g.git(g.dev, "checkout", "--quiet", "-b", branch, "main")
	for _, files := range commits {
		g.commit(files...)
	}
	g.git(g.dev, "checkout", "--quiet", "main")
	if len(mainFiles) > 0 {
		g.commit(mainFiles...)
		g.git(g.dev, "push", "--quiet", "origin", "main")
	}
	g.git(g.dev, "checkout", "--quiet", "--detach", "main")
	g.git(g.dev, "merge", "--quiet", "--no-ff", "--no-edit", branch)
	ref := fmt.Sprintf("refs/pull/%d/merge", g.prs)
	g.git(g.dev, "push", "--quiet", "origin", "HEAD:"+ref)
	g.git(g.dev, "checkout", "--quiet", "main")
	return ref
}

// checkout fetches ref the way actions/checkout does and returns the
// working directory.
func (g *gitRepos) checkout(ref, depth string) string {
	g.t.Helper()
	dir := g.t.TempDir()
	g.git(dir, "init", "--quiet")
	g.git(dir, "remote", "add", "origin", "file://"+g.origin)
	g.git(dir, "fetch", "--quiet", "--no-tags", "--depth="+depth, "origin", ref)
	g.git(dir, "checkout", "--quiet", "--detach", "FETCH_HEAD")
	return dir
}

// decision holds the changes job's outputs.
type decision struct{ test, publish string }

// decide runs the script as a step with no shell: key and returns its
// outputs.
func (g *gitRepos) decide(c changesStep, dir, event, before, siblings string) decision {
	g.t.Helper()
	scripts := g.t.TempDir()
	script := filepath.Join(scripts, "diff.sh")
	output := filepath.Join(scripts, "output")
	if err := os.WriteFile(script, []byte(c.run), 0o644); err != nil {
		g.t.Fatal(err)
	}
	cmd := exec.Command("bash", "-e", script)
	cmd.Dir = dir
	cmd.Env = append(slices.Clone(g.env),
		"EVENT="+event, "BEFORE="+before, "OWN="+c.own, "SIBLINGS="+siblings, "GITHUB_OUTPUT="+output)
	if out, err := cmd.CombinedOutput(); err != nil {
		g.t.Fatalf("the diff step failed: %v\n%s", err, out)
	}
	got, err := os.ReadFile(output)
	if err != nil {
		g.t.Fatalf("the diff step wrote no output: %v", err)
	}
	var d decision
	for _, line := range strings.Split(strings.TrimSpace(string(got)), "\n") {
		key, value, _ := strings.Cut(line, "=")
		switch key {
		case "test":
			d.test = value
		case "publish":
			d.publish = value
		}
	}
	if d.test == "" || d.publish == "" {
		g.t.Fatalf("the diff step wrote %q, want test= and publish= lines", got)
	}
	return d
}

func TestChangesJobScript(t *testing.T) {
	for _, tool := range []string{"git", "bash"} {
		if _, err := exec.LookPath(tool); err != nil {
			t.Skipf("%s is not installed", tool)
		}
	}

	// Every runtime renders the changes job from one template.
	r, err := Get("go-service")
	if err != nil {
		t.Fatal(err)
	}
	p := testParams()
	p.PathFilter = "services/svc"
	c := renderedChangesStep(t, r.Artifacts(p))
	if strings.TrimSpace(c.siblings) != "" {
		t.Fatalf("SIBLINGS is %q, want it empty until the author adds siblings", c.siblings)
	}
	lib := c.siblings + "services/lib\n"

	var (
		both    = decision{test: "true", publish: "true"}
		neither = decision{test: "false", publish: "false"}
		tests   = decision{test: "true", publish: "false"}
	)
	g := newGitRepos(t)
	const zero = "0000000000000000000000000000000000000000"
	check := func(name string, want, got decision) {
		t.Helper()
		if got != want {
			t.Errorf("%s: got %+v, want %+v", name, got, want)
		}
	}
	push := func(name string, want decision, siblings string, commits ...[]string) {
		t.Helper()
		before := g.push(commits...)
		dir := g.checkout("refs/heads/main", c.depth)
		check(name, want, g.decide(c, dir, "push", before, siblings))
	}
	pr := func(name string, want decision, siblings string, mainFiles []string, commits ...[]string) {
		t.Helper()
		dir := g.checkout(g.pullRequest(mainFiles, commits...), c.depth)
		check(name, want, g.decide(c, dir, "pull_request", "", siblings))
	}

	push("push to the service", both, c.siblings, []string{"services/svc/main.go"})
	push("push to docs", neither, c.siblings, []string{"docs/README.md"})
	push("push to a service whose name starts with this one's", neither, c.siblings, []string{"services/svc-web/main.go"})
	push("push to the workflow", both, c.siblings, []string{".github/workflows/svc.yaml"})
	push("push to an unlisted sibling", neither, c.siblings, []string{"services/lib/lib.go"})
	push("push to a listed sibling", tests, lib, []string{"services/lib/lib.go"})
	push("push of several commits, the oldest to the service", both, c.siblings,
		[]string{"services/svc/main.go"}, []string{"docs/README.md"}, []string{"docs/README.md"})

	// The shallow checkout lacks before, so the script must fetch it.
	before := g.push([]string{"docs/README.md"}, []string{"services/lib/lib.go"}, []string{"docs/README.md"})
	dir := g.checkout("refs/heads/main", c.depth)
	cmd := exec.Command("git", "cat-file", "-e", before+"^{commit}")
	cmd.Dir, cmd.Env = dir, g.env
	if cmd.Run() == nil {
		t.Fatal("the checkout already has the push's before commit, so this case tests nothing")
	}
	check("push of several commits to docs and a listed sibling", tests, g.decide(c, dir, "push", before, lib))

	check("push that creates the branch", both, g.decide(c, dir, "push", zero, lib))
	check("push with an unknown before", both,
		g.decide(c, dir, "push", "1234567890123456789012345678901234567890", lib))
	check("manual run", both, g.decide(c, dir, "workflow_dispatch", "", lib))

	pr("pull request to the service", both, c.siblings, nil,
		[]string{"docs/README.md"}, []string{"services/svc/main.go"}, []string{"docs/README.md"})
	pr("pull request to docs after the service changed on main", neither, c.siblings,
		[]string{"services/svc/main.go"}, []string{"docs/README.md"})
	pr("pull request to the service and a listed sibling", both, lib, nil,
		[]string{"services/lib/lib.go", "services/svc/main.go"})
}
