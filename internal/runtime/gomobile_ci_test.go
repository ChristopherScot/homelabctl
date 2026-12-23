package runtime

import (
	"testing"

	"gopkg.in/yaml.v3"
)

// Gio's headless renderer uses Mesa EGL on the CI runner. Set EGL_PLATFORM on
// the test step so it can draw without a display.
func TestGoMobileCIGivesHeadlessRenderingAGPU(t *testing.T) {
	const name = "go-mobile"
	r, err := Get(name)
	if err != nil {
		t.Fatalf("Get(%q) = %v", name, err)
	}
	monorepo := testParams()
	monorepo.PathFilter = "services/svc"

	for repo, p := range map[string]Params{"standalone": testParams(), "monorepo": monorepo} {
		t.Run(repo, func(t *testing.T) {
			var wf struct {
				Jobs map[string]struct {
					Steps []struct {
						Name string            `yaml:"name"`
						Run  string            `yaml:"run"`
						Env  map[string]string `yaml:"env"`
					} `yaml:"steps"`
				} `yaml:"jobs"`
			}
			if err := yaml.Unmarshal([]byte(r.Artifacts(p).Workflow), &wf); err != nil {
				t.Fatalf("the workflow is not YAML: %v", err)
			}
			for _, s := range wf.Jobs["test"].Steps {
				if s.Run != "make test" {
					continue
				}
				if got := s.Env["EGL_PLATFORM"]; got != "surfaceless" {
					t.Errorf("the step running make test sets EGL_PLATFORM=%q, want surfaceless", got)
				}
				return
			}
			t.Fatal("the test job has no step running make test")
		})
	}
}
