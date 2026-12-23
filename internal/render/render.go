// Package render builds Kubernetes manifests and Argo CD ApplicationSet
// parameters for one service. Callers supply repository details and local
// files through [Source].
package render

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"sort"
	"strconv"
	"strings"
	"unicode/utf8"

	"gopkg.in/yaml.v3"

	"github.com/ChristopherScot/homelabctl/internal/config"
)

// ImagePlaceholder marks a literal substitution. Parsing overrides as
// templates could consume ESO expressions.
const ImagePlaceholder = "{{ .ImageURL }}"

// Output holds a file and its path relative to the manifest directory.
type Output struct {
	Path string
	Body string
}

// UnknownOverrides returns the sorted override paths absent from outs.
func UnknownOverrides(c *config.Config, outs []Output) []string {
	if len(c.Overrides) == 0 {
		return nil
	}
	known := make(map[string]bool, len(outs))
	for _, o := range outs {
		known[o.Path] = true
	}
	var unknown []string
	for k := range c.Overrides {
		if !known[k] {
			unknown = append(unknown, k)
		}
	}
	sort.Strings(unknown)
	return unknown
}

// Render :latest so CI can compare files across builds. Argo CD Image Updater
// pins the digest on the live Application.
func imageRef(c *config.Config) string {
	return c.Image.Repository + ":latest"
}

// ManifestDir isolates user files from generated names such as service.yaml.
const ManifestDir = "manifests"

func manifestPath(name string) string {
	return ManifestDir + "/" + name
}

// Files lists the paths [All] would write. Init checks --overwrite before it
// has a Git remote or manifest contents.
func Files(c *config.Config) []string {
	paths := make([]string, 0, 8)
	for _, f := range selectedFiles(c, Source{}) {
		paths = append(paths, f.path)
	}
	for _, name := range c.Manifests {
		paths = append(paths, manifestPath(name))
	}
	paths = append(paths, "kustomization.yaml", AppEntryFile)
	return paths
}

type selected struct {
	path string
	body func(c *config.Config, imageRef string) string
}

func selectedFiles(c *config.Config, src Source) []selected {
	var out []selected
	if c.IsCronJob() {
		out = append(out, selected{"cronjob.yaml", cronJob})
	} else {
		out = append(out, selected{"deployment.yaml", deployment})
		out = append(out, selected{"service.yaml", func(c *config.Config, _ string) string { return service(c) }})
	}
	if c.Secrets != nil {
		out = append(out, selected{"externalsecret.yaml", func(c *config.Config, _ string) string { return externalSecret(c) }})
	}
	if c.Ingress != nil {
		out = append(out, selected{"ingress.yaml", func(c *config.Config, _ string) string { return ingress(c) }})
	}
	if c.ScaleToZero != nil {
		out = append(out, selected{ScaleToZeroFile, func(c *config.Config, _ string) string { return scaleToZero(c, src.WakingPage) }})
	}
	return out
}

// All renders the resources, Kustomization and ApplicationSet parameters
// together. Any error discards the entire result.
func All(c *config.Config, src Source) ([]Output, error) {
	imageRef := imageRef(c)
	if s := c.ScaleToZero; s != nil && s.WakingPage != "" && src.WakingPage == "" {
		// An empty page would silently disable the startup response.
		return nil, fmt.Errorf("scaleToZero.wakingPage %q is empty or was not read", s.WakingPage)
	}
	if s := c.ScaleToZero; s != nil && !utf8.ValidString(src.WakingPage) {
		// yaml.v3 would encode non-UTF-8 text as !!binary.
		return nil, fmt.Errorf("scaleToZero.wakingPage: %s is not UTF-8; save it as UTF-8", s.WakingPage)
	}
	var out []Output
	var err error
	add := func(path, body string) {
		if err != nil {
			return
		}
		if ov, ok := c.Overrides[path]; ok {
			body = strings.ReplaceAll(ov, ImagePlaceholder, imageRef)
		} else if body, err = applyPatches(body, c.Patches, imageRef); err != nil {
			return
		}
		out = append(out, Output{Path: path, Body: body})
	}

	for _, f := range selectedFiles(c, src) {
		if f.path == ScaleToZeroFile {
			// Keep Service patches off KEDA's alias.
			out = append(out, Output{Path: f.path, Body: f.body(c, imageRef)})
			continue
		}
		add(f.path, f.body(c, imageRef))
	}
	// Bypass add to keep patches and overrides out of user manifests.
	// Duplicate names would repeat a Kustomize input.
	seen := map[string]bool{}

	for _, name := range c.Manifests {
		if seen[name] {
			return nil, fmt.Errorf("manifest %q is listed twice", name)
		}
		seen[name] = true

		body, ok := src.Manifests[name]
		if !ok {
			// An omission here could cause Argo CD to prune a live
			// resource.
			return nil, fmt.Errorf("manifest %q is listed in config but was not found", name)
		}
		if err := validManifest(name, body); err != nil {
			return nil, err
		}
		out = append(out, Output{Path: manifestPath(name), Body: body})
	}
	if err != nil {
		return nil, err
	}
	if err := scaleToZeroHolds(c, out, src.Manifests); err != nil {
		return nil, err
	}

	add("kustomization.yaml", kustomization(c, out))
	if err != nil {
		return nil, err
	}

	if unknown := UnknownPatchKinds(c, out); len(unknown) > 0 {
		return nil, fmt.Errorf("patches name kind(s) this service does not generate: %s (it has: %s)",
			strings.Join(unknown, ", "), strings.Join(PatchedKinds(out), ", "))
	}
	if unknown := UnknownOverrides(c, out); len(unknown) > 0 {
		return nil, fmt.Errorf("overrides name file(s) this service does not generate: %s (it renders: %s)",
			strings.Join(unknown, ", "), strings.Join(resourceNames(out), ", "))
	}
	// Exclude ApplicationSet input from Kustomize, patches and overrides.
	entry, err := AppEntry(c, src)
	if err != nil {
		return nil, err
	}
	out = append(out, Output{Path: AppEntryFile, Body: entry})

	if shadowed := ShadowedPatches(c, out); len(shadowed) > 0 {
		return nil, fmt.Errorf("these patches are shadowed by an override and would not apply: %s\n"+
			"an override replaces a file wholesale, so a patch for a kind inside it never runs.\n"+
			"fold the patch into the override, or drop the override and patch the generated file",
			strings.Join(shadowed, ", "))
	}
	return out, nil
}

// ShadowedPatches lists patches an override bypasses as "Kind (in path)". The
// kind can still exist in the output.
func ShadowedPatches(c *config.Config, outs []Output) []string {
	if len(c.Patches) == 0 || len(c.Overrides) == 0 {
		return nil
	}
	var shadowed []string
	for _, o := range outs {
		ov, ok := c.Overrides[o.Path]
		if !ok {
			continue
		}
		for _, kind := range documentKinds(ov) {
			if _, patched := c.Patches[kind]; patched {
				shadowed = append(shadowed, fmt.Sprintf("%s (in %s)", kind, o.Path))
			}
		}
	}
	sort.Strings(shadowed)
	return shadowed
}

// UnknownPatchKinds returns the sorted patch keys absent from the rendered
// resource kinds.
func UnknownPatchKinds(c *config.Config, outs []Output) []string {
	if len(c.Patches) == 0 {
		return nil
	}
	have := map[string]bool{}
	for _, k := range PatchedKinds(outs) {
		have[k] = true
	}
	var unknown []string
	for k := range c.Patches {
		if !have[k] {
			unknown = append(unknown, k)
		}
	}
	sort.Strings(unknown)
	return unknown
}

// validManifest requires at least one non-null document and an apiVersion and
// kind in each. It accepts custom resources.
func validManifest(name, body string) error {
	// yaml.Unmarshal checks only the first document. A split on "---" misses
	// cases like CRLF or trailing comments.
	dec := yaml.NewDecoder(strings.NewReader(body))
	docs := 0
	for {
		var node map[string]any
		err := dec.Decode(&node)
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return fmt.Errorf("manifest %s: %w", name, err)
		}
		if node == nil {
			continue
		}
		docs++
		if node["apiVersion"] == nil || node["kind"] == nil {
			return fmt.Errorf("manifest %s: document %d has no apiVersion/kind, "+
				"so applying it would fail the whole sync", name, docs)
		}
	}
	if docs == 0 {
		return fmt.Errorf("manifest %s is empty", name)
	}
	return nil
}

// resourceNames excludes the Kustomization itself and ApplicationSet
// parameters.
func resourceNames(out []Output) []string {
	var names []string
	for _, o := range out {
		if o.Path == "kustomization.yaml" || o.Path == AppEntryFile {
			continue
		}
		names = append(names, o.Path)
	}
	return names
}

// Argo CD needs a Kustomization to apply image digest overrides.
func kustomization(c *config.Config, out []Output) string {
	var b strings.Builder
	b.WriteString("# Image Updater pins the digest for :latest on the live Argo CD\n")
	b.WriteString("# Application in spec.source.kustomize.images. Argo CD uses this\n")
	b.WriteString("# Kustomization to apply it. Without this file, Argo CD treats the\n")
	b.WriteString("# manifests as a plain directory and Image Updater skips the app.\n")
	b.WriteString("apiVersion: kustomize.config.k8s.io/v1beta1\nkind: Kustomization\nresources:\n")
	for _, n := range resourceNames(out) {
		fmt.Fprintf(&b, "  - %s\n", n)
	}
	fmt.Fprintf(&b, "images:\n  - name: %s\n    newTag: latest\n", c.Image.Repository)
	return b.String()
}

// Restrict the pod here. A namespace admission policy could block other
// workloads from restarting after a drain.
func deployment(c *config.Config, imageRef string) string {
	var b strings.Builder
	fmt.Fprintf(&b, `apiVersion: apps/v1
kind: Deployment
metadata:
  name: %s
  namespace: %s
  labels:
    app: %s
    team: %s
spec:
%s  # Allow one extra pod during rollout so a single replica can stay available.
  strategy:
    type: RollingUpdate
    rollingUpdate:
      maxUnavailable: 0
      maxSurge: 1
  revisionHistoryLimit: 3
  selector:
    matchLabels:
      app: %s
  template:
    metadata:
%s      labels:
        app: %s
        team: %s
    spec:
%s      # Allow time for in-flight requests to finish before SIGKILL.
      terminationGracePeriodSeconds: 30
      securityContext:
        seccompProfile:
          type: RuntimeDefault
      containers:
        - name: %s
          image: %s
          ports:
            - containerPort: %d
`, c.Name, c.Namespace, c.Name, c.Team, replicas(c), c.Name, metricsAnnotations(c), c.Name, c.Team, serviceAccountName(c), c.Name, imageRef, c.Port)

	b.WriteString(containerBody(c, "          "))
	fmt.Fprintf(&b, `          readinessProbe:
            httpGet:
              path: %s
              port: %d
            initialDelaySeconds: 2
            periodSeconds: 5
            timeoutSeconds: 3
            failureThreshold: 3
          livenessProbe:
            httpGet:
              path: %s
              port: %d
            initialDelaySeconds: 10
            periodSeconds: 30
            timeoutSeconds: 5
            failureThreshold: 5
`, c.Probes.Readiness(), c.Port, c.Probes.Path, c.Port)

	if c.Hardened {
		b.WriteString(`      volumes:
        - name: tmp
          emptyDir: {}
`)
	}
	return b.String()
}

func replicas(c *config.Config) string {
	if c.ScaleToZero != nil {
		return "  # The ScaledObject in " + ScaleToZeroFile + " controls replicas.\n" +
			"  # Setting the count here lets Argo CD reset it on sync.\n" +
			"  # Set the maximum in config.yaml instead.\n"
	}
	return fmt.Sprintf("  replicas: %d\n", c.Replicas)
}

func serviceAccountName(c *config.Config) string {
	sa := c.ServiceAccountName()
	if sa == "" {
		return ""
	}
	return fmt.Sprintf("      serviceAccountName: %s\n", sa)
}

// Alloy and Reloader must share one annotations key.
func metricsAnnotations(c *config.Config) string {
	var lines []string

	if c.Metrics && c.Port != 0 {
		lines = append(lines,
			`        k8s.grafana.com/scrape: "true"`,
			`        k8s.grafana.com/metrics.path: "/metrics"`,
			fmt.Sprintf(`        k8s.grafana.com/metrics.portNumber: "%d"`, c.Port))
	}

	// Reloader v1.4.16 expects secret.reloader.stakater.com/reload by
	// default. Verify the rollout after rotation because pods read these
	// values only at startup.
	if names := reloadSecrets(c); len(names) > 0 {
		lines = append(lines, fmt.Sprintf(
			`        reloader.stakater.com/secret-reload-on-change: %q`,
			strings.Join(names, ",")))
	}

	if len(lines) == 0 {
		return ""
	}
	return "      annotations:\n" + strings.Join(lines, "\n") + "\n"
}

func reloadSecrets(c *config.Config) []string {
	seen := map[string]bool{}
	if c.Secrets != nil {
		seen[c.SecretName()] = true
	}
	for _, v := range c.Env {
		if v.Secret != nil {
			seen[v.Secret.Name] = true
		}
	}
	if len(seen) == 0 {
		return nil
	}
	out := make([]string, 0, len(seen))
	for name := range seen {
		out = append(out, name)
	}
	sort.Strings(out)
	return out
}

func containerBody(c *config.Config, pad string) string {
	var b strings.Builder
	b.WriteString(indentBlock(`# Reuse a cached image when the digest matches. Without a digest,
# a node can keep running a stale :latest even after a restart.
# Check spec.source.kustomize.images on the live Argo CD Application.
imagePullPolicy: IfNotPresent
`, pad))
	// Apply explicit env values last so each variable appears once.
	env := map[string]config.EnvValue{}
	if c.Port != 0 {
		env["PORT"] = config.EnvLiteral(strconv.Itoa(c.Port))
	}
	if c.MinVersion != "" && c.MinVersion != config.DefaultMinVersion {
		env["MIN_VERSION"] = config.EnvLiteral(c.MinVersion)
	}
	for k, v := range c.Env {
		env[k] = v
	}
	// Keep PORT first for compatibility with existing manifests.
	var keys []string
	if _, ok := env["PORT"]; ok {
		keys = append(keys, "PORT")
	}
	for _, k := range sortedKeys(env) {
		if k != "PORT" {
			keys = append(keys, k)
		}
	}
	if len(keys) > 0 {
		b.WriteString(pad + "env:\n")
	}
	for _, k := range keys {
		fmt.Fprintf(&b, "%s  - name: %s\n", pad, k)
		if ref := env[k].Secret; ref != nil {
			fmt.Fprintf(&b, "%s    valueFrom:\n%s      secretKeyRef:\n%s        name: %s\n%s        key: %s\n",
				pad, pad, pad, ref.Name, pad, ref.Key)
			continue
		}
		fmt.Fprintf(&b, "%s    value: %q\n", pad, env[k].Literal)
	}
	if c.Secrets != nil {
		fmt.Fprintf(&b, "%senvFrom:\n%s  - secretRef:\n%s      name: %s\n",
			pad, pad, pad, c.SecretName())
	}
	fmt.Fprintf(&b, `%sresources:
%s  requests:
%s    cpu: %s
%s    memory: %s
%s  limits:
%s    memory: %s
`, pad, pad, pad, c.Resources.CPURequest, pad, c.Resources.MemoryRequest,
		pad, pad, c.Resources.MemoryLimit)

	if c.Hardened {
		fmt.Fprintf(&b, `%svolumeMounts:
%s  - name: tmp
%s    mountPath: /tmp
%ssecurityContext:
%s  allowPrivilegeEscalation: false
%s  runAsNonRoot: true
%s  runAsUser: 65532
%s  readOnlyRootFilesystem: true
%s  capabilities:
%s    drop: [ALL]
`, pad, pad, pad, pad, pad, pad, pad, pad, pad, pad)
	}
	return b.String()
}

func cronJob(c *config.Config, imageRef string) string {
	var b strings.Builder
	tz := c.TimeZone
	if tz == "" {
		tz = "UTC"
	}
	fmt.Fprintf(&b, `apiVersion: batch/v1
kind: CronJob
metadata:
  name: %s
  namespace: %s
  labels:
    app: %s
    team: %s
spec:
  schedule: "%s"
  # Set timeZone in config.yaml for local schedules. The default is UTC.
  timeZone: "%s"
  # Skip overlapping runs of this job.
  concurrencyPolicy: Forbid
  successfulJobsHistoryLimit: 1
  failedJobsHistoryLimit: 3
  jobTemplate:
    spec:
      # Limit each Job to ten minutes so a stalled run cannot block later ones.
      activeDeadlineSeconds: 600
      backoffLimit: 2
      template:
        metadata:
%s          labels:
            app: %s
            team: %s
        spec:
          restartPolicy: Never
          securityContext:
            seccompProfile:
              type: RuntimeDefault
%s          containers:
            - name: %s
              image: %s
`, c.Name, c.Namespace, c.Name, c.Team, c.Schedule, tz,
		// CronJob nests the pod template two levels deeper than Deployment.
		indentBlock(metricsAnnotations(c), "    "), c.Name, c.Team,
		indentBlock(serviceAccountName(c), "    "),
		c.Name, imageRef)

	b.WriteString(containerBody(c, "              "))
	if c.Hardened {
		b.WriteString(`          volumes:
            - name: tmp
              emptyDir: {}
`)
	}
	return b.String()
}

func indentBlock(s, pad string) string {
	if s == "" {
		return ""
	}
	var b strings.Builder
	for _, line := range strings.Split(strings.TrimRight(s, "\n"), "\n") {
		if strings.TrimSpace(line) == "" {
			b.WriteString("\n")
			continue
		}
		b.WriteString(pad + line + "\n")
	}
	return b.String()
}

// Ingress and InterceptorRoute use servicePort. The container listens on the
// configured target port.
const servicePort = 80

func service(c *config.Config) string {
	return fmt.Sprintf(`apiVersion: v1
kind: Service
metadata:
  name: %s
  namespace: %s
spec:
  selector:
    app: %s
  ports:
    - port: %d
      targetPort: %d
`, c.Name, c.Namespace, c.Name, servicePort, c.Port)
}

// ESOAPIVersion applies to SecretStore and ExternalSecret. If an upgrade
// drops this version, update it here and re-render affected services.
const ESOAPIVersion = "external-secrets.io/v1beta1"

func externalSecret(c *config.Config) string {
	var b strings.Builder
	sa, store, secret := c.ServiceAccountName(), c.SecretStoreName(), c.SecretName()
	fmt.Fprintf(&b, `apiVersion: v1
kind: ServiceAccount
metadata:
  name: %s
  namespace: %s
---
apiVersion: ESO_API_VERSION
kind: SecretStore
metadata:
  name: %s
  namespace: %s
spec:
  provider:
    vault:
      server: http://vault.default.svc.cluster.local:8200
      path: kv
      version: v2
      auth:
        kubernetes:
          mountPath: kubernetes
          role: %s
          serviceAccountRef:
            name: %s
---
apiVersion: ESO_API_VERSION
kind: ExternalSecret
metadata:
  name: %s
  namespace: %s
spec:
  refreshInterval: 1h
  secretStoreRef:
    name: %s
    kind: SecretStore
  target:
    name: %s
  data:
`, sa, c.Namespace, store, c.Namespace, c.VaultRoleName(), sa, secret, c.Namespace, store, secret)
	for _, k := range c.Secrets.Keys {
		fmt.Fprintf(&b, "    - secretKey: %s\n      remoteRef: { key: %s, property: %s }\n",
			k.Env, k.PathUnder(c.Secrets.VaultPath), k.Property)
	}
	return strings.ReplaceAll(b.String(), "ESO_API_VERSION", ESOAPIVersion)
}

// Controller, redirect and rate limit apply to a whole Ingress. Mixing HTTP
// and HTTPS hosts can disable TLS redirects.
type ingressGroup struct {
	class string
	tls   bool
	rps   int
}

// Include the rate only to disambiguate groups. Adding a limit to a lone
// Ingress must preserve its name and TLS Secret.
func (g ingressGroup) name(svc string, ambiguous bool) string {
	n := svc
	if g.class == "public" {
		n += "-public"
	}
	if !g.tls {
		n += "-lan"
	}
	if ambiguous && g.rps > 0 {
		n += fmt.Sprintf("-rps%d", g.rps)
	}
	return n
}

func ingress(c *config.Config) string {
	var order []ingressGroup
	seen := map[ingressGroup]bool{}
	hosts := map[ingressGroup][]config.IngressHost{}
	for _, h := range c.Ingress.Hosts {
		class := "external"
		if h.IsPublic(c.Ingress.Public) {
			class = "public"
		}
		g := ingressGroup{class, h.TLS, h.RateLimitRPS}
		if !seen[g] {
			seen[g] = true
			order = append(order, g)
		}
		hosts[g] = append(hosts[g], h)
	}
	sort.Slice(order, func(i, j int) bool {
		a, b := order[i], order[j]
		if a.class != b.class {
			return a.class < b.class
		}
		if a.tls != b.tls {
			return a.tls
		}
		return a.rps < b.rps
	})

	var b strings.Builder
	for _, g := range order {
		hs := hosts[g]
		if len(hs) == 0 {
			continue
		}
		if b.Len() > 0 {
			b.WriteString("---\n")
		}
		ambiguous := false
		for _, other := range order {
			if other != g && other.class == g.class && other.tls == g.tls {
				ambiguous = true
			}
		}
		b.WriteString(ingressDoc(c, g.class, g.name(c.Name, ambiguous), hs, g.tls, g.rps))
	}
	return b.String()
}

func ingressDoc(c *config.Config, class, name string, hosts []config.IngressHost, tls bool, rps int) string {
	var b strings.Builder
	fmt.Fprintf(&b, `apiVersion: networking.k8s.io/v1
kind: Ingress
metadata:
  name: %s
  namespace: %s
  annotations:
`, name, c.Namespace)
	if tls {
		b.WriteString("    cert-manager.io/cluster-issuer: letsencrypt-prod\n")
	} else {
		b.WriteString("    nginx.ingress.kubernetes.io/ssl-redirect: \"false\"\n")
	}
	if prefix := c.Ingress.Path; prefix != "" && prefix != "/" {
		b.WriteString(`    nginx.ingress.kubernetes.io/use-regex: "true"
    nginx.ingress.kubernetes.io/rewrite-target: /$2
`)
	}
	if c.Ingress.Authelia {
		b.WriteString(`    nginx.ingress.kubernetes.io/auth-url: "http://authelia.authelia.svc.cluster.local/api/verify"
    nginx.ingress.kubernetes.io/auth-signin: "https://auth.home.chrisscotmartin.com/?rd=$scheme://$host$escaped_request_uri"
`)
	}
	if rps > 0 {
		fmt.Fprintf(&b, "    nginx.ingress.kubernetes.io/limit-rps: \"%d\"\n", rps)
	}
	fmt.Fprintf(&b, "spec:\n  ingressClassName: %s\n", class)
	if tls {
		names := make([]string, len(hosts))
		for i, h := range hosts {
			names[i] = h.Name
		}
		// Sharing a Secret across host sets can make cert-manager overwrite
		// one certificate with the other.
		fmt.Fprintf(&b, "  tls:\n    - hosts: [%s]\n      secretName: %s-tls\n",
			strings.Join(names, ", "), name)
	}
	b.WriteString("  rules:\n")
	// Match /api and /api/... but exclude /apifoo. Forward the second group.
	rulePath, pathType := "/", "Prefix"
	if prefix := c.Ingress.Path; prefix != "" && prefix != "/" {
		rulePath, pathType = prefix+"(/|$)(.*)", "ImplementationSpecific"
	}
	backend, port := c.Name, servicePort
	if c.ScaleToZero != nil {
		backend, port = interceptorAlias(c), interceptorPort
	}
	for _, h := range hosts {
		fmt.Fprintf(&b, `    - host: %s
      http:
        paths:
          - path: %s
            pathType: %s
            backend:
              service:
%s                name: %s
                port:
                  number: %d
`, h.Name, rulePath, pathType, backendComment(c), backend, port)
	}
	return b.String()
}

// Source supplies the repository and local files for [All].
type Source struct {
	RepoURL string // https://github.com/<owner>/<repo>
	Path    string // deploy directory, relative to the repo root

	// Manifests maps each configured filename to its contents.
	Manifests map[string]string

	WakingPage string
}

func appPath(deployDir, name string) string {
	if deployDir == "" {
		return ""
	}
	return deployDir + "/" + name
}

// AppEntryFile matches the ApplicationSet file generator's */argocd.json
// pattern.
const AppEntryFile = "argocd.json"

// AppParams must match the JSON keys in the homelab ApplicationSet template.
type AppParams struct {
	Name      string `json:"name"`
	Team      string `json:"team"`
	Namespace string `json:"namespace"`
	Image     string `json:"image"` // repository without the :latest tag that the template adds

	// RepoURL may be empty in a scaffold without a Git origin.
	RepoURL string `json:"repoURL,omitempty"`
	// ManifestPath points to the Kustomization in RepoURL. The file generator
	// reserves path for the GitOps directory containing argocd.json.
	ManifestPath string `json:"manifestPath,omitempty"`
}

// AppEntry encodes ApplicationSet parameters as argocd.json. The shared
// template adds sync policy and image updater annotations.
func AppEntry(c *config.Config, src Source) (string, error) {
	b, err := json.MarshalIndent(AppParams{
		Name:         c.Name,
		Team:         c.Team,
		Namespace:    c.Namespace,
		Image:        c.Image.Repository,
		RepoURL:      src.RepoURL,
		ManifestPath: appPath(src.Path, c.Name),
	}, "", "  ")
	if err != nil {
		return "", err
	}
	return string(b) + "\n", nil
}

func sortedKeys[V any](m map[string]V) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}
