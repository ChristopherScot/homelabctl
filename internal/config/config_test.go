package config

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"
)

func TestValidateReportsAllProblemsAtOnce(t *testing.T) {
	err := (&Config{}).Validate()
	if err == nil {
		t.Fatal("empty config validated")
	}
	for _, want := range []string{"name is required", "team is required", "runtime is required"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("error missing %q; got:\n%s", want, err)
		}
	}
}

// Off-LAN clients cannot resolve the Authelia sign-in host.
func TestPublicIngressRejectsAuthelia(t *testing.T) {
	c := &Config{Name: "a", Team: "t", Runtime: "go-service",
		Ingress: &Ingress{Hosts: IngressHosts("h.example.com"), Public: true, Authelia: true}}
	if err := c.Validate(); err == nil || !strings.Contains(err.Error(), "authelia") {
		t.Errorf("Validate() = %v, want an authelia/public conflict", err)
	}
}

func TestDefaultsAppliedByValidate(t *testing.T) {
	c := Defaults()
	c.Name, c.Team, c.Runtime = "a", "t", "go-service"
	if err := c.Complete(); err != nil {
		t.Fatalf("Validate() = %v", err)
	}
	if c.Namespace != "a" || c.Replicas != 1 || !c.Hardened {
		t.Errorf("defaults not applied: ns=%q replicas=%d hardened=%v", c.Namespace, c.Replicas, c.Hardened)
	}
}

func TestInvalidNameRejected(t *testing.T) {
	for _, n := range []string{"With-Caps", "1leading", "has_underscore", "-leading"} {
		c := &Config{Name: n, Team: "t", Runtime: "go-service"}
		if err := c.Validate(); err == nil {
			t.Errorf("name %q was accepted", n)
		}
	}
}

func TestCronJobValidation(t *testing.T) {
	for _, tc := range []struct {
		name string
		mut  func(*Config)
		want string
	}{
		{"schedule required", func(c *Config) { c.Kind = KindCronJob }, "schedule is required"},
		{"no ingress", func(c *Config) {
			c.Kind, c.Schedule = KindCronJob, "* * * * *"
			c.Ingress = &Ingress{Hosts: IngressHosts("h.example.com")}
		}, "cannot have an ingress"},
		{"schedule needs cronjob", func(c *Config) { c.Schedule = "* * * * *" }, "only meaningful for kind: cronjob"},
		{"unknown kind", func(c *Config) { c.Kind = "daemonset" }, "not one of"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c := &Config{Name: "svc", Team: "t", Runtime: "go-service", Port: 3000}
			tc.mut(c)
			err := c.Validate()
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Errorf("Validate() = %v, want an error containing %q", err, tc.want)
			}
		})
	}
}

// A caller may fix one field and validate the same Config again.
func TestValidateDoesNotMutate(t *testing.T) {
	c := Config{Name: "svc"} // missing team and runtime
	if err := c.Validate(); err == nil {
		t.Fatal("Validate() accepted a config with no runtime or image")
	}
	if c.Kind != "" || c.Replicas != 0 || c.Port != 0 || c.Probes != nil || c.Resources != nil {
		t.Errorf("Validate() mutated the Config: kind=%q replicas=%d port=%d probes=%v resources=%v",
			c.Kind, c.Replicas, c.Port, c.Probes, c.Resources)
	}
}

func TestCompleteAppliesDefaults(t *testing.T) {
	c := Config{Name: "svc", Team: "t", Runtime: "go-service",
		Image: Image{Repository: "ghcr.io/o/svc"}}
	if err := c.Complete(); err != nil {
		t.Fatalf("Complete() = %v", err)
	}
	if c.Kind != KindService || c.Replicas != 1 || c.Port != DefaultPort ||
		c.Probes == nil || c.Resources == nil {
		t.Errorf("Complete() left the Config incomplete: %+v", c)
	}
}

func TestOmittedFieldsKeepTheirDefaults(t *testing.T) {
	c := loadYAML(t, "name: a\nteam: t\nruntime: go-service\n")

	if !c.Hardened {
		t.Error("hardened defaulted to false; an omitted key shipped an unhardened pod")
	}
	if !c.Metrics {
		t.Error("metrics defaulted to false; the pod would never be scraped")
	}
	if !c.Spec {
		t.Error("spec defaulted to false; the service would scaffold specless")
	}
	if c.Port != DefaultPort {
		t.Errorf("port = %d, want %d", c.Port, DefaultPort)
	}
	if c.Probes.Path != DefaultProbePath {
		t.Errorf("probes.path = %q, want %q", c.Probes.Path, DefaultProbePath)
	}
	if c.Resources.MemoryLimit != "64Mi" {
		t.Errorf("resources.memoryLimit = %q, want 64Mi", c.Resources.MemoryLimit)
	}
}

func TestExplicitFalseOverridesTheDefault(t *testing.T) {
	c := loadYAML(t, "name: a\nteam: t\nruntime: go-service\nhardened: false\nspec: false\n")

	if c.Hardened {
		t.Error("hardened: false was ignored")
	}
	if c.Spec {
		t.Error("spec: false was ignored")
	}
	if !c.Metrics {
		t.Error("metrics was disabled by a neighbouring key")
	}
}

func TestPartialNestedBlockKeepsSiblingDefaults(t *testing.T) {
	c := loadYAML(t, "name: a\nteam: t\nruntime: go-service\n"+
		"resources:\n  cpuRequest: 50m\n")

	if c.Resources.CPURequest != "50m" {
		t.Errorf("cpuRequest = %q, want 50m", c.Resources.CPURequest)
	}
	if c.Resources.MemoryRequest != "32Mi" {
		t.Errorf("memoryRequest = %q, want the default 32Mi", c.Resources.MemoryRequest)
	}
}

func TestTypoIsRejected(t *testing.T) {
	if _, err := loadYAMLErr(t, "name: a\nteam: t\nruntime: go-service\nhardend: false\n"); err == nil {
		t.Fatal("`hardend: false` was accepted; it would ship an unhardened deploy")
	}
}

// The old top-level key check missed ingress.publik and left the service on
// the LAN.
func TestNestedTypoIsRejected(t *testing.T) {
	_, err := loadYAMLErr(t, "name: a\nteam: t\nruntime: go-service\n"+
		"ingress:\n  hosts: [h.example.com]\n  publik: true\n")
	if err == nil {
		t.Fatal("`ingress.publik` was accepted; the ingress would not be public")
	}
	if !strings.Contains(err.Error(), "publik") {
		t.Errorf("error does not name the offending key: %v", err)
	}
}

func TestEmptyFileReportsMissingFieldsNotAParseError(t *testing.T) {
	_, err := loadYAMLErr(t, "")
	if err == nil {
		t.Fatal("an empty config validated")
	}
	if strings.Contains(err.Error(), "EOF") {
		t.Errorf("empty file reported as a parse failure: %v", err)
	}
	if !strings.Contains(err.Error(), "name is required") {
		t.Errorf("error does not say what to fix: %v", err)
	}
}

func loadYAML(t *testing.T, body string) *Config {
	t.Helper()
	c, err := loadYAMLErr(t, body)
	if err != nil {
		t.Fatalf("Load() = %v", err)
	}
	return c
}

func loadYAMLErr(t *testing.T, body string) (*Config, error) {
	t.Helper()
	path := filepath.Join(t.TempDir(), "config.yaml")
	if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
	return Load(path)
}

func TestSecretKeysDeriveOrStateTheirProperty(t *testing.T) {
	c := loadYAML(t, "name: a\nteam: t\nruntime: go-service\n"+
		"secrets:\n  vaultPath: shlink\n  keys:\n"+
		"    - NTFY_TOKEN\n"+
		"    - SHLINK_API_KEY: api-key\n")

	want := []SecretKey{
		{Env: "NTFY_TOKEN", Property: "ntfy_token"},
		{Env: "SHLINK_API_KEY", Property: "api-key"},
	}
	if len(c.Secrets.Keys) != len(want) {
		t.Fatalf("got %d keys, want %d", len(c.Secrets.Keys), len(want))
	}
	for i, w := range want {
		if c.Secrets.Keys[i] != w {
			t.Errorf("key %d = %+v, want %+v", i, c.Secrets.Keys[i], w)
		}
	}
}

// A missing list marker can turn two entries into one mapping.
func TestMultiEntrySecretKeyMappingIsRejected(t *testing.T) {
	_, err := loadYAMLErr(t, "name: a\nteam: t\nruntime: go-service\n"+
		"secrets:\n  vaultPath: p\n  keys:\n    - A: one\n      B: two\n")
	if err == nil {
		t.Fatal("a two-entry mapping was accepted")
	}
}

// ESO looks up literal keys. The same path goes into a Vault policy where a
// wildcard could widen access.
func TestVaultPathMustNameOneLiteralPath(t *testing.T) {
	for _, bad := range []string{"*", "shlink/*", "kv/*", "../other", "a/../../b", "/leading", "trailing/"} {
		c := Defaults()
		c.Name, c.Team, c.Runtime = "mysvc", "t", "go-service"
		c.Secrets = &Secrets{VaultPath: bad, Keys: EnvKeys("TOK")}
		if err := c.Complete(); err == nil {
			t.Errorf("vaultPath %q was accepted", bad)
		}
	}
}

// A redirector can read the API key of the service it fronts.
func TestVaultPathMayNameAnotherService(t *testing.T) {
	for _, ok := range []string{"shlink", "approvald/config", "mysvc", "team/mysvc/config"} {
		c := Defaults()
		c.Name, c.Team, c.Runtime = "mysvc", "t", "go-service"
		c.Secrets = &Secrets{VaultPath: ok, Keys: EnvKeys("TOK")}
		if err := c.Complete(); err != nil {
			t.Errorf("vaultPath %q was refused: %v", ok, err)
		}
	}
}

func TestIngressPathMustBeAUsablePrefix(t *testing.T) {
	for _, bad := range []string{"api", "/api/", "/a//b"} {
		c := Defaults()
		c.Name, c.Team, c.Runtime = "svc", "t", "go-service"
		c.Ingress = &Ingress{Hosts: IngressHosts("svc.example.com"), Path: bad}
		if err := c.Complete(); err == nil {
			t.Errorf("ingress.path %q was accepted", bad)
		}
	}
	for _, ok := range []string{"", "/", "/api", "/api/v2"} {
		c := Defaults()
		c.Name, c.Team, c.Runtime = "svc", "t", "go-service"
		c.Ingress = &Ingress{Hosts: IngressHosts("svc.example.com"), Path: ok}
		if err := c.Complete(); err != nil {
			t.Errorf("ingress.path %q was refused: %v", ok, err)
		}
	}
}

func TestMemoryDefaultsFollowTheRuntime(t *testing.T) {
	node := Defaults()
	node.Name, node.Team, node.Runtime = "svc", "platform", "node-service"
	node.Port = 3000
	node.Image.Repository = "ghcr.io/example/svc"
	if err := node.Complete(); err != nil {
		t.Fatalf("Complete: %v", err)
	}
	if node.Resources.MemoryLimit != "256Mi" {
		t.Errorf("node-service limit = %q, want 256Mi; a Node process does not fit in Go's",
			node.Resources.MemoryLimit)
	}

	goSvc := Defaults()
	goSvc.Name, goSvc.Team, goSvc.Runtime = "svc", "platform", "go-service"
	goSvc.Port = 8080
	goSvc.Image.Repository = "ghcr.io/example/svc"
	if err := goSvc.Complete(); err != nil {
		t.Fatalf("Complete: %v", err)
	}
	if goSvc.Resources.MemoryLimit != "64Mi" {
		t.Errorf("go-service limit = %q, want 64Mi unchanged", goSvc.Resources.MemoryLimit)
	}
}

func TestExplicitResourcesOverrideTheRuntimeDefault(t *testing.T) {
	c := Defaults()
	c.Name, c.Team, c.Runtime = "svc", "platform", "node-service"
	c.Port = 3000
	c.Image.Repository = "ghcr.io/example/svc"
	c.Resources = &Resources{CPURequest: "10m", MemoryRequest: "200Mi", MemoryLimit: "512Mi"}
	if err := c.Complete(); err != nil {
		t.Fatalf("Complete: %v", err)
	}
	if c.Resources.MemoryLimit != "512Mi" || c.Resources.MemoryRequest != "200Mi" {
		t.Errorf("explicit resources were overwritten: %+v", c.Resources)
	}
}

func TestRangeErrorsSayAtLeastAndAtMost(t *testing.T) {
	for _, tc := range []struct{ in, want string }{
		{"minimum: got -1, want 1", "minimum: got -1, want at least 1"},
		{"maximum: got 99,999, want 65,535", "maximum: got 99,999, want at most 65,535"},
		{"type: got string, want integer", "type: got string, want integer"},
	} {
		if got := clarifyBound(tc.in); got != tc.want {
			t.Errorf("clarifyBound(%q) = %q, want %q", tc.in, got, tc.want)
		}
	}
}

func TestReplicasAboveOneAreValid(t *testing.T) {
	for _, n := range []int{1, 2, 3, 10} {
		c := Defaults()
		c.Name, c.Team, c.Runtime = "svc", "platform", "go-service"
		c.Port = 8080
		c.Image.Repository = "ghcr.io/example/svc"
		c.Replicas = n
		if err := c.Complete(); err != nil {
			t.Errorf("replicas: %d was rejected: %v", n, err)
		}
	}
	// Complete treats zero as unset in Go. For YAML input, Load rejects
	// replicas: 0 before calling Complete.
	c := Defaults()
	c.Name, c.Team, c.Runtime = "svc", "platform", "go-service"
	c.Port = 8080
	c.Image.Repository = "ghcr.io/example/svc"
	c.Replicas = 0
	if err := c.Complete(); err != nil {
		t.Errorf("an unset replicas should default, not fail: %v", err)
	}
	if c.Replicas != 1 {
		t.Errorf("unset replicas defaulted to %d, want 1", c.Replicas)
	}
	c.Replicas = -1
	if err := c.Complete(); err == nil {
		t.Error("replicas: -1 was accepted")
	}
}

func TestSecretKeyCanNameAnotherVaultPath(t *testing.T) {
	c := loadYAML(t, "name: a\nteam: t\nruntime: go-service\n"+
		"secrets:\n  vaultPath: cert-manager/route53\n  keys:\n"+
		"    - AWS_ACCESS_KEY_ID: access_key_id\n"+
		"    - NTFY_TOKEN: ntfy/config/grafana_token\n")

	want := []SecretKey{
		{Env: "AWS_ACCESS_KEY_ID", Property: "access_key_id"},
		{Env: "NTFY_TOKEN", Property: "grafana_token", Path: "ntfy/config"},
	}
	for i, w := range want {
		if c.Secrets.Keys[i] != w {
			t.Errorf("key %d = %+v, want %+v", i, c.Secrets.Keys[i], w)
		}
	}
	if got := want[0].PathUnder("cert-manager/route53"); got != "cert-manager/route53" {
		t.Errorf("PathUnder() = %q, want the service's own path", got)
	}
	if got := want[1].PathUnder("cert-manager/route53"); got != "ntfy/config" {
		t.Errorf("PathUnder() = %q, want ntfy/config", got)
	}
}

func TestSecretKeyRoundTrips(t *testing.T) {
	for _, k := range []SecretKey{
		{Env: "NTFY_TOKEN", Property: "ntfy_token"},
		{Env: "SHLINK_API_KEY", Property: "api-key"},
		{Env: "NTFY_TOKEN", Property: "grafana_token", Path: "ntfy/config"},
		// Encoding this key as a bare name would preserve the property
		// but lose the path.
		{Env: "NTFY_TOKEN", Property: "ntfy_token", Path: "ntfy/config"},
	} {
		out, err := yaml.Marshal([]SecretKey{k})
		if err != nil {
			t.Fatalf("marshalling %+v: %v", k, err)
		}
		var back []SecretKey
		if err := yaml.Unmarshal(out, &back); err != nil {
			t.Fatalf("re-reading %q: %v", out, err)
		}
		if len(back) != 1 || back[0] != k {
			t.Errorf("round-trip of %+v via %q gave %+v", k, out, back)
		}
	}
}

// Per-key paths also go into the Vault policy.
func TestSecretKeyPathMustNameOneLiteralPath(t *testing.T) {
	for _, bad := range []string{"*/x", "kv/*/x", "../other/x", "/leading/x"} {
		c := Defaults()
		c.Name, c.Team, c.Runtime = "mysvc", "t", "go-service"
		c.Secrets = &Secrets{VaultPath: "mysvc/config", Keys: []SecretKey{
			{Env: "TOK", Property: "tok", Path: strings.TrimSuffix(bad, "/x")},
		}}
		if err := c.Complete(); err == nil {
			t.Errorf("a key reading from %q was accepted", bad)
		}
	}
}

func TestSecretKeyMustNameAProperty(t *testing.T) {
	_, err := loadYAMLErr(t, "name: a\nteam: t\nruntime: go-service\n"+
		"secrets:\n  vaultPath: p\n  keys:\n    - TOK: ntfy/config/\n")
	if err == nil {
		t.Fatal("a key naming no property was accepted")
	}
}

func TestDuplicateSecretKeyEnvIsRejected(t *testing.T) {
	_, err := loadYAMLErr(t, "name: a\nteam: t\nruntime: go-service\n"+
		"secrets:\n  vaultPath: p\n  keys:\n    - TOK: one\n    - TOK: two\n")
	if err == nil {
		t.Fatal("a duplicated environment variable was accepted")
	}
}

func TestMinVersionMustBeSemver(t *testing.T) {
	for _, bad := range []string{"0.3.0", "latest", "v0.3", "banana", "v0.3.0-"} {
		c := Defaults()
		c.Name, c.Team, c.Runtime = "svc", "t", "go-service"
		c.MinVersion = bad
		if err := c.Complete(); err == nil {
			t.Errorf("minVersion %q was accepted", bad)
		}
	}
}

func TestMinVersionAcceptsAVPrefixedSemver(t *testing.T) {
	c := Defaults()
	c.Name, c.Team, c.Runtime = "svc", "t", "go-service"
	c.MinVersion = "v0.3.0"
	if err := c.Complete(); err != nil {
		t.Errorf("v0.3.0 was rejected: %v", err)
	}
}

func TestMinVersionDefaultsToAbsent(t *testing.T) {
	if got := Defaults().MinVersion; got != "" {
		t.Errorf("Defaults().MinVersion = %q, want empty", got)
	}
}

// Init marshals the Config. An earlier IngressHost.MarshalYAML dropped
// rateLimitRPS when rewriting the file.
func TestAnIngressHostSurvivesARoundTrip(t *testing.T) {
	yes := true
	for _, h := range []IngressHost{
		{Name: "svc.example.com", TLS: true, Public: &yes, RateLimitRPS: 20},
		{Name: "svc.example.com", TLS: true, RateLimitRPS: 5},
		{Name: "svc.home.example.com", TLS: true},
	} {
		raw, err := yaml.Marshal([]IngressHost{h})
		if err != nil {
			t.Fatal(err)
		}
		var back []IngressHost
		if err := yaml.Unmarshal(raw, &back); err != nil {
			t.Fatalf("%s: %v\n%s", h.Name, err, raw)
		}
		if len(back) != 1 {
			t.Fatalf("%s: got %d hosts", h.Name, len(back))
		}
		got := back[0]
		if got.Name != h.Name || got.TLS != h.TLS || got.RateLimitRPS != h.RateLimitRPS {
			t.Errorf("host did not survive being written back:\n got %+v\nwant %+v\n yaml:\n%s",
				got, h, raw)
		}
	}
}
