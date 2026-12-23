package render

import (
	"errors"
	"fmt"
	"io"
	"slices"
	"strings"

	"gopkg.in/yaml.v3"

	"github.com/ChristopherScot/homelabctl/internal/config"
)

// ScaleToZeroFile holds everything config.ScaleToZero adds besides the
// changes to the Deployment and the Ingress.
const ScaleToZeroFile = "scale-to-zero.yaml"

// The cluster's KEDA HTTP add-on, as this service reaches it. One
// namespace, so the addresses below and the NetworkPolicy check cannot
// disagree about where the interceptor lives.
//
// These are the names the homelab repo's install gives the add-on
// (app-of-apps/apps/keda.yaml: the keda-add-ons-http chart into the keda
// namespace). Installing it elsewhere, or a chart that renames its
// Services, means changing them here.
const (
	kedaNamespace = "keda"

	interceptorPort  = 8080
	interceptorProxy = "keda-add-ons-http-interceptor-proxy." + kedaNamespace + ".svc.cluster.local"
	externalScaler   = "keda-add-ons-http-external-scaler." + kedaNamespace + ":9090"
)

// backendComment says why an Ingress does not point at the service it
// serves, in the manifest, where the question is asked.
func backendComment(c *config.Config) string {
	if c.ScaleToZero == nil {
		return ""
	}
	return "                # The KEDA HTTP interceptor, which wakes this service; see\n" +
		"                # " + ScaleToZeroFile + ". The app's own Service is behind it.\n"
}

// scaleToZero renders the objects that let the service sleep: the alias
// the Ingress routes to, the waking page, the InterceptorRoute that wakes
// the Deployment, and the ScaledObject that puts it back to sleep.
func scaleToZero(c *config.Config, wakingPage string) string {
	s := c.ScaleToZero
	var b strings.Builder
	fmt.Fprintf(&b, `# Scale-to-zero through the cluster's KEDA HTTP add-on, from scaleToZero
# in config.yaml. The Ingress routes to the interceptor alias below; the
# InterceptorRoute wakes the Deployment on a request, and the ScaledObject
# scales it back to zero once it has seen none for cooldownPeriod seconds.
apiVersion: v1
kind: Service
metadata:
  name: %s
  namespace: %s
spec:
  type: ExternalName
  externalName: %s
`, interceptorAlias(c), c.Namespace, interceptorProxy)

	if wakingPage != "" {
		fmt.Fprintf(&b, `---
apiVersion: v1
kind: ConfigMap
metadata:
  name: %s
  namespace: %s
  labels:
    # Without this label the interceptor refuses to serve the ConfigMap
    # as a response body.
    http.keda.sh/response-body: "true"
%s`, wakingPageName(c), c.Namespace, pageData(wakingPage))
	}

	fmt.Fprintf(&b, `---
# Every host the Ingress sends here, from the same list: a host missing
# from these rules would reach the interceptor and never wake the app.
apiVersion: http.keda.sh/v1beta1
kind: InterceptorRoute
metadata:
  name: %s
  namespace: %s
  annotations:
    # So a cluster where KEDA has not installed its CRDs yet does not
    # block the rest of this app's sync.
    argocd.argoproj.io/sync-options: SkipDryRunOnMissingResource=true
spec:
  target:
    service: %s
    port: %d
  rules:
    - hosts:
`, c.Name, c.Namespace, c.Name, servicePort)
	for _, h := range c.Ingress.Hosts {
		fmt.Fprintf(&b, "        - %s\n", h.Name)
	}
	b.WriteString(`      paths:
        - value: /
  # The add-on requires a scaling metric; 100 is its conventional
  # default.
  scalingMetric:
    requestRate:
      targetValue: 100
`)
	if wakingPage != "" {
		fmt.Fprintf(&b, `  coldStart:
    placeholder:
      response:
        bodyFromConfigMap:
          name: %s
          key: index.html
        # The browser reloads on its own until the app answers.
        headers:
          Refresh: "5"
`, wakingPageName(c))
	}

	fmt.Fprintf(&b, `---
apiVersion: keda.sh/v1alpha1
kind: ScaledObject
metadata:
  name: %s
  namespace: %s
  annotations:
    argocd.argoproj.io/sync-options: SkipDryRunOnMissingResource=true
spec:
  scaleTargetRef:
    apiVersion: apps/v1
    kind: Deployment
    name: %s
  minReplicaCount: 0
  maxReplicaCount: %d
  # Seconds without a request before scaling back to zero.
  cooldownPeriod: %d
  triggers:
    - type: external-push
      metadata:
        scalerAddress: %s
        interceptorRoute: %s
`, c.Name, c.Namespace, c.Name, c.Replicas, s.IdleSeconds, externalScaler, c.Name)
	return b.String()
}

func wakingPageName(c *config.Config) string { return c.Name + "-waking-page" }

// interceptorAlias names the ExternalName Service the Ingress routes to.
// An Ingress backend can only name a Service in its own namespace, so
// the interceptor is reached through an alias there - one per service,
// because two sleeping services may share a namespace, and an alias both
// rendered would be owned by two Argo Applications, either of which
// could prune it from under the other.
//
// A name is at most 40 characters, so this stays within the 63 a
// Service name allows.
func interceptorAlias(c *config.Config) string { return c.Name + "-keda-interceptor" }

// pageData is the ConfigMap's data block. Encoded rather than formatted,
// and encoded whole rather than indented afterwards: the page is
// arbitrary text, and a block scalar written or re-indented by hand
// changes it whenever it starts with a space, ends in anything but one
// newline, or has a line of only spaces.
//
// yaml.v3 still writes a literal block that does not read back as the
// page when the page starts with a tab (the block no longer parses) or
// with U+2028 or U+2029 (the character is dropped). So the encoding is
// read back, and a page it would change is written double-quoted
// instead, where those characters are escaped.
func pageData(page string) string {
	data := encodeYAML(map[string]map[string]string{"data": {"index.html": page}})
	var back struct{ Data map[string]string }
	if yaml.Unmarshal([]byte(data), &back) == nil && back.Data["index.html"] == page {
		return data
	}
	quoted := &yaml.Node{Kind: yaml.ScalarNode, Style: yaml.DoubleQuotedStyle, Value: page}
	return encodeYAML(map[string]map[string]*yaml.Node{"data": {"index.html": quoted}})
}

// encodeYAML encodes v, which must be a map of strings or string nodes:
// those cannot fail to encode.
func encodeYAML(v any) string {
	var b strings.Builder
	enc := yaml.NewEncoder(&b)
	enc.SetIndent(2)
	if err := enc.Encode(v); err != nil {
		panic(err)
	}
	if err := enc.Close(); err != nil {
		panic(err)
	}
	return b.String()
}

// scaleToZeroHolds checks the rendered files - after patches and
// overrides, as Argo will apply them - for what scale-to-zero depends on.
func scaleToZeroHolds(c *config.Config, out []Output, manifests map[string]string) error {
	if c.ScaleToZero == nil {
		return nil
	}
	if err := takesNoAdjustment(c, out); err != nil {
		return err
	}
	d, err := deploymentAsApplied(c, out)
	if err != nil {
		return err
	}
	if d.Spec.Replicas != nil {
		return fmt.Errorf("scaleToZero: the Deployment sets spec.replicas: %d, from a patch or an override of deployment.yaml.\n"+
			"the ScaledObject owns the count, and Argo's selfHeal would reset it on every sync, so the service would never sleep.\n"+
			"set the most it wakes up to with replicas in config.yaml instead", *d.Spec.Replicas)
	}
	if err := ingressWakes(c, out); err != nil {
		return err
	}
	return interceptorAdmitted(c, d.Spec.Template.Metadata.Labels, manifests)
}

// takesNoAdjustment refuses a patch or override aimed at
// scale-to-zero.yaml, which All renders whole: ignoring one would be the
// silent no-op ShadowedPatches exists to catch.
//
// A patch kind that some other generated file also has - Service, for the
// app's own Service - still applies there, and only there.
//
// It refuses one of kustomization.yaml too. kustomize applies that file's
// replicas, patches and labels after every check here has run, so a
// change there could pin the count or move the Ingress off the
// interceptor without render seeing it.
func takesNoAdjustment(c *config.Config, out []Output) error {
	if _, ok := c.Overrides[ScaleToZeroFile]; ok {
		return fmt.Errorf("overrides.%s: the file is rendered whole from scaleToZero and takes no override.\n"+
			"to write these objects by hand, drop scaleToZero and list them under manifests", ScaleToZeroFile)
	}
	var kustomized []string
	if _, ok := c.Patches["Kustomization"]; ok {
		kustomized = append(kustomized, "patches.Kustomization")
	}
	if _, ok := c.Overrides["kustomization.yaml"]; ok {
		kustomized = append(kustomized, "overrides.kustomization.yaml")
	}
	if len(kustomized) > 0 {
		return fmt.Errorf("%s: with scaleToZero, kustomization.yaml takes no patch or override.\n"+
			"kustomize applies its replicas, patches and labels after render has checked the files, "+
			"so a change there could pin the replica count or route around the interceptor unchecked.\n"+
			"patch the generated file itself instead", strings.Join(kustomized, ", "))
	}
	patchable := map[string]bool{}
	var sealed []string
	for _, o := range out {
		switch {
		case o.Path == ScaleToZeroFile:
			sealed = documentKinds(o.Body)
		case !strings.HasPrefix(o.Path, ManifestDir+"/"):
			for _, k := range documentKinds(o.Body) {
				patchable[k] = true
			}
		}
	}
	var refused []string
	for _, k := range sealed {
		if _, patched := c.Patches[k]; patched && !patchable[k] {
			refused = append(refused, "patches."+k)
		}
	}
	if len(refused) == 0 {
		return nil
	}
	slices.Sort(refused)
	return fmt.Errorf("%s: only %s has this kind, and it is rendered whole from scaleToZero, which takes no patches",
		strings.Join(slices.Compact(refused), ", "), ScaleToZeroFile)
}

// ingressWakes refuses an Ingress, as patched or overridden, that sends a
// request anywhere but the interceptor, or for a host the
// InterceptorRoute does not list. Either way the request reaches nothing
// that wakes the app.
func ingressWakes(c *config.Config, out []Output) error {
	routed := map[string]bool{}
	for _, h := range c.Ingress.Hosts {
		routed[h.Name] = true
	}
	var astray []string
	for _, o := range out {
		if o.Path == ScaleToZeroFile || strings.HasPrefix(o.Path, ManifestDir+"/") {
			continue
		}
		err := eachDocument(o.Body, func(apiVersion, kind string, doc *yaml.Node) error {
			if apiVersion != "networking.k8s.io/v1" || kind != "Ingress" {
				return nil
			}
			var ing appliedIngress
			if err := doc.Decode(&ing); err != nil {
				return fmt.Errorf("the Ingress does not parse: %w", err)
			}
			where := fmt.Sprintf("Ingress %s in %s", ing.Metadata.Name, o.Path)
			if b := ing.Spec.DefaultBackend; b != nil && !b.isInterceptor(c) {
				astray = append(astray, fmt.Sprintf("the default backend (%s)", where))
			}
			for _, r := range ing.Spec.Rules {
				wakes := routed[r.Host]
				for _, p := range r.HTTP.Paths {
					wakes = wakes && p.Backend.isInterceptor(c)
				}
				if !wakes {
					astray = append(astray, fmt.Sprintf("%s (%s)", r.Host, where))
				}
			}
			return nil
		})
		if err != nil {
			return fmt.Errorf("%s: %w", o.Path, err)
		}
	}
	if len(astray) == 0 {
		return nil
	}
	return fmt.Errorf("scaleToZero: a patch or override of the Ingress stops %s from waking the app.\n"+
		"every backend must be the %s Service on port %d, for a host in ingress.hosts",
		strings.Join(astray, ", "), interceptorAlias(c), interceptorPort)
}

// appliedIngress is the part of an Ingress, as applied, that decides
// where its requests go.
type appliedIngress struct {
	Metadata struct {
		Name string `yaml:"name"`
	} `yaml:"metadata"`
	Spec struct {
		DefaultBackend *ingressBackend `yaml:"defaultBackend"`
		Rules          []struct {
			Host string `yaml:"host"`
			HTTP struct {
				Paths []struct {
					Backend ingressBackend `yaml:"backend"`
				} `yaml:"paths"`
			} `yaml:"http"`
		} `yaml:"rules"`
	} `yaml:"spec"`
}

type ingressBackend struct {
	Service struct {
		Name string `yaml:"name"`
		Port struct {
			Number int `yaml:"number"`
		} `yaml:"port"`
	} `yaml:"service"`
}

func (b ingressBackend) isInterceptor(c *config.Config) bool {
	return b.Service.Name == interceptorAlias(c) && b.Service.Port.Number == interceptorPort
}

// appliedDeployment is the part of the service's Deployment, as applied,
// that scale-to-zero depends on.
type appliedDeployment struct {
	Metadata struct {
		Name string `yaml:"name"`
	} `yaml:"metadata"`
	Spec struct {
		Replicas *int `yaml:"replicas"`
		Template struct {
			Metadata struct {
				Labels map[string]string `yaml:"labels"`
			} `yaml:"metadata"`
		} `yaml:"template"`
	} `yaml:"spec"`
}

// deploymentAsApplied finds the Deployment the ScaledObject scales: the
// one named for the service, wherever a patch or override left it.
func deploymentAsApplied(c *config.Config, out []Output) (appliedDeployment, error) {
	var found *appliedDeployment
	for _, o := range out {
		err := eachDocument(o.Body, func(apiVersion, kind string, doc *yaml.Node) error {
			if found != nil || apiVersion != "apps/v1" || kind != "Deployment" {
				return nil
			}
			var d appliedDeployment
			if err := doc.Decode(&d); err != nil {
				return fmt.Errorf("the Deployment does not parse: %w", err)
			}
			if d.Metadata.Name == c.Name {
				found = &d
			}
			return nil
		})
		if err != nil {
			return appliedDeployment{}, fmt.Errorf("%s: %w", o.Path, err)
		}
	}
	if found == nil {
		return appliedDeployment{}, fmt.Errorf("scaleToZero: no Deployment named %s is rendered for the ScaledObject to scale", c.Name)
	}
	return *found, nil
}

// eachDocument calls fn with the apiVersion and kind of every document in
// body, and the document itself to decode further. Reading the header
// first means a document is only decoded into a shape once it is known
// to have that shape.
func eachDocument(body string, fn func(apiVersion, kind string, doc *yaml.Node) error) error {
	dec := yaml.NewDecoder(strings.NewReader(body))
	for {
		var doc yaml.Node
		err := dec.Decode(&doc)
		if errors.Is(err, io.EOF) {
			return nil
		}
		if err != nil {
			return err
		}
		var head struct {
			APIVersion string `yaml:"apiVersion"`
			Kind       string `yaml:"kind"`
		}
		if err := doc.Decode(&head); err != nil {
			return err
		}
		if err := fn(head.APIVersion, head.Kind, &doc); err != nil {
			return err
		}
	}
}

// interceptorAdmitted refuses a NetworkPolicy among the service's own
// manifests that would refuse the interceptor.
//
// With the Ingress pointed at the interceptor, every request reaches the
// pod from the keda namespace rather than from nginx. A policy that
// admits only nginx then refuses all of them, and that reads as the app
// being down while every manifest applies cleanly.
//
// NetworkPolicies are additive, so one policy admitting the interceptor
// is enough, and a service none of these policies selects passes.
//
// Only the policies listed under manifests are visible here. One applied
// from elsewhere - a namespace-wide default deny from another repo, say -
// can still refuse the interceptor, and render cannot know.
//
// pod is the labels the pods will carry, from the Deployment as applied.
func interceptorAdmitted(c *config.Config, pod map[string]string, manifests map[string]string) error {
	var refusing []string
	for _, name := range c.Manifests {
		policies, err := networkPolicies(manifests[name])
		if err != nil {
			return fmt.Errorf("manifest %s: %w", name, err)
		}
		for _, p := range policies {
			if !p.governsIngressTo(pod, c.Namespace) {
				continue
			}
			if p.admitsInterceptor(c.Port) {
				return nil
			}
			refusing = append(refusing, fmt.Sprintf("%s (in %s)", p.Metadata.Name, name))
		}
	}
	if len(refusing) == 0 {
		return nil
	}
	return fmt.Errorf("scaleToZero: NetworkPolicy %s selects this service's pods but does not admit "+
		"the %s namespace on port %d.\nwoken requests arrive from the KEDA interceptor there, not from nginx, "+
		"so every one would be refused.\nadd a from: entry with namespaceSelector.matchLabels "+
		"kubernetes.io/metadata.name: %s",
		strings.Join(refusing, ", "), kedaNamespace, c.Port, kedaNamespace)
}

// networkPolicy is the part of a NetworkPolicy that decides whether the
// interceptor may reach a pod.
type networkPolicy struct {
	Metadata struct {
		Name      string `yaml:"name"`
		Namespace string `yaml:"namespace"`
	} `yaml:"metadata"`
	Spec struct {
		PodSelector labelSelector `yaml:"podSelector"`
		PolicyTypes []string      `yaml:"policyTypes"`
		Ingress     []struct {
			From []struct {
				NamespaceSelector *labelSelector `yaml:"namespaceSelector"`
				PodSelector       *labelSelector `yaml:"podSelector"`
				IPBlock           any            `yaml:"ipBlock"`
			} `yaml:"from"`
			Ports []struct {
				Protocol string `yaml:"protocol"`
				Port     any    `yaml:"port"`
				EndPort  int    `yaml:"endPort"`
			} `yaml:"ports"`
		} `yaml:"ingress"`
	} `yaml:"spec"`
}

type labelSelector struct {
	MatchLabels      map[string]string `yaml:"matchLabels"`
	MatchExpressions []struct {
		Key      string   `yaml:"key"`
		Operator string   `yaml:"operator"`
		Values   []string `yaml:"values"`
	} `yaml:"matchExpressions"`
}

// networkPolicies reads the NetworkPolicies in one manifest file.
//
// Only networking.k8s.io/v1 counts. Any other document is read no further
// than its apiVersion and kind: a custom resource's spec may have an
// ingress field of a different shape, and another engine's NetworkPolicy
// (Calico's projectcalico.org, say) would decode as a rule with no from:
// and pass for one that admits everything.
func networkPolicies(body string) ([]networkPolicy, error) {
	var out []networkPolicy
	err := eachDocument(body, func(apiVersion, kind string, doc *yaml.Node) error {
		if apiVersion != "networking.k8s.io/v1" || kind != "NetworkPolicy" {
			return nil
		}
		var p networkPolicy
		if err := doc.Decode(&p); err != nil {
			return fmt.Errorf("NetworkPolicy does not parse: %w", err)
		}
		out = append(out, p)
		return nil
	})
	return out, err
}

// governsIngressTo reports whether the policy restricts traffic INTO a
// pod with these labels.
func (p networkPolicy) governsIngressTo(pod map[string]string, namespace string) bool {
	if p.Metadata.Namespace != "" && p.Metadata.Namespace != namespace {
		return false
	}
	if !p.Spec.PodSelector.matches(pod) {
		return false
	}
	// Kubernetes' default when policyTypes is omitted always includes
	// Ingress.
	return len(p.Spec.PolicyTypes) == 0 || slices.Contains(p.Spec.PolicyTypes, "Ingress")
}

// admitsInterceptor reports whether some ingress rule lets the keda
// namespace reach port.
//
// Only what can be known from here counts. A peer that narrows the keda
// namespace by pod labels, or admits by IP block, may well cover the
// interceptor - but its labels and addresses are the add-on's, so this
// cannot tell, and says so rather than guessing yes.
func (p networkPolicy) admitsInterceptor(port int) bool {
	kedaLabels := map[string]string{"kubernetes.io/metadata.name": kedaNamespace}
	for _, rule := range p.Spec.Ingress {
		from := len(rule.From) == 0
		for _, peer := range rule.From {
			if peer.NamespaceSelector != nil && peer.NamespaceSelector.matches(kedaLabels) &&
				(peer.PodSelector == nil || peer.PodSelector.empty()) && peer.IPBlock == nil {
				from = true
			}
		}
		if !from {
			continue
		}
		if len(rule.Ports) == 0 {
			return true
		}
		for _, rp := range rule.Ports {
			if rp.Protocol != "" && rp.Protocol != "TCP" {
				continue
			}
			switch n := rp.Port.(type) {
			case nil:
				return true
			case int:
				if n == port || (rp.EndPort != 0 && n <= port && port <= rp.EndPort) {
					return true
				}
			}
		}
	}
	return false
}

func (s labelSelector) empty() bool {
	return len(s.MatchLabels) == 0 && len(s.MatchExpressions) == 0
}

// matches is a Kubernetes label selector: every label and every
// expression must hold, and an empty selector matches everything.
func (s labelSelector) matches(labels map[string]string) bool {
	for k, v := range s.MatchLabels {
		if labels[k] != v {
			return false
		}
	}
	for _, e := range s.MatchExpressions {
		v, has := labels[e.Key]
		in := slices.Contains(e.Values, v)
		switch e.Operator {
		case "In":
			if !has || !in {
				return false
			}
		case "NotIn":
			if has && in {
				return false
			}
		case "Exists":
			if !has {
				return false
			}
		case "DoesNotExist":
			if has {
				return false
			}
		default:
			return false
		}
	}
	return true
}
