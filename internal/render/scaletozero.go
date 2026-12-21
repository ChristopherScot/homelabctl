package render

import (
	"errors"
	"fmt"
	"io"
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
const (
	kedaNamespace = "keda"

	// An Ingress backend can only name a Service in its own namespace, so
	// the interceptor is reached through an ExternalName alias here.
	interceptorAlias = "keda-http-interceptor"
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
`, interceptorAlias, c.Namespace, interceptorProxy)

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
    port: 80
  rules:
    - hosts:
`, c.Name, c.Namespace, c.Name)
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

// pageData is the ConfigMap's data block. Encoded rather than formatted,
// and encoded whole rather than indented afterwards: the page is
// arbitrary text, and a block scalar written or re-indented by hand
// changes it whenever it starts with a space, ends in anything but one
// newline, or has a line of only spaces.
func pageData(page string) string {
	var b strings.Builder
	enc := yaml.NewEncoder(&b)
	enc.SetIndent(2)
	// A map of strings cannot fail to encode.
	if err := enc.Encode(map[string]map[string]string{"data": {"index.html": page}}); err != nil {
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
	d, err := deploymentAsApplied(c, out)
	if err != nil {
		return err
	}
	return interceptorAdmitted(c, d.Spec.Template.Metadata.Labels, manifests)
}

// appliedDeployment is the part of the service's Deployment, as applied,
// that scale-to-zero depends on.
type appliedDeployment struct {
	Metadata struct {
		Name string `yaml:"name"`
	} `yaml:"metadata"`
	Spec struct {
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
				return fmt.Errorf("%s: Deployment does not parse: %w", o.Path, err)
			}
			if d.Metadata.Name == c.Name {
				found = &d
			}
			return nil
		})
		if err != nil {
			return appliedDeployment{}, err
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
// is enough. A service with no policy selecting its pods admits
// everything, and passes.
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
		"the %s namespace on port %d.\nWoken requests arrive from the KEDA interceptor there, not from nginx, "+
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
	if len(p.Spec.PolicyTypes) == 0 {
		return true
	}
	for _, t := range p.Spec.PolicyTypes {
		if t == "Ingress" {
			return true
		}
	}
	return false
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
		in := false
		for _, want := range e.Values {
			if v == want {
				in = true
			}
		}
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
