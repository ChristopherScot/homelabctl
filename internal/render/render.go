// Package render builds Kubernetes manifests and Argo CD ApplicationSet input
// for one service. The caller supplies repository details and any extra
// manifest contents so the renderer needs no checkout.
//
// Keep Kubernetes-specific choices such as resource patches here. A second
// deployment target could share [Output] but would need its own rules for
// settings such as resource limits and pod security.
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

// ImagePlaceholder marks the image reference in patches and overrides. Replace
// it as literal text so templates for tools like ESO keep their own
// expressions.
const ImagePlaceholder = "{{ .ImageURL }}"

// Output is one rendered file.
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

// imageRef uses :latest for repeatable renders. In this setup
// argocd-image-updater pins the digest on the live Application, so CI can
// compare the committed manifests without looking up a build.
func imageRef(c *config.Config) string {
	return c.Image.Repository + ":latest"
}

// ManifestDir holds user-supplied manifests below the service's output
// directory. A file named service.yaml there cannot overwrite the generated
// Service at the root.
const ManifestDir = "manifests"

func manifestPath(name string) string {
	return ManifestDir + "/" + name
}

// Files lists the output paths for c without rendering them. Init uses it to
// validate --overwrite before the Git remote or manifest contents are
// available.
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

// selected pairs an output path with its renderer so Files can skip rendering.
type selected struct {
	path string
	body func(c *config.Config, imageRef string) string
}

// selectedFiles chooses the generated resources for both [Files] and [All].
// They add the Kustomization and ApplicationSet input after the resource list.
// Only All needs src because Files never calls the render functions.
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

// All renders a service's resources, Kustomization and ApplicationSet input.
// If rendering fails, it returns no files so callers cannot publish partial
// output or skip a failed patch.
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
			// Keep application patches and overrides away from KEDA.
			// Otherwise a Service patch would also change its alias.
			out = append(out, Output{Path: f.path, Body: f.body(c, imageRef)})
			continue
		}
		add(f.path, f.body(c, imageRef))
	}
	// Copy user manifests outside add so patches and overrides cannot
	// change them. A repeated filename would put the same resource in the
	// Kustomization twice.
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
	// Report a failed patch before checking the incomplete file set.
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
	// ApplicationSet input must stay outside the Kustomization and bypass
	// patches and overrides.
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

// ShadowedPatches reports each patch kind found in an override as "Kind (in
// path)". An override bypasses patching. A kind can still appear in the
// output, so UnknownPatchKinds cannot detect this case.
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

// validManifest requires at least one non-null document and checks each one
// for apiVersion and kind. It accepts custom resources without knowing their
// schemas. A malformed file can block the entire Kustomize build.
func validManifest(name, body string) error {
	// Decode the stream to handle CRLF and separators like "--- # note".
	// Splitting on a fixed delimiter can leave later documents unchecked
	// because yaml.Unmarshal reads the first document.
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
		// Skip empty and comment-only documents.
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

// resourceNames lists Kustomize inputs, excluding the Kustomization itself and
// the ApplicationSet parameters.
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

// kustomization lets Argo CD apply the image digest override. Without this
// file Argo CD treats the output as a plain directory and the image updater
// skips the app.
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

// deployment sets pod security options without labelling the shared Namespace.
// A restricted admission policy on the Namespace could prevent other workloads
// from restarting after a rollout or node drain. The homelab ApplicationSet
// uses CreateNamespace=true.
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
	// Poll readiness more often so the Service can stop sending traffic to
	// a struggling pod before liveness failures trigger a restart.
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

// replicas omits the field when KEDA controls the Deployment.
func replicas(c *config.Config) string {
	if c.ScaleToZero != nil {
		return "  # The ScaledObject in " + ScaleToZeroFile + " controls replicas.\n" +
			"  # Setting the count here lets Argo CD reset it on sync.\n" +
			"  # Set the maximum in config.yaml instead.\n"
	}
	return fmt.Sprintf("  replicas: %d\n", c.Replicas)
}

// serviceAccountName sets the pod's account to the one bound to its Vault
// role. Omit the field if the service has no secrets block.
func serviceAccountName(c *config.Config) string {
	sa := c.ServiceAccountName()
	if sa == "" {
		return ""
	}
	return fmt.Sprintf("      serviceAccountName: %s\n", sa)
}

// metricsAnnotations combines Alloy and Reloader settings under one
// annotations key. Two separate blocks would produce a duplicate YAML key.
func metricsAnnotations(c *config.Config) string {
	var lines []string

	// Alloy needs a port to scrape. CronJobs omit it by default.
	if c.Metrics && c.Port != 0 {
		lines = append(lines,
			`        k8s.grafana.com/scrape: "true"`,
			`        k8s.grafana.com/metrics.path: "/metrics"`,
			fmt.Sprintf(`        k8s.grafana.com/metrics.portNumber: "%d"`, c.Port))
	}

	// Containers read these values at startup. This annotation lists
	// the Secrets, but Reloader v1.4.16 looks for a different key by
	// default (secret.reloader.stakater.com/reload). Verify the rollout
	// after rotation.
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

// reloadSecrets returns sorted, distinct Secret names from the secrets block
// and env references.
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

// containerBody renders the common container fields at the caller's
// indentation. The Deployment adds its own probes.
func containerBody(c *config.Config, pad string) string {
	var b strings.Builder
	b.WriteString(indentBlock(`# Reuse a cached image when the digest matches. Without a digest,
# a node can keep running a stale :latest even after a restart.
# Check spec.source.kustomize.images on the live Argo CD Application.
imagePullPolicy: IfNotPresent
`, pad))
	// Seed the defaults before applying explicit env values so each
	// variable appears once. A job without a port needs no PORT variable.
	env := map[string]config.EnvValue{}
	if c.Port != 0 {
		env["PORT"] = config.EnvLiteral(strconv.Itoa(c.Port))
	}
	// The server reads MIN_VERSION at startup. Changing the minimum
	// requires a restart but no rebuild.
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
	// Omit an empty env block to avoid a null value.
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

// cronJob renders a scheduled workload with the same container settings as a
// Deployment.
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
		// The CronJob pod template sits two levels deeper than a
		// Deployment's. Four more spaces keep the annotations under
		// metadata.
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

// indentBlock adds pad to each nonblank line of a YAML fragment.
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

// servicePort is the Service port used by the Ingress or InterceptorRoute.
// The container listens on the target port from config.yaml.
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

// ESOAPIVersion is the API version for both SecretStore and ExternalSecret.
// The check command compares it with kubectl api-resources output. If an ESO
// upgrade drops this version, update it here and re-render affected services.
const ESOAPIVersion = "external-secrets.io/v1beta1"

// externalSecret uses one role and ServiceAccount for the service. Each key
// can select a different Vault path through remoteRef.key.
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

// ingressGroup collects hosts that can share an Ingress. The controller class
// applies to the whole resource, as do the redirect and rate-limit
// annotations. Mixing HTTP and HTTPS hosts could disable redirects on a TLS
// host.
type ingressGroup struct {
	class string
	tls   bool
	rps   int
}

// name distinguishes Ingresses by controller and TLS settings. Include the
// rate only for a limited group that would share another group's name. This
// keeps a single Ingress and its TLS Secret stable when a host gains a limit.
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
	// Route each host by its effective public setting so exposing one
	// hostname can leave the others on the LAN.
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
	// Sort the groups for repeatable output.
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
		// Groups with the same class and TLS setting differ by rate
		// limit.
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

// ingressDoc renders one group of hosts and its shared annotations.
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
		// HTTP hosts have no matching certificate. Skip the issuer and
		// disable HTTPS redirects for this group.
		b.WriteString("    nginx.ingress.kubernetes.io/ssl-redirect: \"false\"\n")
	}
	if prefix := c.Ingress.Path; prefix != "" && prefix != "/" {
		// Forward the second capture group so a request to
		// /api/pokemon reaches a service mounted at /api as /pokemon.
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
		// Name the Secret after its Ingress. Sharing a Secret across
		// different host sets can make cert-manager replace one
		// certificate with another on each reconciliation.
		fmt.Fprintf(&b, "  tls:\n    - hosts: [%s]\n      secretName: %s-tls\n",
			strings.Join(names, ", "), name)
	}
	b.WriteString("  rules:\n")
	// Match /api and /api/... without matching /apifoo. The second group
	// supplies the path for rewrite-target.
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

// Source supplies repository details for Argo CD and any extra manifests the
// caller read from the service directory.
type Source struct {
	RepoURL string // https://github.com/<owner>/<repo>
	Path    string // deploy directory, relative to the repo root

	// Manifests maps each base filename in config.Manifests to its
	// contents.
	Manifests map[string]string

	// WakingPage holds the HTML read from the configured file.
	WakingPage string
}

// appPath appends the service name to deployDir. An empty deployDir yields an
// empty path.
func appPath(deployDir, name string) string {
	if deployDir == "" {
		return ""
	}
	return deployDir + "/" + name
}

// AppEntryFile matches the ApplicationSet file generator's */argocd.json
// pattern.
const AppEntryFile = "argocd.json"

// AppParams defines the parameters for one service in the homelab
// ApplicationSet. Keep the JSON keys in sync with its template.
type AppParams struct {
	Name      string `json:"name"`
	Team      string `json:"team"`
	Namespace string `json:"namespace"`
	Image     string `json:"image"` // repository without the :latest tag that the template adds

	// RepoURL points to the service repository. A scaffold without a Git
	// origin can omit it.
	RepoURL string `json:"repoURL,omitempty"`
	// ManifestPath locates the service's Kustomization in RepoURL. The
	// file generator reserves path for the directory containing
	// argocd.json in the GitOps repository.
	ManifestPath string `json:"manifestPath,omitempty"`
}

// AppEntry encodes a service's ApplicationSet parameters as argocd.json. The
// shared template supplies the sync policy and image updater annotations.
func AppEntry(c *config.Config, src Source) (string, error) {
	b, err := json.MarshalIndent(AppParams{
		Name:      c.Name,
		Team:      c.Team,
		Namespace: c.Namespace,
		Image:     c.Image.Repository,
		RepoURL:   src.RepoURL,
		// Argo CD needs the directory containing kustomization.yaml.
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
