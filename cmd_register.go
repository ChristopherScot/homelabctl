package main

import (
	"fmt"
	"io"

	"github.com/spf13/cobra"

	"github.com/ChristopherScot/homelabctl/internal/config"
	"github.com/ChristopherScot/homelabctl/internal/render"
)

// registerCmd proposes a change to the GitOps repository. Keep it separate
// from render so local flags such as --dry-run and --out cannot affect
// registration.
func registerCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "register",
		Short: "register a service with Argo CD through a GitOps pull request",
		Long: "Propose adding or updating <service>/argocd.json in the GitOps\n" +
			"repository. The ApplicationSet uses it to locate this service's\n" +
			"manifests. A matching entry or an open registration PR needs no new PR.\n\n" +
			"Set HOMELAB_REPO to the GitOps checkout (default ~/homelab).\n" +
			"The service checkout needs an origin remote.",
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			path, err := findConfig()
			if err != nil {
				return err
			}
			c, err := config.Load(path)
			if err != nil {
				return err
			}
			return runRegister(cmd.OutOrStdout(), c, path)
		},
	}
}

func runRegister(w io.Writer, c *config.Config, cfgPath string) error {
	src, err := withServiceFiles(gitSource(cfgPath), c, cfgPath)
	if err != nil {
		return err
	}
	// Check the source before building the ApplicationSet entry. Argo CD
	// needs the repository URL to fetch the manifests.
	if src.RepoURL == "" {
		return fmt.Errorf("this service has no git remote yet, so Argo would have nowhere to fetch it from.\n" +
			"  commit and push it first, then run `homelabctl register`")
	}

	entry, err := render.AppEntry(c, src)
	if err != nil {
		return err
	}
	url, err := openGitOpsPR(c.Name, entry)
	if err != nil {
		return err
	}
	if url == "" {
		fmt.Fprintf(w, "No new pull request for %s. The entry already matches or a registration PR is open.\n", c.Name)
		return nil
	}
	fmt.Fprintf(w, "opened %s\n  merge it and Argo starts deploying %s\n", url, c.Name)
	return nil
}
