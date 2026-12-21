package main

import (
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"
)

// A scale-to-zero front end as a service directory holds it: config.yaml,
// the waking page beside it, and its own NetworkPolicy.
const sleepyConfig = `name: web
team: t
runtime: node-service
spec: false
image:
  repository: ghcr.io/o/web
port: 3000
ingress:
  hosts:
    - web.home.example.com
    - name: web.example.com
      tls: true
      public: true
scaleToZero:
  wakingPage: waking-page.html
manifests:
  - networkpolicy.yaml
`

const sleepyPage = "<!doctype html>\n<title>web</title>\n<p>waking up</p>\n"

const policyAdmitting = `apiVersion: networking.k8s.io/v1
kind: NetworkPolicy
metadata:
  name: web
spec:
  podSelector:
    matchLabels:
      app: web
  policyTypes: [Ingress]
  ingress:
    - from:
        - namespaceSelector:
            matchLabels:
              kubernetes.io/metadata.name: ingress-nginx
        - namespaceSelector:
            matchLabels:
              kubernetes.io/metadata.name: keda
      ports:
        - protocol: TCP
          port: 3000
`

// sleepyService writes the service directory and moves into it, with no
// kubeconfig, so render's preflight cannot reach a real cluster.
func sleepyService(t *testing.T, policy string) string {
	t.Helper()
	dir := t.TempDir()
	for name, body := range map[string]string{
		"config.yaml":        sleepyConfig,
		"waking-page.html":   sleepyPage,
		"networkpolicy.yaml": policy,
	} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("KUBECONFIG", filepath.Join(dir, "no-kubeconfig"))
	t.Chdir(dir)
	return dir
}

func renderedDocs(t *testing.T, path string) []map[string]any {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var docs []map[string]any
	dec := yaml.NewDecoder(strings.NewReader(string(b)))
	for {
		var d map[string]any
		err := dec.Decode(&d)
		if errors.Is(err, io.EOF) {
			return docs
		}
		if err != nil {
			// Stopping here instead would leave the checks below looking
			// at nothing, and "no replicas" would pass by default.
			t.Fatalf("%s does not parse: %v", path, err)
		}
		if d != nil {
			docs = append(docs, d)
		}
	}
}

func get(v any, path ...string) any {
	for _, k := range path {
		m, _ := v.(map[string]any)
		v = m[k]
	}
	return v
}

// `homelabctl render` produces what a scale-to-zero service runs on, so
// rendering again keeps it asleep-capable instead of reverting it to an
// always-on Deployment routed straight from nginx.
func TestRenderKeepsAScaleToZeroServiceAsleepCapable(t *testing.T) {
	dir := sleepyService(t, policyAdmitting)
	if err := runRender(renderOpts{cfgPath: "config.yaml"}); err != nil {
		t.Fatalf("render: %v", err)
	}
	deploy := filepath.Join(dir, "deploy", "web")

	for _, d := range renderedDocs(t, filepath.Join(deploy, "deployment.yaml")) {
		if r := get(d, "spec", "replicas"); r != nil {
			t.Errorf("Deployment states replicas: %v, which Argo would restore over KEDA's 0", r)
		}
	}

	ingresses := renderedDocs(t, filepath.Join(deploy, "ingress.yaml"))
	if len(ingresses) != 2 {
		t.Fatalf("want the LAN and public Ingresses, got %d", len(ingresses))
	}
	for _, ing := range ingresses {
		rules, _ := get(ing, "spec", "rules").([]any)
		for _, r := range rules {
			paths, _ := get(r, "http", "paths").([]any)
			for _, p := range paths {
				if name := get(p, "backend", "service", "name"); name != "web-keda-interceptor" {
					t.Errorf("Ingress %v routes to %v, which cannot wake the app", get(ing, "metadata", "name"), name)
				}
			}
		}
	}

	k, err := os.ReadFile(filepath.Join(deploy, "kustomization.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(k), "  - scale-to-zero.yaml\n") {
		t.Errorf("kustomization.yaml does not list scale-to-zero.yaml:\n%s", k)
	}

	kinds := map[string]map[string]any{}
	for _, d := range renderedDocs(t, filepath.Join(deploy, "scale-to-zero.yaml")) {
		kinds[get(d, "kind").(string)] = d
	}
	for _, kind := range []string{"Service", "ConfigMap", "InterceptorRoute", "ScaledObject"} {
		if kinds[kind] == nil {
			t.Errorf("scale-to-zero.yaml has no %s", kind)
		}
	}
	if got := get(kinds["ConfigMap"], "data", "index.html"); got != sleepyPage {
		t.Errorf("waking page served as %q, want the file's %q", got, sleepyPage)
	}
	if got := get(kinds["InterceptorRoute"], "spec", "rules"); got == nil {
		t.Error("InterceptorRoute has no rules, so no host wakes the app")
	}
}

// The same command refuses to write manifests whose own NetworkPolicy
// would refuse every woken request.
func TestRenderRefusesAPolicyThatShutsOutTheInterceptor(t *testing.T) {
	nginxOnly := strings.Replace(policyAdmitting, `        - namespaceSelector:
            matchLabels:
              kubernetes.io/metadata.name: keda
`, "", 1)
	dir := sleepyService(t, nginxOnly)
	err := runRender(renderOpts{cfgPath: "config.yaml"})
	if err == nil || !strings.Contains(err.Error(), "keda") {
		t.Fatalf("render = %v, want a refusal naming the keda namespace", err)
	}
	if _, statErr := os.Stat(filepath.Join(dir, "deploy", "web", "ingress.yaml")); statErr == nil {
		t.Error("render wrote manifests anyway")
	}
}

// A ConfigMap's data holds UTF-8 text. A page in another encoding would
// be written as !!binary and no longer served as the file it is, so
// render refuses it and says why.
func TestRenderRefusesAWakingPageThatIsNotUTF8(t *testing.T) {
	dir := sleepyService(t, policyAdmitting)
	latin1 := []byte("<p>Pok\xe9dex wakes up</p>\n")
	if err := os.WriteFile(filepath.Join(dir, "waking-page.html"), latin1, 0o644); err != nil {
		t.Fatal(err)
	}
	err := runRender(renderOpts{cfgPath: "config.yaml"})
	if err == nil || !strings.Contains(err.Error(), "UTF-8") {
		t.Fatalf("render = %v, want a refusal saying the page is not UTF-8", err)
	}
}
