package main

import (
	"encoding/json"
	"fmt"
	"io"
	"io/fs"
	"path/filepath"
	"sort"
	"strings"

	"github.com/spf13/cobra"

	"github.com/ChristopherScot/homelabctl/internal/config"
)

// statusCmd reads the live Argo CD Application. A custom resource can pass
// local checks and fail when the API server validates it during sync.
func statusCmd() *cobra.Command {
	var all bool
	cmd := &cobra.Command{
		Use:   "status",
		Short: "show Argo CD sync and health for a service",
		Long: "Read the service's Argo CD Application with kubectl. Show sync status,\n" +
			"health and any conditions. Resource details can identify a manifest\n" +
			"the API server rejected.\n\n" +
			"Use --all to check services in the current Git repository.\n" +
			"The command needs cluster access and exits with an error for an\n" +
			"Application with conditions, Degraded health or OutOfSync status.",
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			if all {
				return runStatusAll(cmd.OutOrStdout())
			}
			path, err := findConfig()
			if err != nil {
				return err
			}
			c, err := config.Load(path)
			if err != nil {
				return err
			}
			return runStatus(cmd.OutOrStdout(), c.AppName())
		},
	}
	cmd.Flags().BoolVar(&all, "all", false,
		"check all services in this repository")
	return cmd
}

// argoApp holds the part of an Application that kubectl returns under status.
type argoApp struct {
	Status argoStatus `json:"status"`
}

type argoStatus struct {
	Conditions []struct {
		Type    string `json:"type"`
		Message string `json:"message"`
	} `json:"conditions"`
	Health struct {
		Status string `json:"status"`
	} `json:"health"`
	Sync struct {
		Status   string `json:"status"`
		Revision string `json:"revision"`
	} `json:"sync"`
	OperationState struct {
		Phase   string `json:"phase"`
		Message string `json:"message"`
	} `json:"operationState"`
	// A database declared in manifests/ appears as a resource in the
	// service's Application. Its health message can explain why the
	// service is degraded.
	Resources []struct {
		Kind   string `json:"kind"`
		Name   string `json:"name"`
		Status string `json:"status"`
		Health struct {
			Status  string `json:"status"`
			Message string `json:"message"`
		} `json:"health"`
	} `json:"resources"`
}

// runStatusAll checks the services with a config.yaml in this repository.
// Selecting Applications by team could include services from unrelated
// repositories.
func runStatusAll(w io.Writer) error {
	root := repoRoot()
	if root == "" {
		return fmt.Errorf("not in a git repository, so there is no repo to report on")
	}
	configs, err := serviceConfigs(root)
	if err != nil {
		return err
	}
	if len(configs) == 0 {
		return fmt.Errorf("no service config.yaml found under %s", root)
	}

	var unhealthy []string
	for i, cfgPath := range configs {
		c, err := config.Load(cfgPath)
		if err != nil {
			return fmt.Errorf("%s: %w", cfgPath, err)
		}
		if i > 0 {
			fmt.Fprintln(w)
		}
		if err := runStatus(w, c.AppName()); err != nil {
			unhealthy = append(unhealthy, c.AppName())
		}
	}
	if len(unhealthy) > 0 {
		return fmt.Errorf("%d of %d not healthy: %s",
			len(unhealthy), len(configs), strings.Join(unhealthy, ", "))
	}
	return nil
}

// serviceConfigs returns sorted config.yaml paths under root. Skip .git,
// node_modules and deployment output.
func serviceConfigs(root string) ([]string, error) {
	var out []string
	err := filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			switch d.Name() {
			case ".git", "node_modules", DeployDirName:
				return fs.SkipDir
			}
			return nil
		}
		if d.Name() == configName {
			out = append(out, p)
		}
		return nil
	})
	sort.Strings(out)
	return out, err
}

func runStatus(w io.Writer, name string) error {
	out, err := capture("reading the Argo Application for "+name,
		"kubectl", "get", "application", "-n", "argocd", name, "-o", "json")
	if err != nil {
		return err
	}
	var app argoApp
	if err := json.Unmarshal(out, &app); err != nil {
		return fmt.Errorf("parsing the Argo Application for %s: %w", name, err)
	}
	return report(w, name, app)
}

// report prints sync and health details. Conditions, Degraded health or an
// OutOfSync status on the Application make the command fail.
func report(w io.Writer, name string, app argoApp) error {
	s := app.Status
	fmt.Fprintf(w, "%s: %s / %s\n", name, s.Sync.Status, s.Health.Status)
	if rev := s.Sync.Revision; rev != "" {
		fmt.Fprintf(w, "  revision %s\n", shortRev(rev))
	}
	if s.OperationState.Phase != "" {
		fmt.Fprintf(w, "  last sync %s: %s\n",
			strings.ToLower(s.OperationState.Phase),
			strings.TrimSpace(s.OperationState.Message))
	}

	// Show resources with sync or health problems. Progressing alone is
	// normal during a rollout.
	for _, r := range s.Resources {
		bad := r.Status != "" && r.Status != "Synced"
		if h := r.Health.Status; h != "" && h != "Healthy" && h != "Progressing" {
			bad = true
		}
		if !bad {
			continue
		}
		line := fmt.Sprintf("  %s/%s: %s", strings.ToLower(r.Kind), r.Name, r.Status)
		if h := r.Health.Status; h != "" && h != "Healthy" {
			line += " / " + h
		}
		fmt.Fprintln(w, line)
		if m := strings.TrimSpace(r.Health.Message); m != "" {
			fmt.Fprintf(w, "    %s\n", m)
		}
	}

	for _, c := range s.Conditions {
		fmt.Fprintf(w, "\n%s: %s\n", c.Type, strings.TrimSpace(c.Message))
	}
	if len(s.Conditions) > 0 || s.Health.Status == "Degraded" || s.Sync.Status == "OutOfSync" {
		return fmt.Errorf("%s is not healthy in the cluster", name)
	}
	return nil
}

// shortRev shows seven bytes for a likely commit ID. A dot or slash suggests a
// tag or branch name.
func shortRev(rev string) string {
	if len(rev) == 40 && !strings.ContainsAny(rev, "./") {
		return rev[:7]
	}
	return rev
}
