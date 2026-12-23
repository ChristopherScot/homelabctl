package main

import (
	"strings"
	"testing"

	"github.com/ChristopherScot/homelabctl/internal/config"
)

// A Deployment can set variables that config.yaml lacks. Regenerating it can
// remove settings the service needs at startup.
func TestEnvDriftIsBlocking(t *testing.T) {
	c := &config.Config{Name: "svc", Team: "t", Runtime: "go-service", Port: 3000,
		Env: map[string]config.EnvValue{"KEEP": config.EnvLiteral("1")}}
	if err := c.Complete(); err != nil {
		t.Fatal(err)
	}
	live := &liveState{Env: []string{"PORT", "KEEP", "BASE_URL", "NTFY_URL"}}

	f := checkEnvDrift(c, live)
	if len(f) != 1 || !f[0].Blocking {
		t.Fatalf("expected one blocking finding, got %+v", f)
	}
	for _, want := range []string{"BASE_URL", "NTFY_URL"} {
		if !strings.Contains(f[0].Message, want) {
			t.Errorf("finding does not name the dropped var %q: %s", want, f[0].Message)
		}
	}
	if strings.Contains(f[0].Message, "KEEP") {
		t.Error("a declared var was reported as dropped")
	}
}

// The renderer can supply PORT without an env entry.
func TestPortIsNotReportedAsDrift(t *testing.T) {
	c := &config.Config{Name: "svc", Team: "t", Runtime: "go-service", Port: 3000}
	_ = c.Complete()
	if f := checkEnvDrift(c, &liveState{Env: []string{"PORT"}}); len(f) != 0 {
		t.Errorf("PORT reported as drift: %+v", f)
	}
}

// The Vault role still names the old ServiceAccount after a rename.
func TestServiceAccountRenameIsBlocking(t *testing.T) {
	c := &config.Config{Name: "newname", Team: "t", Runtime: "go-service", Port: 3000,
		Secrets: &config.Secrets{VaultPath: "p", Keys: config.EnvKeys("K")}}
	_ = c.Complete()

	f := checkServiceAccount(c, &liveState{ServiceAccount: "oldname"})
	if len(f) != 1 || !f[0].Blocking {
		t.Fatalf("expected a blocking finding, got %+v", f)
	}
	// Allow both names during the transition so existing pods can still
	// authenticate.
	if !strings.Contains(f[0].Fix, "oldname,newname") {
		t.Errorf("fix should show adding both names, got: %s", f[0].Fix)
	}
}

func TestNoFindingWhenServiceAccountMatches(t *testing.T) {
	c := &config.Config{Name: "svc", Team: "t", Runtime: "go-service", Port: 3000,
		Secrets: &config.Secrets{VaultPath: "p", Keys: config.EnvKeys("K")}}
	_ = c.Complete()
	if f := checkServiceAccount(c, &liveState{ServiceAccount: "svc"}); len(f) != 0 {
		t.Errorf("matching SA reported as drift: %+v", f)
	}
}

// Removing secrets drops serviceAccountName and returns the pod to the default
// account.
func TestDroppingSecretsRevertsToDefaultAccount(t *testing.T) {
	c := &config.Config{Name: "svc", Team: "t", Runtime: "go-service", Port: 3000}
	if err := c.Complete(); err != nil {
		t.Fatal(err)
	}
	f := checkServiceAccount(c, &liveState{ServiceAccount: "svc"})
	if len(f) != 1 || !f[0].Blocking {
		t.Fatalf("expected a blocking finding, got %+v", f)
	}
	if !strings.Contains(f[0].Message, "default") {
		t.Errorf("finding should say the pod reverts to the default account: %s", f[0].Message)
	}
}

func TestDefaultAccountIsNotDrift(t *testing.T) {
	c := &config.Config{Name: "svc", Team: "t", Runtime: "go-service", Port: 3000}
	_ = c.Complete()
	if f := checkServiceAccount(c, &liveState{ServiceAccount: "default"}); len(f) != 0 {
		t.Errorf("an unset ServiceAccount reported as drift: %+v", f)
	}
}

// API_KEY can move from an explicit env entry to a Secret imported through
// envFrom. The variable remains available to the pod.
func TestEnvDriftIgnoresSecretKeys(t *testing.T) {
	c := &config.Config{
		Name: "svc", Team: "t", Runtime: "go-service", Port: 3000,
		Image:   config.Image{Repository: "ghcr.io/o/svc"},
		Env:     map[string]config.EnvValue{"API_URL": config.EnvLiteral("http://x")},
		Secrets: &config.Secrets{VaultPath: "svc", Keys: config.EnvKeys("API_KEY")},
	}
	_ = c.Complete()

	live := &liveState{Env: []string{"PORT", "API_URL", "API_KEY"}}
	if f := checkEnvDrift(c, live); len(f) != 0 {
		t.Errorf("reported drift for a secret-provided env var: %v", f[0].Message)
	}
}

func TestEnvDriftStillCatchesAnUndeclaredVar(t *testing.T) {
	c := &config.Config{
		Name: "svc", Team: "t", Runtime: "go-service", Port: 3000,
		Image:   config.Image{Repository: "ghcr.io/o/svc"},
		Secrets: &config.Secrets{VaultPath: "svc", Keys: config.EnvKeys("API_KEY")},
	}
	_ = c.Complete()

	live := &liveState{Env: []string{"PORT", "API_KEY", "FORGOTTEN"}}
	f := checkEnvDrift(c, live)
	if len(f) != 1 || !strings.Contains(f[0].Message, "FORGOTTEN") {
		t.Errorf("did not catch an undeclared env var: %v", f)
	}
}
