package render

import (
	"strings"
	"testing"

	"github.com/ChristopherScot/homelabctl/internal/config"
)

func TestPatchKeepsGeneratedConventions(t *testing.T) {
	c := base()
	c.Patches = map[string]string{
		"Deployment": "spec:\n  replicas: 3\n",
	}
	outs, err := All(mustConfig(t, c), Source{})
	if err != nil {
		t.Fatalf("All() = %v", err)
	}

	var dep string
	for _, o := range outs {
		if o.Path == "deployment.yaml" {
			dep = o.Body
		}
	}
	if !strings.Contains(dep, "replicas: 3") {
		t.Errorf("patch did not apply:\n%s", dep)
	}
	for _, convention := range []string{
		"seccompProfile", "runAsNonRoot", "readOnlyRootFilesystem",
		"maxUnavailable", "terminationGracePeriodSeconds",
		"k8s.grafana.com/scrape",
	} {
		if !strings.Contains(dep, convention) {
			t.Errorf("patch destroyed the generated convention %q", convention)
		}
	}
}

func TestPatchMergesNestedMapsRatherThanReplacing(t *testing.T) {
	c := base()
	c.Patches = map[string]string{
		"Deployment": "spec:\n  template:\n    metadata:\n      annotations:\n        example.com/owner: platform\n",
	}
	outs, err := All(mustConfig(t, c), Source{})
	if err != nil {
		t.Fatalf("All() = %v", err)
	}
	for _, o := range outs {
		if o.Path != "deployment.yaml" {
			continue
		}
		if !strings.Contains(o.Body, "example.com/owner") {
			t.Error("added annotation missing")
		}
		if !strings.Contains(o.Body, "k8s.grafana.com/scrape") {
			t.Error("generated annotations were replaced rather than merged")
		}
	}
}

func TestUnknownPatchKindIsRejected(t *testing.T) {
	c := base()
	c.Patches = map[string]string{"Deploymnet": "spec:\n  replicas: 3\n"}
	_, err := All(mustConfig(t, c), Source{})
	if err == nil || !strings.Contains(err.Error(), "Deploymnet") {
		t.Fatalf("All() = %v, want an error naming the unknown kind", err)
	}
	if !strings.Contains(err.Error(), "Deployment") {
		t.Errorf("error should list the valid kinds: %v", err)
	}
}

func TestMalformedPatchIsReported(t *testing.T) {
	c := base()
	c.Patches = map[string]string{"Deployment": "spec:\n  this: is: not: yaml\n"}
	if _, err := All(mustConfig(t, c), Source{}); err == nil {
		t.Fatal("All() accepted a malformed patch")
	}
}

func TestPatchAppliesToCronJobKind(t *testing.T) {
	c := base()
	c.Kind = config.KindCronJob
	c.Schedule = "0 3 * * *"
	c.Patches = map[string]string{"CronJob": "spec:\n  suspend: true\n"}
	outs, err := All(mustConfig(t, c), Source{})
	if err != nil {
		t.Fatalf("All() = %v", err)
	}
	for _, o := range outs {
		if o.Path == "cronjob.yaml" && !strings.Contains(o.Body, "suspend: true") {
			t.Errorf("patch did not reach the cron job:\n%s", o.Body)
		}
	}
}

// Re-encoding through a map used to reorder keys and reindent the entire
// manifest for a one-line change.
func TestPatchPreservesSurroundingFormatting(t *testing.T) {
	before := findOutput(t, mustConfig(t, base()), "deployment.yaml")

	c := base()
	c.Patches = map[string]string{"Deployment": "spec:\n  replicas: 4\n"}
	after := findOutput(t, mustConfig(t, c), "deployment.yaml")

	if !strings.Contains(after, "replicas: 4") {
		t.Fatalf("patch did not apply:\n%s", after)
	}
	for _, line := range strings.Split(before, "\n") {
		if strings.TrimSpace(line) == "" || strings.Contains(line, "replicas:") {
			continue
		}
		if !strings.Contains(after, line) {
			t.Errorf("patch reformatted an untouched line: %q", line)
		}
	}
}

func TestPatchedOutputKeepsTrailingNewline(t *testing.T) {
	c := base()
	c.Patches = map[string]string{"Deployment": "spec:\n  replicas: 2\n"}
	if body := findOutput(t, mustConfig(t, c), "deployment.yaml"); !strings.HasSuffix(body, "\n") {
		t.Error("patched output lost its trailing newline")
	}
}

// The renderer used to emit PORT twice if env supplied its own value.
func TestExplicitPortEnvIsNotDuplicated(t *testing.T) {
	c := base()
	c.Env = map[string]config.EnvValue{"PORT": config.EnvLiteral("3000")}
	body := findOutput(t, mustConfig(t, c), "deployment.yaml")
	if n := strings.Count(body, "- name: PORT"); n != 1 {
		t.Errorf("PORT emitted %d times, want 1:\n%s", n, body)
	}
}

func TestExplicitEnvOverridesGeneratedDefault(t *testing.T) {
	c := base()
	c.Env = map[string]config.EnvValue{"PORT": config.EnvLiteral("9999")}
	body := findOutput(t, mustConfig(t, c), "deployment.yaml")
	if !strings.Contains(body, `value: "9999"`) {
		t.Errorf("explicit PORT was discarded:\n%s", body)
	}
	if strings.Count(body, "- name: PORT") != 1 {
		t.Errorf("PORT emitted more than once:\n%s", body)
	}
}

// Both cases use a configured port. An earlier CronJob renderer duplicated
// PORT.
func TestWorkloadShapesShareContainerSpec(t *testing.T) {
	for _, field := range []string{"- name: PORT", "allowPrivilegeEscalation: false", "readOnlyRootFilesystem: true"} {
		if body := findOutput(t, mustConfig(t, base()), "deployment.yaml"); !strings.Contains(body, field) {
			t.Errorf("deployment missing %q", field)
		}

		cron := base()
		cron.Kind = config.KindCronJob
		cron.Schedule = "0 3 * * *"
		if body := findOutput(t, mustConfig(t, cron), "cronjob.yaml"); !strings.Contains(body, field) {
			t.Errorf("cronjob missing %q", field)
		}
	}
}

func findOutput(t *testing.T, c *config.Config, name string) string {
	t.Helper()
	outs, err := All(c, Source{})
	if err != nil {
		t.Fatalf("All() = %v", err)
	}
	for _, o := range outs {
		if o.Path == name {
			return o.Body
		}
	}
	t.Fatalf("no %s in rendered output", name)
	return ""
}

func TestServiceWithoutPortGetsTheDefault(t *testing.T) {
	c := base()
	c.Port = 0
	svc := mustConfig(t, c)
	if svc.Port != config.DefaultPort {
		t.Fatalf("Port = %d, want %d", svc.Port, config.DefaultPort)
	}
	for _, name := range []string{"deployment.yaml", "service.yaml"} {
		if body := findOutput(t, svc, name); strings.Contains(body, "ort: 0") {
			t.Errorf("%s still references port 0:\n%s", name, body)
		}
	}
}

// A CronJob without a configured port has no scrape target.
func TestCronJobIsNotAnnotatedForScraping(t *testing.T) {
	c := base()
	c.Port = 0
	c.Kind = config.KindCronJob
	c.Schedule = "0 3 * * *"
	body := findOutput(t, mustConfig(t, c), "cronjob.yaml")

	if strings.Contains(body, "k8s.grafana.com/scrape") {
		t.Errorf("cronjob annotated for scraping:\n%s", body)
	}
	if strings.Contains(body, "ort: 0") {
		t.Errorf("cronjob references port 0:\n%s", body)
	}
}

// A caller that writes outputs without checking the error must receive no
// unpatched manifests.
func TestAllRefusesRatherThanEmittingUnpatchedManifests(t *testing.T) {
	c := base()
	c.Patches = map[string]string{"Deployment": "spec:\n  replicas: [unclosed"}

	outs, err := All(mustConfig(t, c), Source{})
	if err == nil {
		t.Fatal("All() accepted a malformed patch")
	}
	if outs != nil {
		t.Errorf("All() returned %d manifests alongside an error; a caller "+
			"ranging over them would write unpatched output", len(outs))
	}
}
