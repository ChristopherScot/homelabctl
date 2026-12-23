// Package config reads and validates config.yaml.
package config

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"strings"

	"golang.org/x/mod/semver"
	"gopkg.in/yaml.v3"
)

// Config describes one service. Start with [Defaults] when building a Config
// in Go, then call [Config.Complete].
type Config struct {
	Name string `yaml:"name"`
	Team string `yaml:"team"`

	Runtime string `yaml:"runtime"`

	// Module overrides the GitHub module path. In a monorepo the default ends
	// in <repo>/services/<name>.
	Module string `yaml:"module,omitempty"`

	// Spec enables openapi.yml and, for go-service, code generation. Turning
	// it off leaves an existing spec in place.
	Spec bool `yaml:"spec"`

	// Kind selects a Deployment with a Service or a CronJob.
	Kind string `yaml:"kind,omitempty"`

	// Schedule is required for CronJobs and invalid for services.
	Schedule string `yaml:"schedule,omitempty"`

	// TimeZone defaults to UTC for CronJobs.
	TimeZone string `yaml:"timeZone,omitempty"`

	Namespace string `yaml:"namespace,omitempty"`
	// Replicas sets the pod count. With ScaleToZero it sets the maximum.
	Replicas int `yaml:"replicas,omitempty"`

	Image     Image               `yaml:"image,omitempty"`
	Port      int                 `yaml:"port,omitempty"`
	Env       map[string]EnvValue `yaml:"env,omitempty"`
	Secrets   *Secrets            `yaml:"secrets,omitempty"`
	Ingress   *Ingress            `yaml:"ingress,omitempty"`
	Probes    *Probes             `yaml:"probes,omitempty"`
	Resources *Resources          `yaml:"resources,omitempty"`

	// ScaleToZero lets KEDA stop idle pods. Omit it for a fixed replica
	// count.
	ScaleToZero *ScaleToZero `yaml:"scaleToZero,omitempty"`

	// Hardened runs the container as UID 65532 with a read-only root
	// filesystem and a writable /tmp. It defaults to true.
	Hardened bool `yaml:"hardened"`

	// Metrics enables Alloy scrapes of /metrics by default on pods with a
	// port.
	Metrics bool `yaml:"metrics"`

	// MinVersion sets the client cutoff on routes that check Client-Version.
	// With v0.3.0 here, a client sending 0.2.0 gets HTTP 410 Gone. Requests
	// without the header pass through.
	//
	// Keep the cutoff independent of the server build so pods agree during a
	// rollout. An empty value or [DefaultMinVersion] leaves MIN_VERSION
	// unset. An explicit env entry wins.
	MinVersion string `yaml:"minVersion,omitempty"`

	// Patches merges YAML by resource kind. Lists replace the entire list,
	// including containers. A Service patch affects only the app's Service.
	Patches map[string]string `yaml:"patches,omitempty"`

	// Overrides replaces whole files, so they stop receiving updates.
	// ScaleToZero forbids patches and overrides for scale-to-zero.yaml and
	// kustomization.yaml.
	Overrides map[string]string `yaml:"overrides,omitempty"`

	// Manifests lists files beside config.yaml to copy unchanged into
	// manifests/ and include in kustomization.yaml.
	//
	// Removing a file can let Argo CD prune its resources on the next sync.
	// To skip pruning, sync the resource with the annotation
	// argocd.argoproj.io/sync-options: Prune=false before removing it.
	Manifests []string `yaml:"manifests,omitempty"`
}

type Image struct {
	// Repository is a lowercase image path without a tag. Init uses
	// ghcr.io/<owner>/<name>, or ghcr.io/<owner>/<repo>-<name> in a monorepo.
	// For another registry, change the workflow's GHCR login step after each
	// overwrite.
	Repository string `yaml:"repository,omitempty"`
}

// Secrets configures a ServiceAccount, SecretStore and ExternalSecret for one
// Vault role. VaultPath is the default path under the kv mount.
type Secrets struct {
	VaultPath string `yaml:"vaultPath"`

	Keys []SecretKey `yaml:"keys"`
}

// SecretKey maps an environment variable to a Vault property. A bare name
// selects the lowercase property at vaultPath.
//
//	keys:
//	  - NTFY_TOKEN              # reads ntfy_token at vaultPath
//	  - SHLINK_API_KEY: api-key # reads api-key at vaultPath
//	  - TOKEN: ntfy/config/grafana_token
//
// Only the External Secrets Operator (ESO) checks that the property exists,
// at sync time.
type SecretKey struct {
	Env      string
	Property string

	// Path overrides vaultPath. The same Vault role needs read access to each
	// path.
	Path string
}

// PathUnder returns the key's path or vaultPath if the key omits it.
func (k SecretKey) PathUnder(vaultPath string) string {
	if k.Path != "" {
		return k.Path
	}
	return vaultPath
}

// MarshalYAML uses a bare name when the property is implicit and the path is
// empty.
func (k SecretKey) MarshalYAML() (any, error) {
	if k.Path == "" && k.Property == strings.ToLower(k.Env) {
		return k.Env, nil
	}
	return map[string]string{k.Env: k.Ref()}, nil
}

// Ref returns path/property for a key with an explicit path, or the property
// alone.
func (k SecretKey) Ref() string {
	if k.Path == "" {
		return k.Property
	}
	return k.Path + "/" + k.Property
}

// EnvKeys maps each environment variable to its lowercase Vault property.
func EnvKeys(envs ...string) []SecretKey {
	out := make([]SecretKey, 0, len(envs))
	for _, e := range envs {
		out = append(out, SecretKey{Env: e, Property: strings.ToLower(e)})
	}
	return out
}

// UnmarshalYAML accepts a variable name or a single-entry mapping. The last
// slash in a mapped value separates the Vault path from the property.
func (k *SecretKey) UnmarshalYAML(value *yaml.Node) error {
	var env string
	if err := value.Decode(&env); err == nil {
		k.Env = env
		k.Property = strings.ToLower(env)
		return nil
	}

	var m map[string]string
	if err := value.Decode(&m); err != nil {
		return fmt.Errorf("a secrets key must be `NAME`, `NAME: vault-property` or `NAME: other/path/property`")
	}
	if len(m) != 1 {
		return fmt.Errorf("a secrets key mapping must have exactly one entry, got %d", len(m))
	}
	for env, ref := range m {
		k.Env = env
		if i := strings.LastIndex(ref, "/"); i >= 0 {
			k.Path, k.Property = ref[:i], ref[i+1:]
		} else {
			k.Property = ref
		}
	}
	return nil
}

// EnvValue holds a literal or a key in a Kubernetes Secret. For example,
// DATABASE_URL can follow CloudNativePG's rotating uri key.
type EnvValue struct {
	// Literal supplies the value if Secret is nil.
	Literal string
	// Secret references one key in the pod's namespace.
	Secret *SecretKeyRef
}

// SecretKeyRef names a key in a Kubernetes Secret in the pod's namespace.
type SecretKeyRef struct {
	Name string `yaml:"name"`
	Key  string `yaml:"key"`
}

// EnvLiteral returns an [EnvValue] that uses v directly.
func EnvLiteral(v string) EnvValue { return EnvValue{Literal: v} }

// UnmarshalYAML accepts a scalar or a secretKeyRef with both name and key.
func (v *EnvValue) UnmarshalYAML(value *yaml.Node) error {
	var lit string
	if err := value.Decode(&lit); err == nil {
		v.Literal = lit
		return nil
	}

	var m struct {
		SecretKeyRef *SecretKeyRef `yaml:"secretKeyRef"`
	}
	if err := value.Decode(&m); err != nil || m.SecretKeyRef == nil {
		return fmt.Errorf("an env value must be a literal or `{secretKeyRef: {name: <secret>, key: <key>}}`")
	}
	if m.SecretKeyRef.Name == "" || m.SecretKeyRef.Key == "" {
		return fmt.Errorf("secretKeyRef needs both name and key")
	}
	v.Secret = m.SecretKeyRef
	return nil
}

// MarshalYAML returns a literal scalar or a secretKeyRef mapping.
func (v EnvValue) MarshalYAML() (any, error) {
	if v.Secret != nil {
		return map[string]any{"secretKeyRef": v.Secret}, nil
	}
	return v.Literal, nil
}

// IngressHost uses [Certifiable] for the TLS default. Set tls to false if the
// ACME challenge would fail.
//
//	hosts:
//	  - argo.home.chrisscotmartin.com   # HTTPS
//	  - argo.lab                        # HTTP
//	  - name: internal.example.com
//	    tls: false
type IngressHost struct {
	Name string
	TLS  bool

	// Public overrides ingress.public for this host.
	Public *bool

	// RateLimitRPS sets the ingress-nginx limit for this host's routes.
	// The sustained rate applies per client IP and per controller replica.
	// Bursts can exceed it. Zero omits the annotation.
	RateLimitRPS int
}

// IsPublic returns the host's public setting or the ingress default.
func (h IngressHost) IsPublic(ingressDefault bool) bool {
	if h.Public != nil {
		return *h.Public
	}
	return ingressDefault
}

// UnmarshalYAML accepts a hostname or a mapping with per-host settings.
func (h *IngressHost) UnmarshalYAML(value *yaml.Node) error {
	var name string
	if err := value.Decode(&name); err == nil {
		h.Name, h.TLS = name, Certifiable(name)
		return nil
	}
	var m struct {
		Name         string `yaml:"name"`
		TLS          *bool  `yaml:"tls"`
		Public       *bool  `yaml:"public"`
		RateLimitRPS int    `yaml:"rateLimitRPS"`
	}
	if err := value.Decode(&m); err != nil {
		return fmt.Errorf("an ingress host must be a name, or a mapping of name and tls")
	}
	if m.Name == "" {
		return fmt.Errorf("an ingress host mapping needs a name")
	}
	h.Name = m.Name
	h.TLS = Certifiable(m.Name)
	if m.TLS != nil {
		h.TLS = *m.TLS
	}
	h.Public = m.Public
	h.RateLimitRPS = m.RateLimitRPS
	return nil
}

// MarshalYAML writes a bare hostname if it preserves all settings.
func (h IngressHost) MarshalYAML() (any, error) {
	if h.TLS == Certifiable(h.Name) && h.Public == nil && h.RateLimitRPS == 0 {
		return h.Name, nil
	}
	m := map[string]any{"name": h.Name, "tls": h.TLS}
	if h.Public != nil {
		m["public"] = *h.Public
	}
	if h.RateLimitRPS > 0 {
		m["rateLimitRPS"] = h.RateLimitRPS
	}
	return m, nil
}

// IngressHosts builds hosts with TLS defaults from [Certifiable].
func IngressHosts(names ...string) []IngressHost {
	out := make([]IngressHost, 0, len(names))
	for _, n := range names {
		out = append(out, IngressHost{Name: n, TLS: Certifiable(n)})
	}
	return out
}

func vaultPathProblem(path string) string {
	switch {
	case strings.ContainsAny(path, "*+"):
		return "contains a wildcard, which neither Vault's policy nor the ExternalSecret's remoteRef reads as one"
	case strings.HasPrefix(path, "/"), strings.HasSuffix(path, "/"):
		return "must not start or end with /"
	case path != filepath.Clean(path):
		return "must be a plain path with no . or .. segments"
	case strings.Contains(path, ".."):
		return "must not traverse upwards"
	}
	return ""
}

// Certifiable selects TLS by default except for single labels, special-use
// suffixes and .lab. It cannot verify ownership or ACME reachability.
func Certifiable(host string) bool {
	i := strings.LastIndex(host, ".")
	if i < 0 {
		return false
	}
	switch strings.ToLower(host[i+1:]) {
	case "test", "example", "invalid", "localhost", // RFC 6761
		"local",    // RFC 6762, mDNS
		"internal", // ICANN-reserved for private use, 2024
		"lab":      // short LAN names in this cluster
		return false
	}
	return true
}

type Ingress struct {
	// Hosts requires at least one TLS host. Each TLS group gets its own
	// <ingress-name>-tls Secret.
	Hosts []IngressHost `yaml:"hosts"`
	// Public routes hosts through the internet-facing controller unless they
	// opt out. The default is LAN only.
	Public bool `yaml:"public,omitempty"`
	// Authelia enables forward authentication for the entire ingress. The
	// sign-in host resolves on the LAN, so all hosts must be private.
	Authelia bool `yaml:"authelia,omitempty"`

	// Path defaults to /. With /api, nginx forwards /api/pokemon as /pokemon.
	// Coordinate prefixes across services that share a host.
	Path string `yaml:"path,omitempty"`
}

type Probes struct {
	// Path sets the liveness probe and the default readiness probe.
	Path string `yaml:"path,omitempty"`

	// ReadyPath can stop traffic during a database outage without triggering
	// a restart.
	ReadyPath string `yaml:"readyPath,omitempty"`
}

// Readiness returns ReadyPath if set, otherwise Path. A nil receiver uses
// [DefaultProbePath].
func (p *Probes) Readiness() string {
	if p == nil {
		return DefaultProbePath
	}
	if p.ReadyPath != "" {
		return p.ReadyPath
	}
	return p.Path
}

type Resources struct {
	CPURequest    string `yaml:"cpuRequest,omitempty"`
	MemoryRequest string `yaml:"memoryRequest,omitempty"`
	MemoryLimit   string `yaml:"memoryLimit,omitempty"`
}

// ScaleToZero routes requests through the KEDA HTTP interceptor. Replicas
// caps the pod count.
type ScaleToZero struct {
	IdleSeconds int `yaml:"idleSeconds,omitempty"`

	// WakingPage names an HTML file beside config.yaml. While the pod
	// starts, the interceptor serves this page with a Refresh header.
	// Without a page, the request waits for a ready pod.
	WakingPage string `yaml:"wakingPage,omitempty"`
}

// DefaultIdleSeconds sets KEDA's cooldown before scaling to zero.
const DefaultIdleSeconds = 900

const (
	// KindService selects a Deployment and its Service.
	KindService = "service"
	// KindCronJob selects a CronJob that runs on the configured schedule.
	KindCronJob = "cronjob"

	// DefaultMinVersion leaves MIN_VERSION unset unless env supplies it.
	DefaultMinVersion = "v0.0.1"
)

var validKinds = map[string]bool{KindService: true, KindCronJob: true}

// DefaultPort is the container port for a service. CronJobs get no default port.
const DefaultPort = 3000

// DefaultProbePath is the health endpoint in the web service templates.
const DefaultProbePath = "/healthz"

// IsCronJob reports whether the workload runs on a schedule.
func (c *Config) IsCronJob() bool { return c.Kind == KindCronJob }

var nameRE = regexp.MustCompile(`^[a-z]([a-z0-9-]{0,38}[a-z0-9])?$`)

// Defaults returns a fresh Config. Decode YAML over it to distinguish omitted
// booleans from explicit false values.
//
// Defer map defaults to applyDefaults. yaml.v3 merges maps, so entries absent
// from the file could survive.
func Defaults() Config {
	return Config{
		Kind:      KindService,
		Replicas:  1,
		Hardened:  true,
		Metrics:   true,
		Spec:      true,
		Probes:    &Probes{Path: DefaultProbePath},
		Resources: &Resources{CPURequest: "10m"},
	}
}

// Load checks config.yaml against [Schema], applies defaults and validates
// the result.
func Load(path string) (*Config, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("read config: %w", err)
	}

	// Applying defaults first would mask an explicit replicas: 0.
	if err := validateAgainstSchema(b); err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}

	c := Defaults()
	d := yaml.NewDecoder(bytes.NewReader(b))
	d.KnownFields(true)
	if err := d.Decode(&c); err != nil && !errors.Is(err, io.EOF) {
		return nil, fmt.Errorf("parse %s: %w", path, err)
	}
	if err := c.Complete(); err != nil {
		return nil, err
	}
	return &c, nil
}

func (c *Config) applyDefaults() {
	if c.Kind == "" {
		c.Kind = KindService
	}
	if c.Namespace == "" {
		c.Namespace = c.Name
	}
	// Only Go callers can use zero for an omitted replica count.
	if c.Replicas == 0 {
		c.Replicas = 1
	}
	// CronJobs opt into a port for metrics.
	if c.Port == 0 && !c.IsCronJob() {
		c.Port = DefaultPort
	}
	if c.Probes == nil {
		c.Probes = &Probes{Path: DefaultProbePath}
	} else if c.Probes.Path == "" {
		c.Probes.Path = DefaultProbePath
	}
	if c.Resources == nil {
		c.Resources = &Resources{}
	}
	if c.Resources.CPURequest == "" {
		c.Resources.CPURequest = "10m"
	}
	req, limit := memoryDefaults(c.Runtime)
	if c.Resources.MemoryRequest == "" {
		c.Resources.MemoryRequest = req
	}
	if c.Resources.MemoryLimit == "" {
		c.Resources.MemoryLimit = limit
	}
	if c.ScaleToZero != nil && c.ScaleToZero.IdleSeconds == 0 {
		c.ScaleToZero.IdleSeconds = DefaultIdleSeconds
	}
}

// pokedex-web ran out of memory after five hours under the 64Mi Go limit.
func memoryDefaults(runtime string) (request, limit string) {
	switch runtime {
	case "node-service":
		return "96Mi", "256Mi"
	default:
		return "32Mi", "64Mi"
	}
}

// Complete applies defaults in place, even if [Config.Validate] fails.
func (c *Config) Complete() error {
	c.applyDefaults()
	return c.Validate()
}

// Validate reports problems together without mutating c. Only [Load] checks
// the YAML against [Schema].
func (c Config) Validate() error {
	var errs []string
	add := func(f string, a ...any) { errs = append(errs, fmt.Sprintf(f, a...)) }

	if c.Name == "" {
		add("name is required")
	} else if !nameRE.MatchString(c.Name) {
		add("name %q must be a DNS label: lowercase alphanumeric and hyphens, starting with a letter", c.Name)
	}
	if c.Team == "" {
		add("team is required")
	}
	if c.Replicas < 0 {
		add("replicas cannot be negative; got %d", c.Replicas)
	}
	if c.Kind != "" && !validKinds[c.Kind] {
		add("kind %q is not one of: service, cronjob", c.Kind)
	}
	if c.IsCronJob() {
		if c.Schedule == "" {
			add("schedule is required for kind: cronjob")
		}
		if c.Ingress != nil {
			add("kind: cronjob cannot have an ingress; a job that exits serves no traffic")
		}
	} else if c.Schedule != "" {
		add("schedule is only meaningful for kind: cronjob")
	}
	if c.Runtime == "" {
		add("runtime is required; see `homelabctl init --help` for the registered runtimes")
	}
	// semver.IsValid accepts shorthand like "v0.3".
	if c.MinVersion != "" && semver.Canonical(c.MinVersion) != c.MinVersion {
		add("minVersion %q is not a full semantic version; write all three parts with the leading v, as `v0.3.0`", c.MinVersion)
	}
	if c.Secrets != nil {
		if c.Secrets.VaultPath == "" {
			add("secrets.vaultPath is required when secrets is set")
		}
		if len(c.Secrets.Keys) == 0 {
			add("secrets.keys must list at least one key")
		}
		if bad := vaultPathProblem(c.Secrets.VaultPath); bad != "" {
			add("secrets.vaultPath %q %s - it is used verbatim as both a Vault "+
				"policy path and the key ESO fetches, so it must name one "+
				"literal path",
				c.Secrets.VaultPath, bad)
		}
		seenEnv := map[string]bool{}
		for i, k := range c.Secrets.Keys {
			switch {
			case k.Env == "":
				add("secrets.keys[%d] has no environment variable name", i)
			case seenEnv[k.Env]:
				add("secrets.keys sets %s twice", k.Env)
			}
			seenEnv[k.Env] = true

			if k.Property == "" {
				add("secrets.keys %s names no property", k.Env)
			}
			if k.Path != "" {
				if bad := vaultPathProblem(k.Path); bad != "" {
					add("secrets.keys %s reads from %q, which %s - it is used verbatim "+
						"as both a Vault policy path and the key ESO fetches, so it "+
						"must name one literal path",
						k.Env, k.Path, bad)
				}
			}
		}
	}
	if c.Ingress != nil {
		if len(c.Ingress.Hosts) == 0 {
			add("ingress.hosts must list at least one hostname")
		}
		if p := c.Ingress.Path; p != "" {
			switch {
			case !strings.HasPrefix(p, "/"):
				add("ingress.path %q must start with /", p)
			case p != "/" && strings.HasSuffix(p, "/"):
				add("ingress.path %q must not end with / (use %q)", p, strings.TrimRight(p, "/"))
			case strings.Contains(p, "//"):
				add("ingress.path %q has an empty segment", p)
			}
		}
		seen := map[string]bool{}
		certified := 0
		for i, h := range c.Ingress.Hosts {
			switch {
			case h.Name == "":
				add("ingress.hosts[%d] has no name", i)
			case seen[h.Name]:
				add("ingress.hosts lists %q twice", h.Name)
			}
			seen[h.Name] = true
			if h.TLS {
				certified++
			}
			if h.TLS && !Certifiable(h.Name) {
				add("ingress.hosts[%d]: %q asks for tls, but no public CA will issue for it - "+
					"a single-label name or a private suffix cannot be validated", i, h.Name)
			}
		}
		if len(c.Ingress.Hosts) > 0 && certified == 0 {
			add("ingress.hosts has no name that can get a certificate, so the service would be plain HTTP only; " +
				"add an externally-resolvable hostname, or drop the ingress")
		}
		if c.Ingress.Authelia {
			for _, h := range c.Ingress.Hosts {
				if h.IsPublic(c.Ingress.Public) {
					add("ingress.authelia cannot cover %s, which is public: the auth host resolves on the LAN only, so off-LAN requests would dead-end", h.Name)
				}
			}
		}
	}
	if s := c.ScaleToZero; s != nil {
		switch {
		case c.IsCronJob():
			add("scaleToZero is for a long-running service; a cronjob already runs only when scheduled")
		case c.Ingress == nil:
			add("scaleToZero needs an ingress: a sleeping service is woken by a request arriving through the KEDA interceptor, and only the Ingress sends it there")
		case c.Ingress.Path != "" && c.Ingress.Path != "/":
			// nginx strips the prefix before KEDA can use it to distinguish
			// services on the same host.
			add("scaleToZero cannot be combined with ingress.path %q: the KEDA interceptor sees the path after nginx strips the prefix, so it could not tell this service's requests from another's on the same host", c.Ingress.Path)
		}
		if s.IdleSeconds < 0 {
			add("scaleToZero.idleSeconds cannot be negative; got %d", s.IdleSeconds)
		}
		// filepath.Base also accepts the directory names "." and "..".
		if p := s.WakingPage; p != "" && (p != filepath.Base(p) || p == "." || p == "..") {
			add("scaleToZero.wakingPage %q must be a file in the service directory, not a path", p)
		}
	}
	if len(errs) > 0 {
		return fmt.Errorf("invalid config:\n  - %s", strings.Join(errs, "\n  - "))
	}
	return nil
}
