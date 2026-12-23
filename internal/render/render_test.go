package render

import (
	"encoding/json"
	"regexp"
	"strings"
	"testing"

	"github.com/ChristopherScot/homelabctl/internal/config"
	"gopkg.in/yaml.v3"
)

func mustAll(t *testing.T, c *config.Config) []Output {
	t.Helper()
	outs, err := All(c, Source{})
	if err != nil {
		t.Fatalf("All() = %v", err)
	}
	return outs
}

func mustConfig(t *testing.T, c *config.Config) *config.Config {
	t.Helper()
	if err := c.Complete(); err != nil {
		t.Fatalf("Validate() = %v", err)
	}
	return c
}

// Start with the same hardening and metrics defaults that config.Load uses.
func base() *config.Config {
	c := config.Defaults()
	c.Name, c.Team, c.Runtime, c.Port = "svc", "t", "go-service", 3000
	c.Image = config.Image{Repository: "ghcr.io/o/svc"}
	return &c
}

// Argo CD needs a Kustomization to apply image overrides for this app.
func TestAlwaysRendersKustomizationWithImages(t *testing.T) {
	out := mustAll(t, mustConfig(t, base()))

	var k string
	for _, o := range out {
		if o.Path == "kustomization.yaml" {
			k = o.Body
		}
	}
	if k == "" {
		t.Fatal("no kustomization.yaml rendered")
	}
	if !strings.Contains(k, "images:") {
		t.Error("kustomization.yaml has no images: block for image-updater to write")
	}
	if !strings.Contains(k, "ghcr.io/o/svc") {
		t.Error("kustomization.yaml images: does not name the image")
	}
}

func TestKustomizationListsEveryResource(t *testing.T) {
	c := base()
	c.Ingress = &config.Ingress{Hosts: config.IngressHosts("svc.example.com")}
	c.Secrets = &config.Secrets{VaultPath: "svc/config", Keys: config.EnvKeys("TOKEN")}
	out := mustAll(t, mustConfig(t, c))

	var k string
	for _, o := range out {
		if o.Path == "kustomization.yaml" {
			k = o.Body
		}
	}
	for _, o := range out {
		// Exclude the Kustomization itself and the ApplicationSet
		// input.
		if o.Path == "kustomization.yaml" || o.Path == AppEntryFile {
			continue
		}
		if !strings.Contains(k, o.Path) {
			t.Errorf("kustomization.yaml does not list %s", o.Path)
		}
	}
	if strings.Contains(k, AppEntryFile) {
		t.Errorf("kustomization.yaml lists %s, which Argo would try to apply:\n%s", AppEntryFile, k)
	}
}

// An override may contain ESO template expressions that must reach ESO intact.
func TestOverrideSubstitutesOnlyImagePlaceholder(t *testing.T) {
	c := base()
	c.Overrides = map[string]string{
		"deployment.yaml": "image: " + ImagePlaceholder + "\nbody: {{ .username | b64enc }}\n",
	}
	for _, o := range mustAll(t, mustConfig(t, c)) {
		if o.Path != "deployment.yaml" {
			continue
		}
		// The digest override lives on the Argo CD Application.
		if !strings.Contains(o.Body, "ghcr.io/o/svc:latest") {
			t.Errorf("ImageURL placeholder was not substituted in the override:\n%s", o.Body)
		}
		if !strings.Contains(o.Body, "{{ .username | b64enc }}") {
			t.Error("override's other templating was mangled")
		}
	}
}

func TestHardenedByDefault(t *testing.T) {
	for _, o := range mustAll(t, mustConfig(t, base())) {
		if o.Path != "deployment.yaml" {
			continue
		}
		for _, want := range []string{"runAsNonRoot: true", "runAsUser: 65532", "readOnlyRootFilesystem: true"} {
			if !strings.Contains(o.Body, want) {
				t.Errorf("deployment missing %q", want)
			}
		}
	}
}

func TestIngressClassFollowsPublic(t *testing.T) {
	for _, tc := range []struct {
		public bool
		want   string
	}{
		{true, "ingressClassName: public"},
		{false, "ingressClassName: external"},
	} {
		c := base()
		c.Ingress = &config.Ingress{Hosts: config.IngressHosts("h.example.com"), Public: tc.public}
		found := false
		for _, o := range mustAll(t, mustConfig(t, c)) {
			if o.Path == "ingress.yaml" && strings.Contains(o.Body, tc.want) {
				found = true
			}
		}
		if !found {
			t.Errorf("public=%v: expected %q", tc.public, tc.want)
		}
	}
}

func TestCronJobRendersJobShapeNotDeployment(t *testing.T) {
	c := base()
	c.Kind = config.KindCronJob
	c.Schedule = "*/5 * * * *"
	c.TimeZone = "America/New_York"
	out := mustAll(t, mustConfig(t, c))

	var paths []string
	var cron string
	for _, o := range out {
		paths = append(paths, o.Path)
		if o.Path == "cronjob.yaml" {
			cron = o.Body
		}
	}
	if cron == "" {
		t.Fatalf("no cronjob.yaml rendered; got %v", paths)
	}
	for _, unwanted := range []string{"deployment.yaml", "service.yaml"} {
		for _, p := range paths {
			if p == unwanted {
				t.Errorf("cron job rendered %s, which it has no use for", unwanted)
			}
		}
	}
	for _, want := range []string{
		`schedule: "*/5 * * * *"`,
		`timeZone: "America/New_York"`,
		"concurrencyPolicy: Forbid",
		"restartPolicy: Never",
		"activeDeadlineSeconds",
	} {
		if !strings.Contains(cron, want) {
			t.Errorf("cronjob.yaml missing %q", want)
		}
	}
	if strings.Contains(cron, "readinessProbe") {
		t.Error("cron job has a readiness probe; a job that exits is never ready")
	}
}

func TestCronJobStillHardenedAndGetsSecrets(t *testing.T) {
	c := base()
	c.Kind = config.KindCronJob
	c.Schedule = "0 3 * * *"
	c.Secrets = &config.Secrets{VaultPath: "svc/config", Keys: config.EnvKeys("TOKEN")}
	for _, o := range mustAll(t, mustConfig(t, c)) {
		if o.Path != "cronjob.yaml" {
			continue
		}
		for _, want := range []string{"runAsNonRoot: true", "seccompProfile", "secretRef", "svc-secrets"} {
			if !strings.Contains(o.Body, want) {
				t.Errorf("cronjob.yaml missing %q", want)
			}
		}
	}
}

// The ssl-redirect annotation applies to an entire Ingress. Disabling it for a
// .lab host must leave the TLS host's redirect alone.
func TestMixedHostsRenderAsTwoIngresses(t *testing.T) {
	c := base()
	c.Ingress = &config.Ingress{Hosts: config.IngressHosts("svc.example.com", "svc.lab")}

	var ing string
	for _, o := range mustAll(t, mustConfig(t, c)) {
		if strings.HasSuffix(o.Path, "ingress.yaml") {
			ing = o.Body
		}
	}
	if ing == "" {
		t.Fatal("no ingress rendered")
	}

	docs := strings.Split(ing, "---")
	if len(docs) != 2 {
		t.Fatalf("got %d Ingress documents, want 2:\n%s", len(docs), ing)
	}
	tlsDoc, lanDoc := docs[0], docs[1]

	if !strings.Contains(tlsDoc, "cert-manager.io/cluster-issuer") {
		t.Error("the certified Ingress has no issuer")
	}
	if !strings.Contains(tlsDoc, "svc.example.com") || strings.Contains(tlsDoc, "svc.lab") {
		t.Errorf("the certified Ingress should hold only the certifiable host:\n%s", tlsDoc)
	}
	if strings.Contains(tlsDoc, "ssl-redirect") {
		t.Errorf("the certified host lost its HTTPS redirect:\n%s", tlsDoc)
	}

	if strings.Contains(lanDoc, "cert-manager.io/cluster-issuer") {
		t.Errorf("the plain Ingress names an issuer; cert-manager would retry an order forever:\n%s", lanDoc)
	}
	if strings.Contains(lanDoc, "tls:") {
		t.Errorf("the plain Ingress has a tls block for a name no CA will sign:\n%s", lanDoc)
	}
	if !strings.Contains(lanDoc, `ssl-redirect: "false"`) {
		t.Errorf("the plain host would 308 to a certificate that cannot cover it:\n%s", lanDoc)
	}
}

func TestSingleCertifiableHostRendersOneIngress(t *testing.T) {
	c := base()
	c.Ingress = &config.Ingress{Hosts: config.IngressHosts("svc.example.com")}

	for _, o := range mustAll(t, mustConfig(t, c)) {
		if strings.HasSuffix(o.Path, "ingress.yaml") {
			if strings.Contains(o.Body, "---") {
				t.Errorf("a single host rendered two Ingresses:\n%s", o.Body)
			}
			if strings.Contains(o.Body, "ssl-redirect") {
				t.Errorf("a certified host should keep its redirect:\n%s", o.Body)
			}
		}
	}
}

// A Pod Security Admission label would affect other workloads in the same
// namespace on their next rollout.
func TestNoNamespaceIsRendered(t *testing.T) {
	for _, o := range mustAll(t, mustConfig(t, base())) {
		if strings.Contains(o.Path, "namespace") {
			t.Errorf("rendered %s; a namespace belongs to whoever owns it", o.Path)
		}
		if strings.Contains(o.Body, "pod-security.kubernetes.io") {
			t.Errorf("%s sets a namespace-wide security level:\n%s", o.Path, o.Body)
		}
	}
}

// Check the pod settings the renderer supplies for restricted namespaces.
func TestPodMeetsRestrictedWithoutTheNamespaceLabel(t *testing.T) {
	var dep string
	for _, o := range mustAll(t, mustConfig(t, base())) {
		if strings.HasSuffix(o.Path, "deployment.yaml") {
			dep = o.Body
		}
	}
	if dep == "" {
		t.Fatal("no deployment rendered")
	}
	for _, required := range []string{
		"runAsNonRoot: true",
		"allowPrivilegeEscalation: false",
		"drop: [ALL]",
		"type: RuntimeDefault",
	} {
		if !strings.Contains(dep, required) {
			t.Errorf("missing %q; the pod would be rejected by a restricted namespace:\n%s", required, dep)
		}
	}
	if strings.Contains(dep, "privileged: true") {
		t.Error("the pod asks to be privileged, which no restricted namespace admits")
	}
}

// ESO uses remoteRef.key as a literal path, including nested segments.
func TestVaultPathReachesRemoteRefVerbatim(t *testing.T) {
	c := base()
	c.Secrets = &config.Secrets{VaultPath: "team/svc/config", Keys: config.EnvKeys("TOK")}

	var body string
	for _, o := range mustAll(t, mustConfig(t, c)) {
		if strings.HasSuffix(o.Path, "externalsecret.yaml") {
			body = o.Body
		}
	}
	if body == "" {
		t.Fatal("no externalsecret rendered")
	}
	if !strings.Contains(body, "key: team/svc/config") {
		t.Errorf("vaultPath was not passed through as remoteRef.key:\n%s", body)
	}
}

// Keys at different Vault paths can share one ExternalSecret.
func TestAKeyCanReadFromAnotherVaultPath(t *testing.T) {
	c := base()
	c.Secrets = &config.Secrets{
		VaultPath: "cert-manager/route53",
		Keys: []config.SecretKey{
			{Env: "AWS_ACCESS_KEY_ID", Property: "access_key_id"},
			{Env: "NTFY_TOKEN", Property: "grafana_token", Path: "ntfy/config"},
		},
	}

	var body string
	for _, o := range mustAll(t, mustConfig(t, c)) {
		if strings.HasSuffix(o.Path, "externalsecret.yaml") {
			body = o.Body
		}
	}
	if body == "" {
		t.Fatal("no externalsecret rendered")
	}
	for _, want := range []string{
		"remoteRef: { key: cert-manager/route53, property: access_key_id }",
		"remoteRef: { key: ntfy/config, property: grafana_token }",
	} {
		if !strings.Contains(body, want) {
			t.Errorf("missing %q:\n%s", want, body)
		}
	}
	if n := strings.Count(body, "kind: ExternalSecret"); n != 1 {
		t.Errorf("rendered %d ExternalSecrets, want 1", n)
	}
}

// The check command compares ESOAPIVersion with the cluster's API resources.
func TestExternalSecretUsesTheSharedAPIVersion(t *testing.T) {
	c := base()
	c.Secrets = &config.Secrets{VaultPath: "svc", Keys: config.EnvKeys("TOK")}

	var body string
	for _, o := range mustAll(t, mustConfig(t, c)) {
		if strings.HasSuffix(o.Path, "externalsecret.yaml") {
			body = o.Body
		}
	}
	if body == "" {
		t.Fatal("no externalsecret rendered")
	}
	// One occurrence each for SecretStore and ExternalSecret.
	if got := strings.Count(body, "apiVersion: "+ESOAPIVersion); got != 2 {
		t.Errorf("declared %s %d times, want 2:\n%s", ESOAPIVersion, got, body)
	}
	if strings.Contains(body, "ESO_API_VERSION") {
		t.Error("the placeholder survived into the manifest")
	}
}

// Checking the kind alone misses this case. The override still contains a
// Deployment but bypasses its patch.
func TestOverrideShadowingAPatchIsAnError(t *testing.T) {
	c := base()
	c.Patches = map[string]string{
		"Deployment": "metadata:\n  annotations:\n    example.com/x: \"1\"\n",
	}
	c.Overrides = map[string]string{
		"deployment.yaml": "apiVersion: apps/v1\nkind: Deployment\nmetadata:\n  name: svc\n",
	}
	_, err := All(mustConfig(t, c), Source{})
	if err == nil {
		t.Fatal("an override swallowed a patch and render reported success")
	}
	for _, want := range []string{"Deployment", "deployment.yaml"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("error does not mention %q: %v", want, err)
		}
	}
}

func TestOverrideAndPatchOnDifferentFilesBothApply(t *testing.T) {
	c := base()
	c.Patches = map[string]string{
		"Service": "metadata:\n  annotations:\n    example.com/svc: \"1\"\n",
	}
	c.Overrides = map[string]string{
		"deployment.yaml": "apiVersion: apps/v1\nkind: Deployment\nmetadata:\n  name: svc\n",
	}
	var svc string
	for _, o := range mustAll(t, mustConfig(t, c)) {
		if o.Path == "service.yaml" {
			svc = o.Body
		}
	}
	if !strings.Contains(svc, "example.com/svc") {
		t.Errorf("the Service patch did not apply:\n%s", svc)
	}
}

func TestOverrideNamingNoGeneratedFileIsAnError(t *testing.T) {
	c := base()
	c.Overrides = map[string]string{"deploymnet.yaml": "kind: Deployment\n"}
	_, err := All(mustConfig(t, c), Source{})
	if err == nil {
		t.Fatal("a misspelt override path was accepted")
	}
	// Check that the error suggests a valid path alongside the typo.
	for _, want := range []string{"deploymnet.yaml", "deployment.yaml"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("error does not mention %q: %v", want, err)
		}
	}
}

// The homelab ApplicationSet reads these JSON keys by name.
func TestAppEntryCarriesTheGeneratorsParameters(t *testing.T) {
	c := base()
	c.Team = "me-myself-and-i"
	c.Namespace = "elsewhere" // exercise a namespace override
	out := mustAll(t, mustConfig(t, c))

	var body string
	for _, o := range out {
		if o.Path == AppEntryFile {
			body = o.Body
		}
	}
	if body == "" {
		t.Fatalf("no %s rendered", AppEntryFile)
	}
	var got map[string]string
	if err := json.Unmarshal([]byte(body), &got); err != nil {
		t.Fatalf("%s is not valid JSON: %v\n%s", AppEntryFile, err, body)
	}
	for k, want := range map[string]string{
		"name":      "svc",
		"team":      "me-myself-and-i",
		"namespace": "elsewhere",
		"image":     "ghcr.io/o/svc",
	} {
		if got[k] != want {
			t.Errorf("%s[%q] = %q, want %q", AppEntryFile, k, got[k], want)
		}
	}
	// The ApplicationSet appends :latest.
	if strings.Contains(got["image"], ":") {
		t.Errorf("image %q carries a tag; the template appends :latest", got["image"])
	}
}

func TestIngressPathMountsTheServiceUnderAPrefix(t *testing.T) {
	c := base()
	c.Ingress = &config.Ingress{
		Hosts: config.IngressHosts("pokemon.example.com"),
		Path:  "/api",
	}
	var body string
	for _, o := range mustAll(t, mustConfig(t, c)) {
		if o.Path == "ingress.yaml" {
			body = o.Body
		}
	}
	if body == "" {
		t.Fatal("no ingress rendered")
	}
	// The path boundary keeps /apifoo from matching /api.
	if !strings.Contains(body, "path: /api(/|$)(.*)") {
		t.Errorf("rule path does not guard the prefix boundary:\n%s", body)
	}
	// The rewrite uses the regex's second capture group.
	for _, want := range []string{
		`nginx.ingress.kubernetes.io/use-regex: "true"`,
		"nginx.ingress.kubernetes.io/rewrite-target: /$2",
		"pathType: ImplementationSpecific",
	} {
		if !strings.Contains(body, want) {
			t.Errorf("ingress missing %q:\n%s", want, body)
		}
	}
}

func TestIngressWithoutAPathIsAPlainPrefix(t *testing.T) {
	c := base()
	c.Ingress = &config.Ingress{Hosts: config.IngressHosts("svc.example.com")}
	var body string
	for _, o := range mustAll(t, mustConfig(t, c)) {
		if o.Path == "ingress.yaml" {
			body = o.Body
		}
	}
	if !strings.Contains(body, "path: /\n") || !strings.Contains(body, "pathType: Prefix") {
		t.Errorf("default ingress is not a plain prefix match:\n%s", body)
	}
	if strings.Contains(body, "rewrite-target") {
		t.Errorf("a service with no ingress.path should not rewrite:\n%s", body)
	}
}

// Argo CD needs the directory containing kustomization.yaml, one level below
// deploy/.
func TestAppEntryPointsAtTheManifestDirectory(t *testing.T) {
	c := base()
	src := Source{RepoURL: "https://github.com/o/mono", Path: "services/svc/deploy"}

	var body string
	for _, o := range mustAllSrc(t, mustConfig(t, c), src) {
		if o.Path == AppEntryFile {
			body = o.Body
		}
	}
	var got map[string]string
	if err := json.Unmarshal([]byte(body), &got); err != nil {
		t.Fatalf("%s is not valid JSON: %v", AppEntryFile, err)
	}
	if got["repoURL"] != src.RepoURL {
		t.Errorf("repoURL = %q, want %q", got["repoURL"], src.RepoURL)
	}
	if want := "services/svc/deploy/svc"; got["manifestPath"] != want {
		t.Errorf("manifestPath = %q, want %q", got["manifestPath"], want)
	}
}

func TestAppEntryOmitsAnUnknownSource(t *testing.T) {
	var body string
	for _, o := range mustAll(t, mustConfig(t, base())) {
		if o.Path == AppEntryFile {
			body = o.Body
		}
	}
	for _, unwanted := range []string{"repoURL", "manifestPath"} {
		if strings.Contains(body, unwanted) {
			t.Errorf("%s carries %q with no source:\n%s", AppEntryFile, unwanted, body)
		}
	}
}

func mustAllSrc(t *testing.T, c *config.Config, src Source) []Output {
	t.Helper()
	outs, err := All(c, src)
	if err != nil {
		t.Fatalf("All() = %v", err)
	}
	return outs
}

// A user-supplied custom resource must survive the copy byte for byte.
func TestManifestsAreCopiedAndListed(t *testing.T) {
	const db = `apiVersion: postgresql.cnpg.io/v1
kind: Cluster
metadata:
  name: pokedex-db
spec:
  instances: 2
`
	c := config.Defaults()
	c.Name = "pokedex"
	c.Team = "platform"
	c.Runtime = "go"
	c.Port = 8080
	c.Image.Repository = "ghcr.io/example/pokedex"
	c.Manifests = []string{"db.yaml"}

	outs, err := All(&c, Source{Manifests: map[string]string{"db.yaml": db}})
	if err != nil {
		t.Fatalf("All: %v", err)
	}

	var got string
	for _, o := range outs {
		if o.Path == ManifestDir+"/db.yaml" {
			got = o.Body
		}
	}
	if got != db {
		t.Errorf("db.yaml was not copied verbatim:\ngot:\n%s\nwant:\n%s", got, db)
	}

	for _, o := range outs {
		if o.Path != "kustomization.yaml" {
			continue
		}
		if !strings.Contains(o.Body, "- "+ManifestDir+"/db.yaml") {
			t.Errorf("kustomization.yaml does not list db.yaml:\n%s", o.Body)
		}
		return
	}
	t.Error("no kustomization.yaml rendered")
}

// One malformed resource can prevent Kustomize from building the service.
func TestManifestsMustBeKubernetes(t *testing.T) {
	for _, tc := range []struct{ name, body string }{
		{"no apiVersion or kind", "just: some values\nnested:\n  a: 1\n"},
		{"empty", "\n"},
		{"not yaml at all", "{{{ this is not yaml"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c := config.Defaults()
			c.Name = "pokedex"
			c.Team = "platform"
			c.Runtime = "go"
			c.Port = 8080
			c.Image.Repository = "ghcr.io/example/pokedex"
			c.Manifests = []string{"db.yaml"}

			_, err := All(&c, Source{Manifests: map[string]string{"db.yaml": tc.body}})
			if err == nil {
				t.Fatal("rendered a file that would fail the whole Argo sync")
			}
		})
	}
}

// Skipping an unread file could let Argo CD prune its resources.
func TestMissingManifestIsAnError(t *testing.T) {
	c := config.Defaults()
	c.Name = "pokedex"
	c.Team = "platform"
	c.Runtime = "go"
	c.Port = 8080
	c.Image.Repository = "ghcr.io/example/pokedex"
	c.Manifests = []string{"db.yaml"}

	if _, err := All(&c, Source{}); err == nil {
		t.Fatal("a manifest that was never read rendered as if it did not exist")
	}
}

// Init validates --overwrite against Files. Compare it with the paths All
// produces so a valid override target cannot disappear from the list.
func TestFilesNamesWhatAllRenders(t *testing.T) {
	for _, tc := range []struct {
		name string
		with func(*config.Config)
	}{
		{"plain service", func(*config.Config) {}},
		{"with ingress", func(c *config.Config) {
			c.Ingress = &config.Ingress{Hosts: []config.IngressHost{{Name: "x.example.com"}}}
		}},
		{"with manifests", func(c *config.Config) { c.Manifests = []string{"db.yaml"} }},
		{"with scaleToZero", func(c *config.Config) {
			c.Ingress = &config.Ingress{Hosts: []config.IngressHost{{Name: "x.example.com"}}}
			c.ScaleToZero = &config.ScaleToZero{IdleSeconds: 900}
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c := config.Defaults()
			c.Name = "svc"
			c.Team = "platform"
			c.Runtime = "go"
			c.Port = 8080
			c.Image.Repository = "ghcr.io/example/svc"
			tc.with(&c)

			src := Source{RepoURL: "https://github.com/example/svc", Path: "deploy"}
			if len(c.Manifests) > 0 {
				src.Manifests = map[string]string{
					"db.yaml": "apiVersion: v1\nkind: ConfigMap\nmetadata:\n  name: db\n",
				}
			}
			outs, err := All(&c, src)
			if err != nil {
				t.Fatalf("All: %v", err)
			}

			rendered := map[string]bool{}
			for _, o := range outs {
				rendered[o.Path] = true
			}
			listed := map[string]bool{}
			for _, p := range Files(&c) {
				listed[p] = true
			}

			for p := range rendered {
				if !listed[p] {
					t.Errorf("All renders %q but Files does not name it", p)
				}
			}
			for p := range listed {
				if !rendered[p] {
					t.Errorf("Files names %q but All does not render it", p)
				}
			}
		})
	}
}

func TestFilesNeedsNoSource(t *testing.T) {
	c := config.Defaults()
	c.Name = "svc"
	c.Team = "platform"
	c.Runtime = "go"
	c.Port = 8080
	c.Image.Repository = "ghcr.io/example/svc"
	c.Manifests = []string{"db.yaml"} // All would need the file contents

	got := Files(&c)
	if len(got) == 0 {
		t.Fatal("Files returned nothing")
	}
	var sawManifest, sawEntry bool
	for _, p := range got {
		if p == ManifestDir+"/db.yaml" {
			sawManifest = true
		}
		if p == AppEntryFile {
			sawEntry = true
		}
	}
	if !sawManifest {
		t.Error("Files omits a manifest named in config")
	}
	if !sawEntry {
		t.Errorf("Files omits %s", AppEntryFile)
	}
}

// A user-supplied service.yaml used to overwrite the generated Service. Its
// copy belongs in manifests/ even if both files have the same name.
func TestManifestsCannotShadowGeneratedFiles(t *testing.T) {
	const doc = "apiVersion: v1\nkind: ConfigMap\nmetadata:\n  name: x\n"
	for _, name := range []string{"service.yaml", "deployment.yaml", "kustomization.yaml"} {
		t.Run(name, func(t *testing.T) {
			c := config.Defaults()
			c.Name = "svc"
			c.Team = "platform"
			c.Runtime = "go"
			c.Port = 8080
			c.Image.Repository = "ghcr.io/example/svc"
			c.Manifests = []string{name}

			outs, err := All(&c, Source{Manifests: map[string]string{name: doc}})
			if err != nil {
				t.Fatalf("All: %v", err)
			}

			var atRoot, nested string
			for _, o := range outs {
				switch o.Path {
				case name:
					atRoot = o.Body
				case ManifestDir + "/" + name:
					nested = o.Body
				}
			}
			if nested != doc {
				t.Errorf("hand-written %s did not render under %s/", name, ManifestDir)
			}
			if atRoot == doc {
				t.Errorf("hand-written %s replaced the generated one at the deploy root", name)
			}
		})
	}
}

func TestManifestsRejectDuplicates(t *testing.T) {
	c := config.Defaults()
	c.Name = "svc"
	c.Team = "platform"
	c.Runtime = "go"
	c.Port = 8080
	c.Image.Repository = "ghcr.io/example/svc"
	c.Manifests = []string{"db.yaml", "db.yaml"}

	_, err := All(&c, Source{Manifests: map[string]string{
		"db.yaml": "apiVersion: v1\nkind: ConfigMap\nmetadata:\n  name: db\n",
	}})
	if err == nil {
		t.Fatal("a manifest listed twice was accepted")
	}
}

// A split on "\n---\n" missed separators with CRLF or trailing whitespace.
// yaml.Unmarshal then checked the first document and skipped the malformed
// second one.
func TestValidManifestSeesEveryDocument(t *testing.T) {
	const good = "apiVersion: v1\nkind: ConfigMap\nmetadata:\n  name: ok\n"
	const bad = "this is: not a manifest\n"

	for _, tc := range []struct{ name, sep string }{
		{"unix", "\n---\n"},
		{"crlf", "\r\n---\r\n"},
		{"trailing space", "\n--- \n"},
		{"comment after marker", "\n--- # note\n"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			body := good + tc.sep + bad
			if err := validManifest("db.yaml", body); err == nil {
				t.Errorf("second document went unvalidated with %q separator", tc.sep)
			}
		})
	}

	both := good + "\n---\n" + "apiVersion: v1\nkind: Secret\nmetadata:\n  name: s\n"
	if err := validManifest("db.yaml", both); err != nil {
		t.Errorf("a valid two-document manifest was rejected: %v", err)
	}
}

func TestPublicIsPerHost(t *testing.T) {
	yes := true
	c := config.Defaults()
	c.Name = "svc"
	c.Team = "platform"
	c.Runtime = "go"
	c.Port = 8080
	c.Image.Repository = "ghcr.io/example/svc"
	c.Ingress = &config.Ingress{Hosts: []config.IngressHost{
		{Name: "svc.home.example.com", TLS: true},
		{Name: "svc.example.com", TLS: true, Public: &yes},
	}}

	outs, err := All(&c, Source{})
	if err != nil {
		t.Fatalf("All: %v", err)
	}
	var body string
	for _, o := range outs {
		if o.Path == "ingress.yaml" {
			body = o.Body
		}
	}

	// Check hosts within each document. Both controller names appear in
	// the same file.
	for _, doc := range strings.Split(body, "\n---\n") {
		public := strings.Contains(doc, "ingressClassName: public")
		if public && strings.Contains(doc, "svc.home.example.com") {
			t.Error("the LAN host was routed via the public controller")
		}
		if !public && strings.Contains(doc, "host: svc.example.com") {
			t.Error("the public host was routed via the LAN controller")
		}
	}
}

// A service with one public host still needs the -public suffix.
func TestPublicIngressIsAlwaysNamedPublic(t *testing.T) {
	c := config.Defaults()
	c.Name = "svc"
	c.Team = "platform"
	c.Runtime = "go"
	c.Port = 8080
	c.Image.Repository = "ghcr.io/example/svc"
	c.Ingress = &config.Ingress{
		Hosts:  []config.IngressHost{{Name: "svc.example.com", TLS: true}},
		Public: true,
	}

	outs, err := All(&c, Source{})
	if err != nil {
		t.Fatalf("All: %v", err)
	}
	for _, o := range outs {
		if o.Path != "ingress.yaml" {
			continue
		}
		if !strings.Contains(o.Body, "name: svc-public") {
			t.Errorf("a public Ingress is not named -public, so it reads as internal:\n%s", o.Body)
		}
	}
}

// Sharing a Secret across host sets can make cert-manager overwrite one
// certificate while issuing the other.
func TestEachIngressGetsItsOwnTLSSecret(t *testing.T) {
	yes := true
	c := config.Defaults()
	c.Name = "svc"
	c.Team = "platform"
	c.Runtime = "go"
	c.Port = 8080
	c.Image.Repository = "ghcr.io/example/svc"
	c.Ingress = &config.Ingress{Hosts: []config.IngressHost{
		{Name: "svc.home.example.com", TLS: true},
		{Name: "svc.example.com", TLS: true, Public: &yes},
	}}

	outs, err := All(&c, Source{})
	if err != nil {
		t.Fatalf("All: %v", err)
	}
	var body string
	for _, o := range outs {
		if o.Path == "ingress.yaml" {
			body = o.Body
		}
	}

	seen := map[string]bool{}
	for _, line := range strings.Split(body, "\n") {
		_, secret, ok := strings.Cut(strings.TrimSpace(line), "secretName: ")
		if !ok {
			continue
		}
		if seen[secret] {
			t.Errorf("two Ingresses share the TLS secret %q; cert-manager would fight over it", secret)
		}
		seen[secret] = true
	}
	if len(seen) != 2 {
		t.Errorf("expected two TLS secrets, got %d: %v", len(seen), seen)
	}
}

// Check the parsed pod template. A previous indentation error left the scrape
// keys beside metadata, where a text search found them but Alloy could not.
func TestScrapeAnnotationsLandOnThePodTemplate(t *testing.T) {
	for _, tc := range []struct {
		kind string
		file string
	}{
		{config.KindService, "deployment.yaml"},
		{config.KindCronJob, "cronjob.yaml"},
	} {
		t.Run(tc.kind, func(t *testing.T) {
			c := base()
			c.Kind = tc.kind
			c.Metrics = true
			c.Port = 3000
			if tc.kind == config.KindCronJob {
				c.Schedule = "*/5 * * * *"
			}

			var body string
			for _, o := range mustAll(t, mustConfig(t, c)) {
				if o.Path == tc.file {
					body = o.Body
				}
			}
			if body == "" {
				t.Fatalf("no %s rendered", tc.file)
			}

			var doc map[string]any
			if err := yaml.Unmarshal([]byte(body), &doc); err != nil {
				t.Fatalf("parsing %s: %v", tc.file, err)
			}
			tmpl := podTemplate(t, doc, tc.kind)
			meta, _ := tmpl["metadata"].(map[string]any)
			ann, _ := meta["annotations"].(map[string]any)
			if got := ann["k8s.grafana.com/scrape"]; got != "true" {
				t.Errorf("pod template metadata.annotations = %v, want the scrape annotations\n%s", ann, body)
			}
			if got := ann["k8s.grafana.com/metrics.portNumber"]; got != "3000" {
				t.Errorf("metrics.portNumber = %v, want \"3000\"", got)
			}
		})
	}
}

// With a digest pin, the node can reuse a cached image without contacting the
// registry.
func TestContainersPullOnlyWhenTheImageIsMissing(t *testing.T) {
	for _, tc := range []struct {
		kind string
		file string
	}{
		{config.KindService, "deployment.yaml"},
		{config.KindCronJob, "cronjob.yaml"},
	} {
		t.Run(tc.kind, func(t *testing.T) {
			c := base()
			c.Kind = tc.kind
			if tc.kind == config.KindCronJob {
				c.Schedule = "*/5 * * * *"
			}

			body := findOutput(t, mustConfig(t, c), tc.file)
			var doc map[string]any
			if err := yaml.Unmarshal([]byte(body), &doc); err != nil {
				t.Fatalf("parsing %s: %v", tc.file, err)
			}
			spec, _ := podTemplate(t, doc, tc.kind)["spec"].(map[string]any)
			containers, _ := spec["containers"].([]any)
			if len(containers) == 0 {
				t.Fatalf("no containers in %s:\n%s", tc.file, body)
			}
			for _, raw := range containers {
				ctr, _ := raw.(map[string]any)
				if got := ctr["imagePullPolicy"]; got != "IfNotPresent" {
					t.Errorf("container %v imagePullPolicy = %v, want IfNotPresent\n%s", ctr["name"], got, body)
				}
			}
		})
	}
}

// podTemplate finds the pod template in a Deployment or CronJob.
func podTemplate(t *testing.T, doc map[string]any, kind string) map[string]any {
	t.Helper()
	spec, _ := doc["spec"].(map[string]any)
	if kind == config.KindCronJob {
		jt, _ := spec["jobTemplate"].(map[string]any)
		spec, _ = jt["spec"].(map[string]any)
	}
	tmpl, ok := spec["template"].(map[string]any)
	if !ok {
		t.Fatalf("no pod template in %v", doc)
	}
	return tmpl
}

// Loki and the Grafana dashboards use the app and team labels on the pod.
func TestCronJobPodsCarryAppAndTeamLabels(t *testing.T) {
	c := base()
	c.Kind = config.KindCronJob
	c.Schedule = "*/5 * * * *"

	var body string
	for _, o := range mustAll(t, mustConfig(t, c)) {
		if o.Path == "cronjob.yaml" {
			body = o.Body
		}
	}
	var doc map[string]any
	if err := yaml.Unmarshal([]byte(body), &doc); err != nil {
		t.Fatalf("parsing cronjob.yaml: %v", err)
	}
	meta, _ := podTemplate(t, doc, config.KindCronJob)["metadata"].(map[string]any)
	labels, _ := meta["labels"].(map[string]any)
	if labels["app"] != c.Name || labels["team"] != c.Team {
		t.Errorf("pod labels = %v, want app=%s team=%s\n%s", labels, c.Name, c.Team, body)
	}
}

func TestCronJobGetsNoPortEnvVar(t *testing.T) {
	c := base()
	c.Kind = config.KindCronJob
	c.Schedule = "*/5 * * * *"
	c.Port = 0

	var body string
	for _, o := range mustAll(t, mustConfig(t, c)) {
		if o.Path == "cronjob.yaml" {
			body = o.Body
		}
	}
	if strings.Contains(body, "PORT") {
		t.Errorf("a cronjob was given a PORT:\n%s", body)
	}

	// A bare env key would decode as null.
	var doc map[string]any
	if err := yaml.Unmarshal([]byte(body), &doc); err != nil {
		t.Fatalf("parsing cronjob.yaml: %v", err)
	}
	spec, _ := podTemplate(t, doc, config.KindCronJob)["spec"].(map[string]any)
	containers, _ := spec["containers"].([]any)
	if len(containers) == 0 {
		t.Fatal("no containers")
	}
	ctr, _ := containers[0].(map[string]any)
	if v, present := ctr["env"]; present && v == nil {
		t.Error("env: is present but null; omit the key when there is nothing in it")
	}
}

func TestCronJobKeepsItsOwnEnvVars(t *testing.T) {
	c := base()
	c.Kind = config.KindCronJob
	c.Schedule = "*/5 * * * *"
	c.Port = 0
	c.Env = map[string]config.EnvValue{"LOG_LEVEL": config.EnvLiteral("debug")}

	var body string
	for _, o := range mustAll(t, mustConfig(t, c)) {
		if o.Path == "cronjob.yaml" {
			body = o.Body
		}
	}
	if !strings.Contains(body, "name: LOG_LEVEL") {
		t.Errorf("a cronjob lost its env vars:\n%s", body)
	}
}

func TestMinVersionReachesThePodAsAnEnvVar(t *testing.T) {
	c := base()
	c.MinVersion = "v0.3.0"

	var body string
	for _, o := range mustAll(t, mustConfig(t, c)) {
		if o.Path == "deployment.yaml" {
			body = o.Body
		}
	}
	if !strings.Contains(body, "name: MIN_VERSION") || !strings.Contains(body, `value: "v0.3.0"`) {
		t.Errorf("MIN_VERSION did not reach the manifest:\n%s", body)
	}
}

// An omitted minimum and the explicit default both leave MIN_VERSION unset.
func TestAnInertFloorIsNotWrittenToTheManifest(t *testing.T) {
	for _, v := range []string{"", config.DefaultMinVersion} {
		c := base()
		c.MinVersion = v

		var body string
		for _, o := range mustAll(t, mustConfig(t, c)) {
			if o.Path == "deployment.yaml" {
				body = o.Body
			}
		}
		if strings.Contains(body, "MIN_VERSION") {
			t.Errorf("minVersion %q was written to the manifest:\n%s", v, body)
		}
	}
}

// A public host can have a limit while the LAN host stays unrestricted.
func TestRateLimitAppliesToTheHostThatAsksForIt(t *testing.T) {
	yes := true
	c := base()
	c.Ingress = &config.Ingress{Hosts: []config.IngressHost{
		{Name: "svc.home.example.com", TLS: true},
		{Name: "svc.example.com", TLS: true, Public: &yes, RateLimitRPS: 20},
	}}

	var doc string
	for _, o := range mustAll(t, mustConfig(t, c)) {
		if o.Path == "ingress.yaml" {
			doc = o.Body
		}
	}
	if doc == "" {
		t.Fatal("no ingress.yaml")
	}

	parts := strings.Split(doc, "\n---\n")
	if len(parts) != 2 {
		t.Fatalf("expected a LAN and a public Ingress, got %d documents:\n%s", len(parts), doc)
	}
	for _, p := range parts {
		limited := strings.Contains(p, "limit-rps")
		public := strings.Contains(p, "ingressClassName: public")
		switch {
		case public && !limited:
			t.Error("the public host asked for a limit and did not get one")
		case !public && limited:
			t.Error("the LAN host was throttled; polling from the house is not abuse")
		}
	}
	if !strings.Contains(doc, `nginx.ingress.kubernetes.io/limit-rps: "20"`) {
		t.Errorf("limit not rendered as nginx expects:\n%s", doc)
	}
}

// The limit applies to the whole Ingress, so different rates require separate
// documents.
func TestHostsWithDifferentLimitsGetSeparateIngresses(t *testing.T) {
	yes := true
	c := base()
	c.Ingress = &config.Ingress{Hosts: []config.IngressHost{
		{Name: "a.example.com", TLS: true, Public: &yes, RateLimitRPS: 5},
		{Name: "b.example.com", TLS: true, Public: &yes, RateLimitRPS: 50},
	}}

	var doc string
	for _, o := range mustAll(t, mustConfig(t, c)) {
		if o.Path == "ingress.yaml" {
			doc = o.Body
		}
	}
	if n := strings.Count(doc, "kind: Ingress"); n != 2 {
		t.Errorf("two limits need two Ingresses, got %d:\n%s", n, doc)
	}
	for _, want := range []string{`limit-rps: "5"`, `limit-rps: "50"`} {
		if !strings.Contains(doc, want) {
			t.Errorf("lost %s:\n%s", want, doc)
		}
	}

	// Counting documents missed a collision when both Ingresses used the
	// name svc-public.
	seen := map[string]bool{}
	for _, m := range regexp.MustCompile(`(?m)^  name: (.+)$`).FindAllStringSubmatch(doc, -1) {
		n := strings.TrimSpace(m[1])
		if seen[n] {
			t.Errorf("two Ingresses both named %q; only one would survive apply:\n%s", n, doc)
		}
		seen[n] = true
	}
	// The TLS Secrets need distinct names too.
	certs := map[string]bool{}
	for _, m := range regexp.MustCompile(`secretName: (\S+)`).FindAllStringSubmatch(doc, -1) {
		if certs[m[1]] {
			t.Errorf("two Ingresses share secretName %q; cert-manager would fight itself", m[1])
		}
		certs[m[1]] = true
	}
}

func TestNoRateLimitRendersNoAnnotation(t *testing.T) {
	c := base()
	c.Ingress = &config.Ingress{Hosts: config.IngressHosts("h.example.com")}
	for _, o := range mustAll(t, mustConfig(t, c)) {
		if o.Path == "ingress.yaml" && strings.Contains(o.Body, "limit-rps") {
			t.Errorf("throttled a host that did not ask:\n%s", o.Body)
		}
	}
}
