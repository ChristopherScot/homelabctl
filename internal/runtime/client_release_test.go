package runtime

import (
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func TestReleasePublishesThenTagsWhatIsMissing(t *testing.T) {
	if err := exec.Command("yq", "--yaml-fix-merge-anchor-to-spec", "-n", "true").Run(); err != nil {
		if os.Getenv("CI") != "" {
			t.Fatalf("need yq with YAML merge support: %v", err)
		}
		t.Skipf("need yq with YAML merge support: %v", err)
	}
	const (
		// Shell functions stand in for both commands, so nothing leaves the test.
		fakes = `npm() {
  case "$1" in
    view) [ "$2" = "$ON_NPM" ] ;;
    publish) echo "npm $* in ${PWD#"$ROOT"/}"; [ -z "$PUBLISH_FAILS" ] ;;
  esac
}
git() {
  case "$1" in
    ls-remote) [ "$3" != "$ON_ORIGIN" ] || echo "abc123 $3" ;;
    *) echo "git $*" ;;
  esac
}
`
		// The quoted version must win over the merged default.
		spec = `x-build: &defaults
  version: 9.0.0
info:
  version: "1.2.3"
  <<: *defaults
`
	)
	for _, dir := range []string{"", "services/svc/"} {
		r, err := Get("go-service")
		if err != nil {
			t.Fatal(err)
		}
		p := testParams()
		p.PathFilter = strings.TrimSuffix(dir, "/")
		steps := parseWorkflow(t, r.Artifacts(p).Workflow).Jobs["release"].Steps
		i := slices.IndexFunc(steps, func(s workflowStep) bool { return s.Run != "" })
		if i < 0 {
			t.Fatal("no release job")
		}

		tag := dir + "v1.2.3"
		publish := "npm publish --provenance in " + dir + "clients/ts"
		push := "git tag " + tag + "\ngit push origin " + tag
		onNPM, onOrigin := "ON_NPM="+p.NPMPackage()+"@1.2.3", "ON_ORIGIN=refs/tags/"+tag
		for _, tc := range []struct {
			name string
			env  []string
			want string
			fail bool
		}{
			{name: "new version", want: publish + "\n" + push},
			{name: "only on npm", env: []string{onNPM}, want: push},
			{name: "only tagged", env: []string{onOrigin}, want: publish},
			{name: "released", env: []string{onNPM, onOrigin}},
			{name: "publish fails", env: []string{"PUBLISH_FAILS=1"}, want: publish, fail: true},
		} {
			t.Run(dir+tc.name, func(t *testing.T) {
				root, err := filepath.EvalSymlinks(t.TempDir())
				if err != nil {
					t.Fatal(err)
				}
				writeFile(t, filepath.Join(root, dir, "openapi.yml"), spec)
				writeFile(t, filepath.Join(root, dir, "clients/ts/package.json"), "{}")
				cmd := exec.Command("bash", "-e", "-c", fakes+steps[i].Run)
				cmd.Dir = root
				cmd.Env = append(append(os.Environ(), "ROOT="+root), tc.env...)
				out, err := cmd.CombinedOutput()
				if got := strings.TrimSpace(string(out)); got != tc.want || (err != nil) != tc.fail {
					t.Errorf("err = %v, ran:\n%s\nwant:\n%s", err, got, tc.want)
				}
			})
		}
	}
}

func TestOnlyTheReleaseJobPublishesToNpm(t *testing.T) {
	layouts(t, func(t *testing.T, p Params, a Artifacts) {
		for id, job := range parseWorkflow(t, a.Workflow).Jobs {
			release := a.PublishesClient && id == "release"
			if got := job.Permissions["id-token"] == "write"; got != release {
				t.Errorf("job %s can publish to npm = %t, want %t", id, got, release)
			}
			publishes := slices.ContainsFunc(job.Steps, func(s workflowStep) bool { return strings.Contains(s.Run, "npm publish") })
			if publishes != release {
				t.Errorf("job %s publishes to npm = %t, want %t", id, publishes, release)
			}
			if release && !strings.Contains(job.If, "github.event_name == 'push' && github.ref == 'refs/heads/main'") {
				t.Errorf("the release job runs outside main: if: %s", job.If)
			}
		}
	})
}
