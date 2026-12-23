package main

import (
	"encoding/json"
	"fmt"
	"os/exec"
	"sort"
	"strings"

	"github.com/ChristopherScot/homelabctl/internal/config"
)

// Finding describes a difference between the config and the live Deployment.
type Finding struct {
	// Blocking makes render stop unless the caller passes --force.
	Blocking bool
	Message  string
	Fix      string
}

// preflight can miss a rename when cluster discovery fails. An empty result
// alone cannot confirm a new service.
func preflight(c *config.Config) ([]Finding, error) {
	if err := clusterReachable(); err != nil {
		return nil, fmt.Errorf("cannot check live state: %w", err)
	}

	var out []Finding
	live, err := liveDeployment(c.Namespace, c.Name)
	if err != nil || live == nil {
		// A missing or unreadable Deployment can hide a rename. Look
		// for the old name before treating this as a new service.
		if others := otherDeployments(c.Namespace, c.Name); len(others) > 0 {
			return []Finding{{
				Blocking: true,
				Message: fmt.Sprintf("no deployment named %q in namespace %q, but it holds: %s",
					c.Name, c.Namespace, strings.Join(others, ", ")),
				Fix: "if this is a rename, the old deployment, its ServiceAccount and any Vault " +
					"role binding must be migrated deliberately - a rename here leaves the old " +
					"one running and the new one unauthorized",
			}}, nil
		}
		return nil, nil
	}

	out = append(out, checkEnvDrift(c, live)...)
	out = append(out, checkServiceAccount(c, live)...)
	return out, nil
}

// The check accounts for implicit PORT. A live MIN_VERSION can block
// rendering if the config supplies it only through minVersion.
func checkEnvDrift(c *config.Config, live *liveState) []Finding {
	declared := map[string]bool{"PORT": true}
	for k := range c.Env {
		declared[k] = true
	}
	// A variable can move to envFrom. Avoid suggesting that a secret value
	// belongs in config.yaml.
	if c.Secrets != nil {
		for _, k := range c.Secrets.Keys {
			declared[k.Env] = true
		}
	}

	var missing []string
	for _, name := range live.Env {
		if !declared[name] {
			missing = append(missing, name)
		}
	}
	if len(missing) == 0 {
		return nil
	}
	sort.Strings(missing)
	return []Finding{{
		Blocking: true,
		Message: fmt.Sprintf("the running deployment sets %d env var(s) this config does not declare: %s",
			len(missing), strings.Join(missing, ", ")),
		Fix: "add them under `env:` in config.yaml, or the regenerated pod will fail to start",
	}}
}

// Vault binds roles by ServiceAccount name. Renaming the account in the
// Deployment alone can break authentication.
func checkServiceAccount(c *config.Config, live *liveState) []Finding {
	want := c.ServiceAccountName()
	got := live.ServiceAccount
	if got == "default" {
		got = "" // treat the default account like an omitted field
	}
	if got == want {
		return nil
	}
	if want == "" {
		return []Finding{{
			Blocking: true,
			Message: fmt.Sprintf("this would drop serviceAccountName %q, reverting the pod to the default account",
				live.ServiceAccount),
			Fix: "the config no longer declares `secrets:`; re-add it, or confirm the pod should lose that identity",
		}}
	}
	if got == "" {
		return nil
	}
	return []Finding{{
		Blocking: true,
		Message: fmt.Sprintf("this would rename the ServiceAccount from %q to %q",
			live.ServiceAccount, c.Name),
		Fix: fmt.Sprintf("Vault's role binds to the old name. Add the new one BEFORE applying, "+
			"verify, then remove the old:\n"+
			"      vault write auth/kubernetes/role/%s bound_service_account_names=%s,%s ...",
			c.Name, live.ServiceAccount, c.Name),
	}}
}

type liveState struct {
	Env            []string
	ServiceAccount string
}

// liveDeployment reads explicit env names across containers. It does not
// expand envFrom or fetch Secret values.
func liveDeployment(namespace, name string) (*liveState, error) {
	out, err := exec.Command("kubectl", "get", "deployment", name,
		"-n", namespace, "-o", "json").Output()
	if err != nil {
		return nil, err
	}
	var d struct {
		Spec struct {
			Template struct {
				Spec struct {
					ServiceAccountName string `json:"serviceAccountName"`
					Containers         []struct {
						Env []struct {
							Name string `json:"name"`
						} `json:"env"`
					} `json:"containers"`
				} `json:"spec"`
			} `json:"template"`
		} `json:"spec"`
	}
	if err := json.Unmarshal(out, &d); err != nil {
		return nil, err
	}
	s := &liveState{ServiceAccount: d.Spec.Template.Spec.ServiceAccountName}
	for _, ctr := range d.Spec.Template.Spec.Containers {
		for _, e := range ctr.Env {
			s.Env = append(s.Env, e.Name)
		}
	}
	return s, nil
}

func otherDeployments(namespace, except string) []string {
	out, err := exec.Command("kubectl", "get", "deployments", "-n", namespace,
		"-o", "jsonpath={range .items[*]}{.metadata.name}{\"\\n\"}{end}").Output()
	if err != nil {
		return nil
	}
	var names []string
	for _, n := range strings.Split(strings.TrimSpace(string(out)), "\n") {
		if n != "" && n != except {
			names = append(names, n)
		}
	}
	return names
}

func clusterReachable() error {
	if _, err := exec.LookPath("kubectl"); err != nil {
		return fmt.Errorf("kubectl not found on PATH: %w", err)
	}
	if err := exec.Command("kubectl", "cluster-info", "--request-timeout=3s").Run(); err != nil {
		return fmt.Errorf("kubectl cannot reach the cluster: %w", err)
	}
	return nil
}

func reportPreflight(findings []Finding) bool {
	var blocked bool
	for _, f := range findings {
		label := "warning"
		if f.Blocking {
			label = "WOULD BREAK"
			blocked = true
		}
		fmt.Printf("\n  %s: %s\n", label, f.Message)
		if f.Fix != "" {
			fmt.Printf("      %s\n", f.Fix)
		}
	}
	return blocked
}
