// Package config reads and validates the service settings in config.yaml. The
// runtime and manifest renderer share these settings.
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

	// Runtime selects the scaffold and build steps, such as go-service or
	// node-service.
	Runtime string `yaml:"runtime"`

	// Module overrides the Go module path that init derives from the
	// GitHub owner and service name. In a monorepo the default ends in
	// <repo>/services/<name>. Set Module if consumers fetch the code from
	// a different path, such as a repository with a go- prefix.
	Module string `yaml:"module,omitempty"`

	// Spec enables openapi.yml. The go-service runtime also generates
	// server and client code. Disabling Spec leaves an existing contract
	// in place.
	Spec bool `yaml:"spec"`

	// Kind selects a Deployment with a Service or a scheduled CronJob.
	// Both can use the same runtime.
	Kind string `yaml:"kind,omitempty"`

	// Schedule is the cron expression for a CronJob. Services must omit
	// it.
	Schedule string `yaml:"schedule,omitempty"`

	// TimeZone sets the CronJob schedule's time zone. The renderer uses
	// UTC if this field is empty.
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

	// ScaleToZero routes requests through KEDA so an idle service can
	// scale down to zero pods. Omit the block for a fixed replica count.
	ScaleToZero *ScaleToZero `yaml:"scaleToZero,omitempty"`

	// Hardened runs the container as UID 65532 with a read-only root
	// filesystem and a writable /tmp. It defaults to true.
	Hardened bool `yaml:"hardened"`

	// Metrics controls Alloy scrape annotations for /metrics on pods with
	// a port. It defaults to true.
	Metrics bool `yaml:"metrics"`

	// MinVersion sets the oldest client version the scaffolded servers
	// accept. Write v0.3.0 here and send 0.3.0 in Client-Version. The
	// servers return HTTP 410 Gone on checked routes for older clients.
	// Missing or unparseable versions pass through.
	//
	// Raise the minimum to retire a broken client. A browser can keep
	// polling with old code after a deploy, and a client fix needn't
	// change the API version. Using the server build as the minimum would
	// make the result depend on which pod answered during a rollout.
	//
	// The renderer skips MIN_VERSION for an empty value or
	// [DefaultMinVersion]. An explicit env entry takes precedence.
	MinVersion string `yaml:"minVersion,omitempty"`

	// Patches maps a resource kind to a YAML fragment. Mappings merge by
	// key. A patched list replaces the whole list, including containers.
	// With ScaleToZero, a Service patch affects only the app's Service.
	Patches map[string]string `yaml:"patches,omitempty"`

	// Overrides maps a generated filename to its replacement. Use Patches
	// for smaller changes to retain updates to generated defaults.
	// ScaleToZero forbids both patches and overrides for scale-to-zero.yaml
	// and kustomization.yaml.
	Overrides map[string]string `yaml:"overrides,omitempty"`

	// Manifests lists files beside config.yaml, such as a PVC or a CNPG
	// Cluster. Render copies each file unchanged into manifests/ under the
	// output directory and lists it in the generated kustomization.yaml.
	// Naming each file keeps stray YAML out of the deployment.
	//
	// With Argo CD pruning enabled, removing a file from this list can
	// delete its resources on the next sync. Protect data-bearing
	// resources with the annotation argocd.argoproj.io/sync-options:
	// Prune=false.
	Manifests []string `yaml:"manifests,omitempty"`
}

type Image struct {
	// Repository is the lowercase registry path without a tag. Init
	// defaults to ghcr.io/<owner>/<name>, or ghcr.io/<owner>/<repo>-<name>
	// in a monorepo. The generated workflow logs in to GHCR with
	// GITHUB_TOKEN. For another registry, change the login step and
	// preserve that edit when overwriting the workflow.
	Repository string `yaml:"repository,omitempty"`
}

// Secrets configures a ServiceAccount, SecretStore and ExternalSecret for one
// Vault role. VaultPath is the default path under the kv mount.
type Secrets struct {
	VaultPath string `yaml:"vaultPath"`

	// Keys maps Vault properties to environment variables.
	Keys []SecretKey `yaml:"keys"`
}

// SecretKey maps one environment variable to a Vault property. A bare variable
// name selects the lowercase property. Use a mapping if the property has a
// different name or path.
//
//	keys:
//	  - NTFY_TOKEN              # reads ntfy_token at vaultPath
//	  - SHLINK_API_KEY: api-key # reads api-key at vaultPath
//	  - TOKEN: ntfy/config/grafana_token
//
// The External Secrets Operator (ESO) checks for the property at sync time. A
// typo can pass config validation and leave the Secret out of sync.
type SecretKey struct {
	Env      string // the environment variable inside the pod
	Property string // the property at the effective Vault path

	// Path overrides vaultPath for this key. Use it to share a credential
	// without copying it and rotating both copies. The ExternalSecret
	// keeps the same role, which needs read access to each referenced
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

// MarshalYAML uses a bare name whenever the decoder can infer the property and
// no path would be lost. All other keys need a single-entry mapping.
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

// EnvValue holds a literal or a key from an existing Kubernetes Secret. For
// example, map DATABASE_URL to the uri key in a Secret that CloudNativePG
// rotates. Naming each variable lets the drift check compare the config with
// the pod even when the operator uses different key names.
type EnvValue struct {
	// Literal supplies the value if Secret is nil.
	Literal string
	// Secret references one key in the pod's namespace.
	Secret *SecretKeyRef
}

// SecretKeyRef identifies one key in a Kubernetes Secret.
type SecretKeyRef struct {
	Name string `yaml:"name"`
	Key  string `yaml:"key"`
}

// EnvLiteral wraps a literal environment value.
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

// MarshalYAML writes a secretKeyRef mapping or a literal scalar.
func (v EnvValue) MarshalYAML() (any, error) {
	if v.Secret != nil {
		return map[string]any{"secretKeyRef": v.Secret}, nil
	}
	return v.Literal, nil
}

// IngressHost configures a hostname. A bare name uses [Certifiable] to decide
// whether to request a certificate. Set tls to false if the ACME challenge
// would fail for an otherwise eligible name.
//
//	hosts:
//	  - argo.home.chrisscotmartin.com   # HTTPS
//	  - argo.lab                        # HTTP
//	  - name: internal.example.com
//	    tls: false
type IngressHost struct {
	Name string
	TLS  bool

	// Public overrides ingress.public for this host. With a LAN default,
	// set it to true to expose one hostname.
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

// UnmarshalYAML accepts a hostname or a mapping with name and optional tls,
// public and rateLimitRPS settings.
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

// MarshalYAML writes a bare hostname if decoding it would preserve all
// settings. Otherwise it writes a mapping.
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

// vaultPathProblem reports a malformed Vault path or returns an empty string.
// Both the per-service and per-key paths go into the Vault policy and the
// ExternalSecret. A wildcard can change the policy's scope while ESO looks for
// a literal key such as shlink/*. This check catches configuration mistakes.
// Vault enforces access.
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

// Certifiable reports whether to request TLS by default. It excludes single
// labels, known special-use suffixes and the .lab names this cluster uses on
// the LAN. It checks neither domain ownership nor ACME challenge reachability.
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
	// Hosts lists the service's names. At least one must enable TLS.
	// Render groups hosts by ingress class, TLS and rate limit. Each TLS
	// group uses a Secret named <ingress-name>-tls.
	Hosts []IngressHost `yaml:"hosts"`
	// Public sets the controller for hosts without an override. False
	// keeps them on the LAN. True exposes them through the internet-facing
	// controller.
	Public bool `yaml:"public,omitempty"`
	// Authelia enables forward authentication for the entire ingress. The
	// sign-in host resolves on the LAN, so all hosts must be private.
	Authelia bool `yaml:"authelia,omitempty"`

	// Path is the URL prefix, defaulting to /. For a prefix like /api,
	// nginx forwards /api/pokemon to the service as /pokemon. Services
	// sharing a hostname must coordinate their prefixes because render
	// sees one service at a time.
	Path string `yaml:"path,omitempty"`
}

type Probes struct {
	// Path sets the liveness endpoint and supplies the default for
	// readiness.
	Path string `yaml:"path,omitempty"`

	// ReadyPath overrides the readiness endpoint. A service can fail
	// readiness while its database is unavailable, keeping traffic away
	// without triggering a liveness restart.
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

// ScaleToZero configures the KEDA HTTP interceptor. The service's
// replicas setting caps the number of pods KEDA can start.
type ScaleToZero struct {
	// IdleSeconds sets the cooldown before KEDA scales down to zero.
	IdleSeconds int `yaml:"idleSeconds,omitempty"`

	// WakingPage names an HTML file beside config.yaml. While the pod
	// starts, the interceptor serves this page with a Refresh header.
	// Without a page, the request waits for a ready pod.
	WakingPage string `yaml:"wakingPage,omitempty"`
}

// DefaultIdleSeconds keeps the service running for 15 minutes after use.
const DefaultIdleSeconds = 900

// Workload kinds for generated Kubernetes manifests.
const (
	KindService = "service"
	KindCronJob = "cronjob"

	// DefaultMinVersion is the explicit equivalent of omitting minVersion.
	// Both leave MIN_VERSION unset unless env supplies it.
	DefaultMinVersion = "v0.0.1"
)

var validKinds = map[string]bool{KindService: true, KindCronJob: true}

// DefaultPort is the service port. Keep it in sync with the schema.
const DefaultPort = 3000

// DefaultProbePath is the health endpoint in the service templates.
const DefaultProbePath = "/healthz"

// IsCronJob reports whether the workload runs on a schedule.
func (c *Config) IsCronJob() bool { return c.Kind == KindCronJob }

var nameRE = regexp.MustCompile(`^[a-z]([a-z0-9-]{0,38}[a-z0-9])?$`)

// Defaults returns a fresh Config for each decode. Loading YAML over it
// preserves omitted settings while honouring explicit false values. Each
// caller gets its own Probes and Resources.
//
// Set collection defaults in applyDefaults. yaml.v3 merges a decoded map into
// an existing one, which can leave unwanted entries, but replaces a slice.
// Fields that depend on the workload kind or runtime also need to wait for
// decoding.
func Defaults() Config {
	return Config{
		Kind:     KindService,
		Replicas: 1,
		Hardened: true,
		Metrics:  true,
		Spec:     true,
		// Leave MinVersion empty so init omits it from new configs.
		Probes: &Probes{Path: DefaultProbePath},
		// Leave memory settings empty until Complete knows the
		// runtime.
		Resources: &Resources{CPURequest: "10m"},
	}
}

// Load reads config.yaml, checks it against [Schema], then applies defaults
// and validates the result.
func Load(path string) (*Config, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("read config: %w", err)
	}

	// Check the raw input before applying defaults. Otherwise a value like
	// replicas: 0 would look like an omitted setting.
	if err := validateAgainstSchema(b); err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}

	c := Defaults()
	d := yaml.NewDecoder(bytes.NewReader(b))
	d.KnownFields(true)
	// For empty input, let Validate name the missing fields.
	if err := d.Decode(&c); err != nil && !errors.Is(err, io.EOF) {
		return nil, fmt.Errorf("parse %s: %w", path, err)
	}
	if err := c.Complete(); err != nil {
		return nil, err
	}
	return &c, nil
}

// applyDefaults fills settings derived from other fields and supplies missing
// values for configs built in Go.
func (c *Config) applyDefaults() {
	if c.Kind == "" {
		c.Kind = KindService
	}
	if c.Namespace == "" {
		c.Namespace = c.Name
	}
	// In Go, zero means unset. Load rejects an explicit replicas: 0 in
	// YAML before reaching this point.
	if c.Replicas == 0 {
		c.Replicas = 1
	}
	// CronJobs get no default port. A nonzero port also enables scrape
	// annotations when Metrics is set.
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
	// Setting this in Defaults would enable scaling for every service.
	if c.ScaleToZero != nil && c.ScaleToZero.IdleSeconds == 0 {
		c.ScaleToZero.IdleSeconds = DefaultIdleSeconds
	}
}

// memoryDefaults gives Node services room for V8 and Fastify. The 64Mi limit
// used for Go led to an OOM kill on pokedex-web after five hours.
func memoryDefaults(runtime string) (request, limit string) {
	switch runtime {
	case "node-service":
		return "96Mi", "256Mi"
	default:
		return "32Mi", "64Mi"
	}
}

// Complete applies defaults in place before calling [Config.Validate]. The
// defaults remain in effect even if validation fails.
func (c *Config) Complete() error {
	c.applyDefaults()
	return c.Validate()
}

// Validate reports configuration problems together without changing c. [Load]
// checks the file against [Schema] separately.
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
	// Require a canonical version. semver.IsValid also accepts shortened
	// versions like "v0.3".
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

			// A trailing slash leaves no property for ESO to read.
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
			// Trailing or repeated slashes interfere with the nginx
			// prefix rewrite.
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
			// Catch requests for private names before cert-manager
			// retries an order that cannot succeed.
			if h.TLS && !Certifiable(h.Name) {
				add("ingress.hosts[%d]: %q asks for tls, but no public CA will issue for it - "+
					"a single-label name or a private suffix cannot be validated", i, h.Name)
			}
		}
		if len(c.Ingress.Hosts) > 0 && certified == 0 {
			add("ingress.hosts has no name that can get a certificate, so the service would be plain HTTP only; " +
				"add an externally-resolvable hostname, or drop the ingress")
		}
		// Check the effective controller for each host, including
		// overrides.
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
