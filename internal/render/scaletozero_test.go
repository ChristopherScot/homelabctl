package render

import (
	"errors"
	"io"
	"reflect"
	"strings"
	"testing"

	"github.com/ChristopherScot/homelabctl/internal/config"
	"gopkg.in/yaml.v3"
)

// sleepy is a service with a LAN host and a public one, which render as
// two Ingresses - both of which must reach the interceptor.
func sleepy() *config.Config {
	c := base()
	c.Runtime = "node-service"
	public := true
	c.Ingress = &config.Ingress{Hosts: []config.IngressHost{
		{Name: "svc.home.example.com", TLS: true},
		{Name: "svc.example.com", TLS: true, Public: &public},
	}}
	c.ScaleToZero = &config.ScaleToZero{}
	return c
}

// decodeAll decodes every document in a rendered file.
func decodeAll(t *testing.T, body string) []map[string]any {
	t.Helper()
	var out []map[string]any
	dec := yaml.NewDecoder(strings.NewReader(body))
	for {
		var d map[string]any
		err := dec.Decode(&d)
		if errors.Is(err, io.EOF) {
			return out
		}
		if err != nil {
			t.Fatalf("rendered YAML does not parse: %v\n%s", err, body)
		}
		if d != nil {
			out = append(out, d)
		}
	}
}

// objects is every rendered Kubernetes object of one kind.
func objects(t *testing.T, outs []Output, kind string) []map[string]any {
	t.Helper()
	var found []map[string]any
	for _, o := range outs {
		if o.Path == AppEntryFile {
			continue
		}
		for _, d := range decodeAll(t, o.Body) {
			if d["kind"] == kind {
				found = append(found, d)
			}
		}
	}
	return found
}

func only(t *testing.T, outs []Output, kind string) map[string]any {
	t.Helper()
	found := objects(t, outs, kind)
	if len(found) != 1 {
		t.Fatalf("want one %s, rendered %d", kind, len(found))
	}
	return found[0]
}

// dig walks nested maps and lists: a string key indexes a map, an int a
// list.
func dig(t *testing.T, v any, path ...any) any {
	t.Helper()
	for _, p := range path {
		switch k := p.(type) {
		case string:
			m, ok := v.(map[string]any)
			if !ok {
				t.Fatalf("at %q: not a map: %#v", k, v)
			}
			v = m[k]
		case int:
			l, ok := v.([]any)
			if !ok || k >= len(l) {
				t.Fatalf("at [%d]: not a list that long: %#v", k, v)
			}
			v = l[k]
		}
	}
	return v
}

func file(outs []Output, path string) (string, bool) {
	for _, o := range outs {
		if o.Path == path {
			return o.Body, true
		}
	}
	return "", false
}

// A replica count in the Deployment is one Argo re-applies on every
// sync, so KEDA's zero would never hold. The ceiling is still replicas.
func TestScaleToZeroLeavesTheReplicaCountToKEDA(t *testing.T) {
	c := sleepy()
	c.Replicas = 2
	outs := mustAll(t, mustConfig(t, c))

	spec := dig(t, only(t, outs, "Deployment"), "spec").(map[string]any)
	if r, ok := spec["replicas"]; ok {
		t.Errorf("Deployment still states replicas: %v, which Argo would restore over KEDA's 0", r)
	}

	so := only(t, outs, "ScaledObject")
	for _, tc := range []struct {
		path []any
		want any
	}{
		{[]any{"spec", "scaleTargetRef", "kind"}, "Deployment"},
		{[]any{"spec", "scaleTargetRef", "name"}, "svc"},
		{[]any{"spec", "minReplicaCount"}, 0},
		{[]any{"spec", "maxReplicaCount"}, 2},
		{[]any{"spec", "cooldownPeriod"}, config.DefaultIdleSeconds},
		{[]any{"spec", "triggers", 0, "type"}, "external-push"},
		{[]any{"spec", "triggers", 0, "metadata", "interceptorRoute"}, "svc"},
		{[]any{"spec", "triggers", 0, "metadata", "scalerAddress"}, "keda-add-ons-http-external-scaler.keda:9090"},
	} {
		if got := dig(t, so, tc.path...); got != tc.want {
			t.Errorf("ScaledObject %v = %v, want %v", tc.path, got, tc.want)
		}
	}

	k, _ := file(outs, "kustomization.yaml")
	if !strings.Contains(k, "  - "+ScaleToZeroFile+"\n") {
		t.Errorf("kustomization.yaml does not list %s, so Argo never applies it:\n%s", ScaleToZeroFile, k)
	}
}

// Every host must reach the interceptor and be routed by it. A host that
// skipped it would never wake the app; one the InterceptorRoute did not
// list would reach the interceptor and still not wake it.
func TestScaleToZeroRoutesEveryHostThroughTheInterceptor(t *testing.T) {
	outs := mustAll(t, mustConfig(t, sleepy()))

	ingresses := objects(t, outs, "Ingress")
	if len(ingresses) != 2 {
		t.Fatalf("want the LAN and public Ingresses, got %d", len(ingresses))
	}
	for _, ing := range ingresses {
		backend := dig(t, ing, "spec", "rules", 0, "http", "paths", 0, "backend", "service")
		if name := dig(t, backend, "name"); name != "svc-keda-interceptor" {
			t.Errorf("Ingress %v routes to %v, not the interceptor", dig(t, ing, "metadata", "name"), name)
		}
		if port := dig(t, backend, "port", "number"); port != 8080 {
			t.Errorf("Ingress %v routes to port %v, not the interceptor's 8080", dig(t, ing, "metadata", "name"), port)
		}
	}

	var alias map[string]any
	for _, s := range objects(t, outs, "Service") {
		if dig(t, s, "metadata", "name") == "svc-keda-interceptor" {
			alias = s
		}
	}
	if alias == nil {
		t.Fatal("no svc-keda-interceptor Service for the Ingresses to name")
	}
	if got := dig(t, alias, "spec", "externalName"); got != "keda-add-ons-http-interceptor-proxy.keda.svc.cluster.local" {
		t.Errorf("the alias points at %v", got)
	}

	ir := only(t, outs, "InterceptorRoute")
	hosts := dig(t, ir, "spec", "rules", 0, "hosts")
	if want := []any{"svc.home.example.com", "svc.example.com"}; !reflect.DeepEqual(hosts, want) {
		t.Errorf("InterceptorRoute hosts = %v, want every Ingress host %v", hosts, want)
	}
	if got := dig(t, ir, "spec", "target"); !reflect.DeepEqual(got, map[string]any{"service": "svc", "port": 80}) {
		t.Errorf("InterceptorRoute target = %v, want the app's own Service on 80", got)
	}
}

// Without the option, nothing about the service changes.
func TestWithoutScaleToZeroTheServiceIsAlwaysOn(t *testing.T) {
	c := sleepy()
	c.ScaleToZero = nil
	outs := mustAll(t, mustConfig(t, c))

	if got := dig(t, only(t, outs, "Deployment"), "spec", "replicas"); got != 1 {
		t.Errorf("Deployment replicas = %v, want 1", got)
	}
	for _, ing := range objects(t, outs, "Ingress") {
		if got := dig(t, ing, "spec", "rules", 0, "http", "paths", 0, "backend", "service", "name"); got != "svc" {
			t.Errorf("Ingress routes to %v, not the app", got)
		}
	}
	if _, ok := file(outs, ScaleToZeroFile); ok {
		t.Errorf("%s rendered for a service that did not ask to sleep", ScaleToZeroFile)
	}
}

// The page reaches the browser exactly as written, whatever shape its
// whitespace takes.
func TestWakingPageIsServedVerbatim(t *testing.T) {
	for _, tc := range []struct{ name, page string }{
		{"ordinary", "<!doctype html>\n<html>\n  <body>waking</body>\n</html>\n"},
		{"no final newline", "<p>waking</p>"},
		{"indented first line", "  <p>waking</p>\n"},
		{"several final newlines", "<p>waking</p>\n\n\n"},
		{"trailing spaces", "<p>waking</p>   \n<p>soon</p>\n"},
		{"a line of only spaces", "<p>waking</p>\n   \n<p>soon</p>\n"},
		{"a tab", "<pre>\twaking</pre>\n"},
		{"a tab first", "\t<p>waking</p>\n"},
		{"a line separator first", "\u2028<p>waking</p>\n"},
		{"a paragraph separator first", "\u2029<p>waking</p>\n"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c := sleepy()
			c.ScaleToZero.WakingPage = "waking.html"
			outs := mustAllSrc(t, mustConfig(t, c), Source{WakingPage: tc.page})

			cm := only(t, outs, "ConfigMap")
			if got := dig(t, cm, "data", "index.html"); got != tc.page {
				t.Errorf("served page = %q, want %q", got, tc.page)
			}
			if got := dig(t, cm, "metadata", "labels", "http.keda.sh/response-body"); got != "true" {
				t.Errorf("response-body label = %v; the interceptor will not serve the page without it", got)
			}

			resp := dig(t, only(t, outs, "InterceptorRoute"), "spec", "coldStart", "placeholder", "response")
			if got := dig(t, resp, "bodyFromConfigMap"); !reflect.DeepEqual(got, map[string]any{"name": "svc-waking-page", "key": "index.html"}) {
				t.Errorf("placeholder body = %v, not the waking page", got)
			}
			if got := dig(t, resp, "headers", "Refresh"); got != "5" {
				t.Errorf("Refresh header = %v; the browser would not retry on its own", got)
			}
		})
	}
}

// No page, no placeholder: the interceptor holds the request instead.
func TestNoWakingPageRendersNoPlaceholder(t *testing.T) {
	outs := mustAll(t, mustConfig(t, sleepy()))
	if cms := objects(t, outs, "ConfigMap"); len(cms) != 0 {
		t.Errorf("rendered a waking page nobody wrote: %v", cms)
	}
	if spec := dig(t, only(t, outs, "InterceptorRoute"), "spec").(map[string]any); spec["coldStart"] != nil {
		t.Errorf("coldStart rendered with no page to serve: %v", spec["coldStart"])
	}
}

func TestAWakingPageThatWasNotReadIsAnError(t *testing.T) {
	c := sleepy()
	c.ScaleToZero.WakingPage = "waking.html"
	if _, err := All(mustConfig(t, c), Source{}); err == nil {
		t.Error("rendered without the page the config names, dropping the placeholder")
	}
}

// Patches and overrides adjust generated files, and scale-to-zero has
// invariants they could silently break: the interceptor alias must stay
// an ExternalName Service, nothing may pin the replica count KEDA owns,
// and every Ingress backend must stay the interceptor. scale-to-zero.yaml
// takes no patches or override at all; a patch or override elsewhere that
// breaks an invariant is refused.
func TestPatchesAndOverridesCannotUndoScaleToZero(t *testing.T) {
	// With a waking page, so a ConfigMap exists only in scale-to-zero.yaml.
	sleepyWithPage := func() *config.Config {
		c := sleepy()
		c.ScaleToZero.WakingPage = "waking.html"
		return c
	}
	src := Source{WakingPage: "<p>waking up</p>\n"}
	plain, err := All(mustConfig(t, sleepyWithPage()), src)
	if err != nil {
		t.Fatal(err)
	}
	deployment, _ := file(plain, "deployment.yaml")
	ingress, _ := file(plain, "ingress.yaml")
	kustomization, _ := file(plain, "kustomization.yaml")
	pinned := strings.Replace(deployment, "spec:\n", "spec:\n  replicas: 3\n", 1)
	direct := strings.ReplaceAll(strings.ReplaceAll(ingress,
		"name: "+interceptorAlias(sleepy()), "name: svc"), "number: 8080", "number: 80")

	for _, tc := range []struct {
		name      string
		patches   map[string]string
		overrides map[string]string
		refusal   string // empty: renders
		appType   string // set: the app's Service must end up this spec.type
	}{
		{name: "a Service patch reaches the app's Service only",
			patches: map[string]string{"Service": "spec:\n  type: NodePort\n"},
			appType: "NodePort"},
		{name: "an Ingress patch that keeps the backend",
			patches: map[string]string{"Ingress": "metadata:\n  annotations:\n    example.com/x: \"y\"\n"}},
		{name: "an override of deployment.yaml that leaves replicas to KEDA",
			overrides: map[string]string{"deployment.yaml": deployment}},
		{name: "a ConfigMap patch, which only scale-to-zero.yaml could take",
			patches: map[string]string{"ConfigMap": "metadata:\n  labels:\n    x: y\n"},
			refusal: "patches.ConfigMap"},
		{name: "a ScaledObject patch",
			patches: map[string]string{"ScaledObject": "spec:\n  minReplicaCount: 1\n"},
			refusal: "patches.ScaledObject"},
		{name: "an override of scale-to-zero.yaml",
			overrides: map[string]string{ScaleToZeroFile: "apiVersion: v1\nkind: Service\n"},
			refusal:   "overrides." + ScaleToZeroFile},
		{name: "a Deployment patch that pins replicas",
			patches: map[string]string{"Deployment": "spec:\n  replicas: 2\n"},
			refusal: "replicas"},
		{name: "an override of deployment.yaml that pins replicas",
			overrides: map[string]string{"deployment.yaml": pinned},
			refusal:   "replicas"},
		{name: "an Ingress patch that adds a default backend past the interceptor",
			patches: map[string]string{"Ingress": "spec:\n  defaultBackend:\n    service:\n      name: svc\n      port:\n        number: 80\n"},
			refusal: "the default backend"},
		{name: "an override of ingress.yaml that skips the interceptor",
			overrides: map[string]string{"ingress.yaml": direct},
			refusal:   "svc.home.example.com"},
		{name: "a Kustomization patch that pins replicas",
			patches: map[string]string{"Kustomization": "replicas:\n- name: svc\n  count: 2\n"},
			refusal: "patches.Kustomization"},
		{name: "an override of kustomization.yaml",
			overrides: map[string]string{"kustomization.yaml": kustomization},
			refusal:   "overrides.kustomization.yaml"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c := sleepyWithPage()
			c.Patches, c.Overrides = tc.patches, tc.overrides
			outs, err := All(mustConfig(t, c), src)
			if tc.refusal != "" {
				if err == nil {
					t.Fatal("rendered it; scale-to-zero would silently break")
				}
				if !strings.Contains(err.Error(), tc.refusal) {
					t.Errorf("error does not say what to change (%q): %v", tc.refusal, err)
				}
				return
			}
			if err != nil {
				t.Fatalf("refused a harmless adjustment: %v", err)
			}
			for _, svc := range objects(t, outs, "Service") {
				name, typ := dig(t, svc, "metadata", "name"), dig(t, svc, "spec", "type")
				if name == interceptorAlias(c) && typ != "ExternalName" {
					t.Errorf("a patch reached the interceptor alias: %v", svc)
				}
				if name == c.Name && tc.appType != "" && typ != tc.appType {
					t.Errorf("the patch did not reach the app's Service: spec.type = %v, want %s", typ, tc.appType)
				}
			}
		})
	}
}

// Two sleeping services can share a namespace. Each owns its own alias,
// so neither Argo Application can prune the other's route to the
// interceptor.
func TestEachServiceOwnsItsInterceptorAlias(t *testing.T) {
	alias := func(name string) (string, string) {
		c := sleepy()
		c.Name, c.Namespace = name, "shared"
		outs := mustAll(t, mustConfig(t, c))
		var svc string
		for _, s := range objects(t, outs, "Service") {
			if dig(t, s, "spec", "type") == "ExternalName" {
				svc = dig(t, s, "metadata", "name").(string)
			}
		}
		ing := objects(t, outs, "Ingress")[0]
		return svc, dig(t, ing, "spec", "rules", 0, "http", "paths", 0, "backend", "service", "name").(string)
	}
	a, aRoute := alias("first")
	b, bRoute := alias("second")
	if a == b {
		t.Errorf("both services in one namespace render the alias %q", a)
	}
	if aRoute != a || bRoute != b {
		t.Errorf("an Ingress does not route to its own service's alias: %s->%s, %s->%s", aRoute, a, bRoute, b)
	}
}

func TestAFailedPatchIsReportedAsItself(t *testing.T) {
	// A failed patch stops the render partway, so the scale-to-zero check
	// would see files missing and blame them instead.
	for _, kind := range []string{"Service", "Deployment"} {
		t.Run(kind, func(t *testing.T) {
			c := sleepy()
			c.Patches = map[string]string{kind: "spec: [\n"}
			_, err := All(mustConfig(t, c), Source{})
			if err == nil || !strings.Contains(err.Error(), "parse patch for kind "+kind) {
				t.Fatalf("want the patch's own parse error, got: %v", err)
			}
		})
	}
}

func TestTheWakingPageMustBeUTF8(t *testing.T) {
	// Checked where it is encoded: yaml.v3 writes bytes that are not
	// UTF-8 as !!binary, and the page would be served as base64.
	c := sleepy()
	c.ScaleToZero.WakingPage = "waking.html"
	_, err := All(mustConfig(t, c), Source{WakingPage: "caf\xe9\n"})
	if err == nil || !strings.Contains(err.Error(), "waking.html is not UTF-8") {
		t.Fatalf("want a refusal naming the page, got: %v", err)
	}
}

func TestTheScaleToZeroCheckNamesAFileThatDoesNotParse(t *testing.T) {
	c := sleepy()
	c.Overrides = map[string]string{"service.yaml": "metadata: [\n"}
	_, err := All(mustConfig(t, c), Source{})
	if err == nil || !strings.Contains(err.Error(), "service.yaml") {
		t.Fatalf("want an error naming service.yaml, got: %v", err)
	}
}
