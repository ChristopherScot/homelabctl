package render

import (
	"strings"
	"testing"

	"github.com/ChristopherScot/homelabctl/internal/config"
)

// Services with a single health endpoint would fail readiness if the renderer
// assumed they also served /readyz.
func TestProbesAreUnchangedWithoutReadyPath(t *testing.T) {
	for _, tc := range []struct {
		name   string
		probes *config.Probes
		want   string // shared probe path
	}{
		{"unset", nil, config.DefaultProbePath},
		{"path only", &config.Probes{Path: "/healthz"}, "/healthz"},
		{"shlink's override", &config.Probes{Path: "/health"}, "/health"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := tc.probes.Readiness()
			if tc.probes == nil {
				// The accessor also handles a nil receiver before Complete
				// runs.
				if got != config.DefaultProbePath {
					t.Fatalf("Readiness() on a nil Probes = %q, want %q", got, config.DefaultProbePath)
				}
				return
			}
			if got != tc.want {
				t.Errorf("Readiness() = %q, want %q - a service that did not opt in "+
					"must keep the probe it had", got, tc.want)
			}
			if got != tc.probes.Path {
				t.Errorf("readiness %q and liveness %q differ for a service that "+
					"never asked them to", got, tc.probes.Path)
			}
		})
	}
}

func TestReadyPathSplitsTheProbes(t *testing.T) {
	p := &config.Probes{Path: "/healthz", ReadyPath: "/readyz"}
	if got := p.Readiness(); got != "/readyz" {
		t.Errorf("Readiness() = %q, want /readyz", got)
	}
	if p.Path != "/healthz" {
		t.Errorf("liveness moved to %q; readyPath must not touch it", p.Path)
	}
}

func probePaths(t *testing.T, c *config.Config) string {
	t.Helper()
	for _, o := range mustAll(t, mustConfig(t, c)) {
		if strings.Contains(o.Body, "readinessProbe") {
			return o.Body
		}
	}
	t.Fatal("no rendered output contains a readinessProbe")
	return ""
}

func TestRenderedManifestKeepsBothProbesTogetherByDefault(t *testing.T) {
	dep := probePaths(t, base())
	if n := strings.Count(dep, "path: "+config.DefaultProbePath); n < 2 {
		t.Errorf("manifest has %d %q probe paths, want both probes on it - a "+
			"service that did not opt in must be byte-identical to before",
			n, config.DefaultProbePath)
	}
}

func TestAnOverriddenPathStillMovesBothProbes(t *testing.T) {
	c := base()
	c.Probes = &config.Probes{Path: "/health"}
	dep := probePaths(t, c)
	if n := strings.Count(dep, "path: /health"); n < 2 {
		t.Errorf("manifest has %d /health probe paths, want 2 - overriding path "+
			"alone must still move readiness AND liveness", n)
	}
	if strings.Contains(dep, config.DefaultProbePath) {
		t.Error("the default path leaked into a manifest that overrode it")
	}
}

func TestRenderedManifestSplitsWhenAsked(t *testing.T) {
	c := base()
	c.Probes = &config.Probes{Path: "/healthz", ReadyPath: "/readyz"}
	dep := probePaths(t, c)
	if !strings.Contains(dep, "path: /readyz") {
		t.Error("readyPath was set but /readyz is not in the manifest")
	}
	if !strings.Contains(dep, "path: /healthz") {
		t.Error("liveness should still be /healthz; readyPath must not move it")
	}
}
