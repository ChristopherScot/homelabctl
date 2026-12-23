package render

import (
	"strings"
	"testing"

	"github.com/ChristopherScot/homelabctl/internal/config"
)

// A running container keeps the old environment value until it restarts.
func TestReloaderFollowsAnEnvSecretRef(t *testing.T) {
	c := base()
	c.Env = map[string]config.EnvValue{
		"DATABASE_URL": {Secret: &config.SecretKeyRef{Name: "svc-db-app", Key: "uri"}},
	}
	body := findOutput(t, mustConfig(t, c), "deployment.yaml")
	if !strings.Contains(body, `reloader.stakater.com/secret-reload-on-change: "svc-db-app"`) {
		t.Errorf("no reload annotation for the referenced secret:\n%s", body)
	}
}

func TestReloaderFollowsTheServiceSecret(t *testing.T) {
	c := base()
	c.Secrets = &config.Secrets{VaultPath: "svc/config", Keys: config.EnvKeys("TOKEN")}
	body := findOutput(t, mustConfig(t, c), "deployment.yaml")
	if !strings.Contains(body, `reloader.stakater.com/secret-reload-on-change: "svc-secrets"`) {
		t.Errorf("no reload annotation for the service secret:\n%s", body)
	}
}

// The same Secret supplies two variables but needs one watch.
func TestReloaderMergesBothSources(t *testing.T) {
	c := base()
	c.Secrets = &config.Secrets{VaultPath: "svc/config", Keys: config.EnvKeys("TOKEN")}
	c.Env = map[string]config.EnvValue{
		"DATABASE_URL": {Secret: &config.SecretKeyRef{Name: "svc-db-app", Key: "uri"}},
		"CACHE_URL":    {Secret: &config.SecretKeyRef{Name: "svc-db-app", Key: "host"}},
	}
	body := findOutput(t, mustConfig(t, c), "deployment.yaml")
	if !strings.Contains(body, `reloader.stakater.com/secret-reload-on-change: "svc-db-app,svc-secrets"`) {
		t.Errorf("secrets not merged and sorted into one annotation:\n%s", body)
	}
}

func TestReloaderAbsentWithoutSecrets(t *testing.T) {
	body := findOutput(t, mustConfig(t, base()), "deployment.yaml")
	if strings.Contains(body, "reloader.stakater.com") {
		t.Errorf("a service with no secrets got a reload annotation:\n%s", body)
	}
}

// Duplicate annotations keys can drop the Alloy scrape settings.
func TestAnnotationsShareOneBlock(t *testing.T) {
	c := base()
	c.Env = map[string]config.EnvValue{
		"DATABASE_URL": {Secret: &config.SecretKeyRef{Name: "svc-db-app", Key: "uri"}},
	}
	body := findOutput(t, mustConfig(t, c), "deployment.yaml")

	if n := strings.Count(body, "annotations:"); n != 1 {
		t.Errorf("%d `annotations:` keys, want 1 - a duplicate key drops one block:\n%s", n, body)
	}
	for _, want := range []string{"k8s.grafana.com/scrape", "reloader.stakater.com"} {
		if !strings.Contains(body, want) {
			t.Errorf("%s missing from the merged block:\n%s", want, body)
		}
	}
}

func TestReloaderOnACronJobWithoutMetrics(t *testing.T) {
	c := base()
	c.Kind = "cronjob"
	c.Schedule = "0 3 * * *"
	c.Env = map[string]config.EnvValue{
		"DATABASE_URL": {Secret: &config.SecretKeyRef{Name: "svc-db-app", Key: "uri"}},
	}
	body := findOutput(t, mustConfig(t, c), "cronjob.yaml")
	if !strings.Contains(body, "reloader.stakater.com/secret-reload-on-change") {
		t.Errorf("a cronjob reading a secret got no reload annotation:\n%s", body)
	}
}
