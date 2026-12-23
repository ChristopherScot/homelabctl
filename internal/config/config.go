// Package config is the single source of truth for what a service is.
//
// One file describes the service; every artifact - Dockerfile, Kubernetes
// manifests, Argo Application, CI - is derived from it. Adding a field here
// makes it available to every runtime at once.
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

// Config is a service's declared shape.
type Config struct {
	Name string `yaml:"name"`
	Team string `yaml:"team"`

	// Runtime selects the language/framework plugin that knows how to
	// build and containerise this service ("go", "node", ...). It is the
	// extension point: a new runtime is a new implementation, not a change
	// to this struct.
	Runtime string `yaml:"runtime"`

	// Module is the Go module path. Normally derived - from the repo for a
	// standalone service, from the repo plus the service's directory in a
	// monorepo - and set here only when the repo is not named after the
	// service.
	//
	// Go requires a module's path to match where it is fetched from, so
	// this is not a preference: get it wrong and `go get` fails for every
	// consumer. go-shlink-redirector is the case that needs it - the repo
	// carries a `go-` prefix the deployed service does not.
	Module string `yaml:"module,omitempty"`

	// Spec enables an OpenAPI contract. Go services also generate code
	// from it. Setting it to false leaves any existing contract alone.
	Spec bool `yaml:"spec"`

	// Kind is the Kubernetes shape this service takes. Language and shape
	// are independent axes: a Go service and a Go cron job share every
	// build concern and no manifest concern, so `runtime` chooses how it
	// is built and `kind` chooses what it becomes.
	Kind string `yaml:"kind,omitempty"`

	// Schedule is required for kind: cronjob, in cron syntax.
	Schedule string `yaml:"schedule,omitempty"`

	// TimeZone the schedule is interpreted in. Without it Kubernetes uses
	// UTC, so `0 3 * * *` fires at 11pm the previous evening in ET - a
	// schedule that reads correctly and runs at the wrong time.
	TimeZone string `yaml:"timeZone,omitempty"`

	Namespace string `yaml:"namespace,omitempty"`
	// Replicas is how many pods run - or, with ScaleToZero, the most it
	// wakes up to, since it runs none while idle.
	Replicas int `yaml:"replicas,omitempty"`

	Image     Image               `yaml:"image,omitempty"`
	Port      int                 `yaml:"port,omitempty"`
	Env       map[string]EnvValue `yaml:"env,omitempty"`
	Secrets   *Secrets            `yaml:"secrets,omitempty"`
	Ingress   *Ingress            `yaml:"ingress,omitempty"`
	Probes    *Probes             `yaml:"probes,omitempty"`
	Resources *Resources          `yaml:"resources,omitempty"`

	// ScaleToZero lets the service sleep when idle and wake on its next
	// request, through the cluster's KEDA HTTP add-on. Absent means
	// always on, at `replicas`.
	ScaleToZero *ScaleToZero `yaml:"scaleToZero,omitempty"`

	// Hardened applies a non-root, read-only-rootfs securityContext.
	//
	// On by default, via Defaults() rather than the zero value: Load
	// decodes the YAML over a seeded Config, so an omitted `hardened:`
	// keeps true and an explicit `hardened: false` overrides it. A
	// Config built in Go code should start from Defaults() for the same
	// reason - Complete() re-applies what it can, but the plain zero
	// value of this field is false.
	Hardened bool `yaml:"hardened"`

	// Metrics annotates the pod for Prometheus scraping. On by default:
	// alloy discovers pods by annotation, so a service without them
	// produces no metrics at all and the absence is silent.
	Metrics bool `yaml:"metrics"`

	// MinVersion is the oldest client this service still answers.
	//
	// A client reports its own version in Client-Version; one below this
	// gets 410 Gone instead of being served. Set it by hand, and expect
	// it to trail real releases by a long way: it is not "the current
	// version", it is "older than this is actively harmful".
	//
	// It exists because a client that is merely OLD is usually fine,
	// while a client with a specific bug is not. A browser tab left open
	// on a deleted battle polled once a second for thirteen hours - some
	// 46,000 requests - because the code in that tab predated the fix
	// that stops after five misses. Nothing could reach it: the fix
	// shipped, but the tab was never reloaded, and a deploy cannot
	// reach code already running in someone's browser.
	//
	// Deliberately NOT tied to the API version. The two move
	// independently: the commit that fixed that poll loop touched only
	// the browser script and bumped no API version at all, so a floor
	// keyed to openapi.yml would not have seen it.
	//
	// Deliberately NOT "refuse anything older than the server". The
	// server's own build says nothing about which client code a caller
	// holds, and during a rolling deploy two pods serve different
	// builds at once - so "newer than me" would refuse callers at
	// random for the length of every rollout.
	//
	// Defaults to 0.0.1, which every real version is at or above, so
	// the check is inert until someone deliberately raises it.
	MinVersion string `yaml:"minVersion,omitempty"`

	// Patches adjust generated manifests without taking ownership of them.
	// Keyed by resource kind (Deployment, Service, CronJob, Ingress...),
	// each value is a YAML fragment strategically merged into that
	// resource. Supply only what differs: the generated base keeps
	// flowing, so later convention changes still reach this service.
	Patches map[string]string `yaml:"patches,omitempty"`

	// Overrides replace a generated file wholesale. This opts the service
	// OUT of every future convention change for that file - a new PSA
	// level, a probe timing fix, a securityContext tightening will all
	// silently skip it. Reach for `patches` first; this exists for the
	// cases a merge genuinely cannot express.
	Overrides map[string]string `yaml:"overrides,omitempty"`

	// Manifests are hand-written Kubernetes resources this service owns,
	// copied verbatim into the render output and listed in
	// kustomization.yaml. A CNPG Cluster, a PVC, a NetworkPolicy - shapes
	// this tool does not generate and should not learn to.
	//
	// Paths are relative to the service directory, and the files live
	// there rather than in deploy/. That keeps deploy/ entirely
	// generated, which is the invariant `render` plus
	// `git diff --exit-code` depends on: once the directory mixes
	// generated and hand-written files, "is this stale?" has no clean
	// answer.
	//
	// Listed explicitly rather than globbed. A glob is less typing and
	// makes a stray file into cluster state; naming them means a
	// reviewer sees `+ - db.yaml` in the diff that adds a database.
	//
	// These are applied by Argo like anything else in resources:, and
	// the generated app has prune: true - so a manifest removed from
	// this list is DELETED from the cluster on the next sync. For
	// anything holding data, set the Prune=false sync-option annotation
	// on the resource itself, the way cloudnative-pg-clusters does.
	Manifests []string `yaml:"manifests,omitempty"`
}

type Image struct {
	// Registry path without a tag, e.g. ghcr.io/christopherscot/foo.
	//
	// Any registry works here - rendering only ever copies this string
	// into the manifests, so an ECR or Docker Hub path flows through
	// unchanged. init defaults it to ghcr.io/<owner>/<name> because that
	// is the registry the generated workflow can authenticate to without
	// a stored credential: it logs in as github.actor with GITHUB_TOKEN,
	// which is issued per run and can only push packages.
	//
	// Pointing this somewhere else therefore means editing that login
	// step in .github/workflows/<name>.yaml to match - ECR wants
	// aws-actions/amazon-ecr-login, Docker Hub a stored PAT. Note
	// `init --overwrite` rewrites the workflow from the template, so it
	// would discard that edit.
	//
	// Lowercase: registries reject uppercase paths, and init lowercases
	// what it generates for that reason.
	Repository string `yaml:"repository,omitempty"`
}

// Secrets generates a SecretStore + ExternalSecret bound to this service's
// own Vault path, following the per-app policy convention: one role, one
// path, one namespace.
type Secrets struct {
	VaultPath string `yaml:"vaultPath"`

	// Keys are the environment variables to inject, and the Vault
	// properties they come from.
	Keys []SecretKey `yaml:"keys"`
}

// SecretKey maps one environment variable to one property under the
// service's Vault path. It decodes from either form:
//
//	keys:
//	  - NTFY_TOKEN              # property: ntfy_token
//	  - SHLINK_API_KEY: api-key # property: api-key
//
// The bare form derives the property by lowercasing, which is right when
// the variable is named for what it is. The mapping form exists because
// that derivation is wrong whenever the variable repeats its own app
// name: SHLINK_API_KEY under vaultPath `shlink` would ask Vault for
// `shlink/shlink_api_key`, and the convention across this cluster is that
// the property does NOT repeat the path - `arr/api-keys` holds `sonarr`,
// `authelia/keys` holds `session_secret`.
//
// Getting it wrong is not a render-time error: the manifests apply
// cleanly and ESO then fails to sync a property that does not exist, so
// the pod starts without the variable it needs.
type SecretKey struct {
	Env      string // the environment variable inside the pod
	Property string // the property under Path

	// Path overrides the service's vaultPath for this one key. Empty
	// means the service's own path, which is the normal case.
	//
	// It exists because "one service, one Vault path" is the right
	// default and the wrong absolute. A service that reads from several
	// paths is usually a service that should have been two - but not
	// when the credential belongs to something else and is being reused
	// rather than reissued: the ddns job holds cert-manager's Route 53
	// key because it is cert-manager's key, and ntfy's publish token
	// because it is ntfy's. Minting second copies of both under a
	// ddns/ path would mean two more secrets to rotate and two more
	// places for them to drift.
	//
	// It stays one ExternalSecret, one Secret and one Vault role: only
	// the remoteRef key differs per entry. The policy question - may
	// this role read that path - is still Vault's to answer, and it
	// answers it at sync time whether or not this field exists.
	Path string
}

// PathUnder returns the Vault path this key reads from, given the
// service's default.
func (k SecretKey) PathUnder(vaultPath string) string {
	if k.Path != "" {
		return k.Path
	}
	return vaultPath
}

// MarshalYAML writes back whichever form the key came from, so a file
// this tool writes is a file it can read.
//
// Without it, yaml.Marshal emits the struct - {Env: X, Property: y} -
// which UnmarshalYAML then rejects, because it accepts a string or a
// single-entry mapping and neither is that. The asymmetry is silent
// until something round-trips a config, and then it fails at load with
// an error about the file rather than about the code.
//
// No discriminator field is needed to remember the original form: the
// bare form means "property is the lowercased env var", so the rule that
// decodes it also decides how to encode it.
func (k SecretKey) MarshalYAML() (any, error) {
	if k.Path == "" && k.Property == strings.ToLower(k.Env) {
		return k.Env, nil
	}
	return map[string]string{k.Env: k.Ref()}, nil
}

// Ref is the `path/property` form a key writes back as, or just the
// property when it reads from the service's own path.
func (k SecretKey) Ref() string {
	if k.Path == "" {
		return k.Property
	}
	return k.Path + "/" + k.Property
}

// EnvKeys builds keys the conventional way, for a Config assembled in Go
// code rather than decoded from YAML.
func EnvKeys(envs ...string) []SecretKey {
	out := make([]SecretKey, 0, len(envs))
	for _, e := range envs {
		out = append(out, SecretKey{Env: e, Property: strings.ToLower(e)})
	}
	return out
}

// UnmarshalYAML accepts a bare string or a single-entry mapping.
//
// The mapping value is a property under the service's own vaultPath, or
// a `some/other/path/property` reference when it carries a slash. That
// split is unambiguous because a Vault property name cannot contain one:
// ESO addresses properties with a JSON path, where `/` is not a valid
// character in a bare key.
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

// EnvValue is one environment variable's value: a literal, or a
// reference to a key in a Kubernetes Secret this tool did not create.
//
// The reference form exists for credentials an OPERATOR mints. CNPG
// writes a `pokedex-db-app` secret holding a connection string under
// `uri`; cert-manager and Crossplane do the same with their own key
// names. Those are not in Vault and should not be copied there - the
// operator rotates them, and a copy would go stale.
//
// It is deliberately NOT a general passthrough of Kubernetes'
// EnvVarSource. secretKeyRef is what is needed; configMapKeyRef and
// fieldRef can be added when something needs them. A narrow schema can
// be validated and completed in an editor, and can be widened later
// without breaking anyone - a passthrough can never be narrowed.
//
// Bulk injection via `envFrom` is also deliberately absent. It would
// name a secret whose key set this tool cannot know, which defeats
// checkEnvDrift, and it delivers the operator's key names rather than
// the ones the service reads: CNPG's `uri` would arrive as $uri, so
// the decision "this service's URL comes from that key" would end up
// split between config.yaml and the service's own source.
type EnvValue struct {
	// Literal is the value when it is written inline.
	Literal string
	// Secret is set instead when the value comes from a Secret.
	Secret *SecretKeyRef
}

// SecretKeyRef addresses one key in one Kubernetes Secret, mirroring
// the field of the same name in the Kubernetes API.
type SecretKeyRef struct {
	Name string `yaml:"name"`
	Key  string `yaml:"key"`
}

// EnvLiteral builds a literal value, for a Config assembled in Go code
// rather than decoded from YAML.
func EnvLiteral(v string) EnvValue { return EnvValue{Literal: v} }

// UnmarshalYAML accepts a bare scalar or a secretKeyRef mapping.
//
// The same shape SecretKey and IngressHost use: the common case stays
// what it always was, and the mapping form covers the case the scalar
// cannot express. An existing `env: {LOG_LEVEL: info}` decodes exactly
// as before.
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

// MarshalYAML writes back the form it came from, which is derivable
// from the value rather than remembered: a literal is a scalar, a
// reference is a mapping.
func (v EnvValue) MarshalYAML() (any, error) {
	if v.Secret != nil {
		return map[string]any{"secretKeyRef": v.Secret}, nil
	}
	return v.Literal, nil
}

// IngressHost is one hostname this service answers on.
//
// It decodes from either form:
//
//	hosts:
//	  - argo.home.chrisscotmartin.com   # certified, HTTPS
//	  - argo.lab                        # no cert, plain HTTP
//	  - name: internal.example.com      # looks certifiable, deliberately not
//	    tls: false
//
// The bare form derives TLS from the name, because for a public CA the
// answer is not a preference: it will not issue for a single-label name
// like `go`, or for a private suffix like .lab. Asking the author to
// state it invites `tls: true` on a name no CA will ever sign, which
// fails as a cert-manager order that retries forever while the manifests
// apply cleanly and Argo reports Synced.
//
// The mapping form exists for the one case derivation cannot see: a name
// that LOOKS certifiable but is not reachable for a challenge, or that
// you simply do not want a certificate for.
type IngressHost struct {
	Name string
	TLS  bool

	// Public routes THIS host via the internet-facing controller.
	//
	// Per host, because a service usually wants both: a LAN name and a
	// WAN one. ingress.public applies to every host, which made
	// exposing one name drag the others onto the public controller with
	// it - a .home. name that resolves to a LAN address, served by the
	// controller meant for the internet.
	//
	// nil means "whatever ingress.public says", so existing configs
	// keep their meaning.
	Public *bool

	// RateLimitRPS caps requests per second from ONE CLIENT IP.
	//
	// Per host, for the same reason public is: a service usually has a
	// LAN name and a WAN one, and they do not want the same limit. A
	// battle board polling every second is normal traffic from the
	// house and abuse from the internet.
	//
	// Per IP, not per user and not a total. nginx keys on
	// $binary_remote_addr and has never heard of whatever a service
	// calls an account, so this bounds one client rather than the
	// service: a thousand addresses at 20 rps each is 20,000 rps
	// arriving. It is also per controller replica, since the counters
	// live in that pod's shared memory.
	//
	// It covers every PATH on the host: nginx annotations cannot say
	// "10 for /register, 20 for everything else".
	//
	// And the number is not the ceiling. ingress-nginx renders
	// `burst = rps * limit-burst-multiplier` (default 5) with nodelay,
	// so 20 means "100 at once, then 20 a second sustained". Read it as
	// the sustained rate, not as the most a client can send.
	RateLimitRPS int
}

// IsPublic reports whether this host goes on the public controller,
// falling back to the Ingress-wide setting.
func (h IngressHost) IsPublic(ingressDefault bool) bool {
	if h.Public != nil {
		return *h.Public
	}
	return ingressDefault
}

// UnmarshalYAML accepts a bare hostname or a {name, tls} mapping.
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

// MarshalYAML writes back the form the host came from, so a file this
// tool writes is a file it can read.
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

// IngressHosts builds hosts the conventional way, deriving TLS from each
// name, for a Config assembled in Go code rather than decoded from YAML.
func IngressHosts(names ...string) []IngressHost {
	out := make([]IngressHost, 0, len(names))
	for _, n := range names {
		out = append(out, IngressHost{Name: n, TLS: Certifiable(n)})
	}
	return out
}

// vaultPathProblem reports why a vaultPath cannot be used, or "" when
// it is fine.
//
// This is not a trust boundary - authors are teammates, and the rule
// would not stop one who meant it. It catches typos, because both
// consumers of this field read it as a literal path and neither reports
// a malformed one anywhere near the config.
//
// A wildcard in particular is not "too broad", it is broken. The two
// readers disagree about what it would mean:
//
//   - vaultPolicy interpolates it into `path "kv/data/%s"` and appends
//     its own `/*`, so "shlink/*" yields the nonsense kv/data/shlink/*/*.
//   - the ExternalSecret's remoteRef.key is a literal key for ESO to
//     fetch. ESO does not glob it, so "shlink/*" asks Vault for a secret
//     by that name, finds nothing, and fails at sync time - in the
//     cluster, long after validate passed.
//
// A service that genuinely needs a grant wider than the key it reads
// wants a second field, not a glob smuggled into this one.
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

// Certifiable reports whether a public CA could issue for this name.
//
// It answers a question about the NAME, not about this cluster or this
// domain: there is deliberately no allowlist of domains here, so any
// real domain - yours, a customer's, one bought tomorrow - is treated as
// certifiable without the tool being told about it.
//
// Two things make a name impossible to certify, and both are standards,
// not local convention:
//
//   - a single label (`go`) is not a domain; the CA/Browser Forum
//     baseline requirements forbid issuing for one.
//   - a reserved or private-use TLD. These are the RFC 6761 special-use
//     names (.test, .example, .invalid, .localhost), .local from RFC 6762
//     mDNS, and .internal, which ICANN reserved for private use in 2024.
//     No CA can validate control of any of them.
//
// .lab is here as the one local convention, because this cluster uses it
// for short LAN names. It is not a reserved TLD - it is simply not
// delegated, so a challenge cannot reach it.
//
// A name that passes here can still fail to get a certificate, if the
// ACME challenge cannot reach it - a split-horizon DNS name, say. That
// is what `tls: false` on a host is for. This only has to be right about
// names that can NEVER work, so the list stays short and justifiable
// rather than trying to predict reachability.
func Certifiable(host string) bool {
	i := strings.LastIndex(host, ".")
	if i < 0 {
		return false // a single label is not a domain
	}
	switch strings.ToLower(host[i+1:]) {
	case "test", "example", "invalid", "localhost", // RFC 6761
		"local",    // RFC 6762, mDNS
		"internal", // ICANN-reserved for private use, 2024
		"lab":      // this cluster's short-name convention; undelegated
		return false
	}
	return true
}

type Ingress struct {
	// Hosts are the names this service answers on. The first certifiable
	// one names the TLS secret, so reordering does not reissue a cert.
	Hosts []IngressHost `yaml:"hosts"`
	// Public routes via the internet-facing controller; otherwise LAN-only.
	Public bool `yaml:"public,omitempty"`
	// Authelia puts forward-auth in front. Not available for public hosts
	// reached off-LAN, since the auth host resolves internally only.
	Authelia bool `yaml:"authelia,omitempty"`

	// Path is the URL prefix this service answers on, "/" by default.
	//
	// Setting it lets several services share one hostname: an API on
	// /api beside a UI on /, routed by nginx rather than by DNS. The
	// prefix is STRIPPED before the request reaches the service, so the
	// service's own routes stay unprefixed and it does not need to know
	// where it is mounted - a service on /api serving /pokemon is
	// reached at /api/pokemon.
	//
	// Nothing here checks that two services claiming one host declare
	// different paths: they are separate config files, and this tool
	// renders one service at a time. Overlapping prefixes are resolved
	// by nginx's longest-match, so the more specific one wins rather
	// than one silently shadowing the other.
	Path string `yaml:"path,omitempty"`
}

type Probes struct {
	// Path is what BOTH probes hit unless ReadyPath says otherwise.
	// Liveness asks "is this process alive"; a service with nothing
	// else to say answers the same question twice, which is what every
	// service here did before ReadyPath existed.
	Path string `yaml:"path,omitempty"`

	// ReadyPath is the readiness probe's path, when it differs.
	//
	// The two probes answer different questions. Liveness: is the
	// process wedged, should kubelet restart it. Readiness: can this
	// pod serve a request right now. A service with a dependency -
	// a database, a cache, an upstream - can be perfectly alive and
	// unable to serve, and reporting Ready in that state sends it
	// traffic it will fail.
	//
	// Empty means "same as Path", which is every existing service:
	// most have only /healthz, and pointing readiness at a /readyz
	// they do not serve would fail every probe and take them down.
	// So this is opt-in, and a service opts in by implementing the
	// endpoint first.
	ReadyPath string `yaml:"readyPath,omitempty"`
}

// Readiness is the path the readiness probe should hit: ReadyPath when
// the service declares one, otherwise Path. One place decides, so the
// renderer cannot drift from the schema's meaning.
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

// ScaleToZero is how a service sleeps. Requests reach it through the KEDA
// HTTP interceptor rather than straight from nginx, so the interceptor can
// hold or answer the first one while the pod starts.
//
// `replicas` keeps its meaning as "how many pods serve traffic", which
// for a sleeping service is the most it wakes up to. A second ceiling
// here could disagree with it.
type ScaleToZero struct {
	// IdleSeconds is how long the service runs without a request before
	// it scales back to zero.
	IdleSeconds int `yaml:"idleSeconds,omitempty"`

	// WakingPage is an HTML file in the service directory, served while
	// the pod starts, with a Refresh header so the browser retries on its
	// own. Without one, the interceptor holds the request until the pod
	// is ready.
	//
	// A file rather than a template default: the page is the service's
	// own content, written in its own voice.
	WakingPage string `yaml:"wakingPage,omitempty"`
}

// DefaultIdleSeconds is fifteen minutes: long enough that someone who
// pauses on a page does not find the service asleep on their next click.
const DefaultIdleSeconds = 900

// Workload kinds. A service is long-running and gets a Service, probes and
// a rollout strategy; a cronjob runs to completion on a schedule and gets
// none of those.
const (
	KindService = "service"
	KindCronJob = "cronjob"

	// DefaultMinVersion is what an explicitly-inert floor looks like:
	// low enough that every real client clears it. Nothing seeds it -
	// an absent minVersion already means "no floor" - but render omits
	// a floor set to this, so writing it by hand is a no-op rather
	// than a surprise.
	DefaultMinVersion = "v0.0.1"
)

var validKinds = map[string]bool{KindService: true, KindCronJob: true}

// DefaultPort is what a service listens on when the config does not say.
// It matches the `port` default in the JSON schema and the `init` flag;
// all three must agree or a config is valid against one and not the other.
const DefaultPort = 3000

// DefaultProbePath is where readiness and liveness probes look. The
// go-service template serves it; a service that serves something else
// sets `probes.path`.
const DefaultProbePath = "/healthz"

// IsCronJob reports whether this service runs on a schedule rather than
// continuously.
func (c *Config) IsCronJob() bool { return c.Kind == KindCronJob }

var nameRE = regexp.MustCompile(`^[a-z]([a-z0-9-]{0,38}[a-z0-9])?$`)

// Defaults is the Config a config.yaml is decoded ON TOP OF, so an
// omitted key keeps the value here rather than Go's zero value. That is
// the whole defaulting mechanism for constant defaults: `hardened:` left
// out stays true, `hardened: false` overrides it, and no custom
// UnmarshalYAML or tri-state pointer is involved.
//
// It is a function, not a var: it hands out *Probes and *Resources, and a
// shared var would let one Load mutate the defaults the next one sees.
//
// NEVER seed a map or a slice here. yaml.v3 MERGES a decoded map into an
// existing one rather than replacing it, so a seeded entry survives
// whatever the file says and cannot be removed from YAML at all. Seeded
// slices are replaced wholesale, which is a different surprise. Both
// belong in applyDefaults, where the behaviour is explicit.
//
// Port is deliberately absent: it depends on Kind, which is not known
// until the file is decoded. See applyDefaults.
func Defaults() Config {
	return Config{
		Kind:     KindService,
		Replicas: 1,
		Hardened: true,
		Metrics:  true,
		Spec:     true,
		// MinVersion deliberately absent: empty IS the default, and it
		// means "no floor". Seeding it with a real version would write
		// `minVersion: v0.0.1` into every scaffolded config - a line
		// that reads like a decision, changes nothing, and invites
		// someone to edit the wrong one of two entries.
		Probes: &Probes{Path: DefaultProbePath},
		// Memory deliberately left empty: it depends on the runtime,
		// which is not known here, and Complete() fills it. Setting it
		// here made the field non-empty, so the runtime-aware default
		// had nothing to fill and every Node service inherited Go's
		// 64Mi limit - which OOMKilled the deployed pokedex-web after
		// five hours.
		//
		// An explicit resources: in config.yaml still wins either way:
		// Load decodes the YAML over this struct, and Complete only
		// fills what is still empty.
		Resources: &Resources{CPURequest: "10m"},
	}
}

// Load reads and validates a config, applying defaults so that callers see
// a fully-populated struct rather than having to re-derive them.
func Load(path string) (*Config, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("read config: %w", err)
	}

	// Decoding over Defaults() is what makes an omitted key keep its
	// default instead of becoming a zero value.
	//
	// KnownFields turns a typo into an error rather than silence:
	// `hardend: false` would otherwise decode cleanly, change nothing,
	// and ship an unhardened deploy. This reaches NESTED keys too -
	// `ingress: {publik: true}` ships a LAN-only ingress when the author
	// asked for a public one, and that used to pass unnoticed.
	// Against the schema first, so the CLI enforces exactly what the
	// editor shows: the name pattern, replicas' minimum, port's range,
	// the kind enum. Before decoding, because defaulting erases the
	// difference between an omitted field and a rejected one.
	if err := validateAgainstSchema(b); err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}

	c := Defaults()
	d := yaml.NewDecoder(bytes.NewReader(b))
	d.KnownFields(true)
	// An empty file is not a parse failure, it is a config that omits
	// everything - which then fails validation with "name is required"
	// and the rest, naming what to fix. Decode reports that as io.EOF.
	if err := d.Decode(&c); err != nil && !errors.Is(err, io.EOF) {
		return nil, fmt.Errorf("parse %s: %w", path, err)
	}
	if err := c.Complete(); err != nil {
		return nil, err
	}
	return &c, nil
}

// applyDefaults covers what Defaults() cannot: values derived from other
// fields, and the nil pointers a Config built in Go code still arrives
// with. Constant defaults live in Defaults(), not here.
func (c *Config) applyDefaults() {
	if c.Kind == "" {
		c.Kind = KindService
	}
	// Derived from another field, so no literal can express it.
	if c.Namespace == "" {
		c.Namespace = c.Name
	}
	// Defaults() seeds this to 1, so a config.yaml that omits `replicas`
	// arrives here already at 1 and this branch does not fire. It exists
	// for a Config built in Go code, where 0 really does mean "unset" -
	// there is no file, so there is nothing to have said 0 deliberately.
	//
	// The consequence worth knowing: `replicas: 0` in a file is coerced
	// to 1 rather than scaling the service to zero. The schema says
	// minimum 1, so an editor flags it, and Validate rejects a negative.
	// Supporting a real zero would mean making this *int - which is the
	// tri-state this package deliberately does not use.
	if c.Replicas == 0 {
		c.Replicas = 1
	}
	// Conditional on Kind, so it cannot be seeded either: a cronjob has
	// no Service and no port, and render keys off Port == 0 to decide
	// whether to annotate the pod for scraping. Seeding a port
	// unconditionally would point Alloy at a port cronjobs never listen
	// on.
	//
	// A service without a port rendered containerPort: 0, targetPort: 0
	// and probes against port 0: manifests that apply cleanly and describe
	// a pod that can never pass a readiness check.
	if c.Port == 0 && !c.IsCronJob() {
		c.Port = DefaultPort
	}
	// Still needed after Defaults(): an explicit `probes:` with no value
	// decodes as null and nils the seeded pointer, and a Config built in
	// Go code never passed through Defaults() at all.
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
	// Here rather than in Defaults(): the block's presence is what turns
	// the feature on, so seeding it would put every service to sleep.
	if c.ScaleToZero != nil && c.ScaleToZero.IdleSeconds == 0 {
		c.ScaleToZero.IdleSeconds = DefaultIdleSeconds
	}
}

// memoryDefaults are per-runtime because a runtime's floor is a property
// of the runtime, not of the service.
//
// One pair of numbers used to serve every runtime, sized for Go. The
// deployed pokedex-web sat at 42Mi one minute after starting against a
// 64Mi limit and was OOMKilled after five hours - exit 137, a 502 for
// whoever was looking. The Go service beside it uses 8Mi.
//
// A Node process cannot live in 64Mi: the runtime, the V8 heap and a
// bundled Fastify are most of it before the service does anything, and
// V8 collects lazily enough that steady-state drifts upward for hours.
// 256Mi gives it room to settle; a service that genuinely needs more
// sets resources: in its config.
func memoryDefaults(runtime string) (request, limit string) {
	switch runtime {
	case "node-service":
		return "96Mi", "256Mi"
	default:
		return "32Mi", "64Mi"
	}
}

// Complete fills in defaults and then validates, which is what every
// caller of a freshly built or freshly parsed Config wants. It is
// separate from Validate because the two are different jobs: one writes
// to the Config, the other only reads it. Fusing them meant a method
// named for a question performed a mutation - and mutated even when it
// returned an error, so a caller that validated, saw a failure, fixed one
// field and validated again was working on a half-defaulted struct.
func (c *Config) Complete() error {
	c.applyDefaults()
	return c.Validate()
}

// Validate reports every problem at once rather than the first, so a
// misconfigured service is fixed in one pass instead of N deploys.
//
// It does not modify the Config. Call Complete on one built in code or
// parsed from YAML; validating a Config that has not been defaulted will
// report the missing defaults as errors, which is the honest answer.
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
	// A floor nothing can parse is a floor that refuses nothing, and the
	// failure is silent: the service keeps serving every client and the
	// setting reads as if it were in force.
	// Canonical means all three parts: semver.IsValid accepts "v0.3",
	// but a floor written that way is ambiguous about the patch level
	// it means, and it is compared against clients that always send
	// three.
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
		// The path is interpolated straight into a Vault policy, so a
		// wildcard here grants read on every secret in the KV mount -
		// which is the cluster-wide role this convention replaced.
		//
		// Not required to equal the service name: a service that fronts
		// another legitimately reads its secret, as the shlink
		// redirector reads shlink's API key. What is refused is a path
		// that names no single literal secret.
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

			// A reference ending in / names a path and no property, and
			// one that is only a property name of "" came from a value
			// like "some/path/". Both render an ExternalSecret that
			// applies cleanly and never syncs.
			if k.Property == "" {
				add("secrets.keys %s names no property", k.Env)
			}
			// A per-key path goes into the same Vault policy as
			// vaultPath, so it needs the same guard: without this, the
			// wildcard refused above is allowed straight back in one
			// line further down.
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
			// A prefix that does not start with / is not a path, and a
			// trailing slash makes the rewrite emit a doubled one. Both
			// produce an Ingress nginx accepts and routes wrongly, which
			// is the kind of failure that looks like the service.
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
			// The one combination that is not a preference but a
			// mistake. cert-manager would accept it and retry an order no
			// CA can ever complete, while the manifests apply cleanly and
			// Argo reports Synced - and a stuck order burns Let's
			// Encrypt rate limits for the whole registered domain, which
			// breaks renewals for unrelated services.
			if h.TLS && !Certifiable(h.Name) {
				add("ingress.hosts[%d]: %q asks for tls, but no public CA will issue for it - "+
					"a single-label name or a private suffix cannot be validated", i, h.Name)
			}
		}
		if len(c.Ingress.Hosts) > 0 && certified == 0 {
			add("ingress.hosts has no name that can get a certificate, so the service would be plain HTTP only; " +
				"add an externally-resolvable hostname, or drop the ingress")
		}
		// Authelia is LAN-only; pairing it with a public host produces an
		// endpoint that dead-ends off-network, which is invisible until
		// someone tries it from cellular.
		if c.Ingress.Authelia {
			// Per host, for the same reason public is: a service can
			// have a LAN name behind Authelia and a public name that
			// cannot be, and the old whole-Ingress check could not
			// express that. It names the offending host now rather
			// than rejecting the pairing wholesale.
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
			// Refused rather than mapped. nginx strips the prefix before
			// the request reaches the interceptor, which routes by host
			// and path, so this service's requests would arrive looking
			// like requests for whatever serves / on the same host.
			add("scaleToZero cannot be combined with ingress.path %q: the KEDA interceptor sees the path after nginx strips the prefix, so it could not tell this service's requests from another's on the same host", c.Ingress.Path)
		}
		if s.IdleSeconds < 0 {
			add("scaleToZero.idleSeconds cannot be negative; got %d", s.IdleSeconds)
		}
		// A name, like manifests: render reads it from beside config.yaml.
		// "." and ".." are their own base names, and name directories.
		if p := s.WakingPage; p != "" && (p != filepath.Base(p) || p == "." || p == "..") {
			add("scaleToZero.wakingPage %q must be a file in the service directory, not a path", p)
		}
	}
	if len(errs) > 0 {
		return fmt.Errorf("invalid config:\n  - %s", strings.Join(errs, "\n  - "))
	}
	return nil
}
