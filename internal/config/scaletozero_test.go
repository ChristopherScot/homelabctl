package config

import (
	"strings"
	"testing"
)

const sleepyService = `name: svc
team: t
runtime: node-service
ingress:
  hosts: [svc.example.com]
`

// The block's presence is the switch, and an empty one takes the default
// idle time - so `scaleToZero: {}` is a complete opt-in.
func TestScaleToZeroIsOptInAndDefaultsItsIdleTime(t *testing.T) {
	if c := loadYAML(t, sleepyService); c.ScaleToZero != nil {
		t.Fatalf("a config without scaleToZero sleeps: %+v", c.ScaleToZero)
	}
	c := loadYAML(t, sleepyService+"scaleToZero: {}\n")
	if c.ScaleToZero == nil {
		t.Fatal("scaleToZero: {} did not opt in")
	}
	if c.ScaleToZero.IdleSeconds != DefaultIdleSeconds {
		t.Errorf("idleSeconds = %d, want the default %d", c.ScaleToZero.IdleSeconds, DefaultIdleSeconds)
	}
	c = loadYAML(t, sleepyService+"scaleToZero:\n  idleSeconds: 120\n  wakingPage: waking.html\n")
	if c.ScaleToZero.IdleSeconds != 120 || c.ScaleToZero.WakingPage != "waking.html" {
		t.Errorf("stated values were not kept: %+v", c.ScaleToZero)
	}
}

func TestScaleToZeroTypoIsRejected(t *testing.T) {
	if _, err := loadYAMLErr(t, sleepyService+"scaleToZero:\n  idleSecs: 120\n"); err == nil {
		t.Error("a misspelt scaleToZero key was accepted, so the setting would silently not apply")
	}
}

// Each refusal names what scale-to-zero needs and this config lacks.
func TestScaleToZeroRefusesConfigsItCannotWake(t *testing.T) {
	for _, tc := range []struct {
		name, body, want string
	}{
		{"no ingress", "name: svc\nteam: t\nruntime: node-service\nscaleToZero: {}\n", "needs an ingress"},
		{"cronjob", "name: svc\nteam: t\nruntime: go-service\nkind: cronjob\nschedule: \"0 3 * * *\"\nscaleToZero: {}\n", "cronjob"},
		{"mounted on a prefix", "name: svc\nteam: t\nruntime: go-service\ningress:\n  hosts: [svc.example.com]\n  path: /api\nscaleToZero: {}\n", "ingress.path"},
		{"waking page outside the service", sleepyService + "scaleToZero:\n  wakingPage: ../page.html\n", "not a path"},
		{"waking page is the parent directory", sleepyService + "scaleToZero:\n  wakingPage: ..\n", "not a path"},
		{"waking page is the service directory", sleepyService + "scaleToZero:\n  wakingPage: .\n", "not a path"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, err := loadYAMLErr(t, tc.body)
			if err == nil {
				t.Fatal("accepted")
			}
			if !strings.Contains(err.Error(), tc.want) {
				t.Errorf("error does not say %q: %v", tc.want, err)
			}
		})
	}
}

// ingress.path "/" is the default spelled out, not a mount.
func TestScaleToZeroAcceptsTheRootPath(t *testing.T) {
	loadYAML(t, "name: svc\nteam: t\nruntime: node-service\ningress:\n  hosts: [svc.example.com]\n  path: /\nscaleToZero: {}\n")
}
