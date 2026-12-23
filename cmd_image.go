package main

import (
	"fmt"
	"io"

	"github.com/spf13/cobra"

	"github.com/ChristopherScot/homelabctl/internal/config"
)

// imageCmd prints image.repository as configured. Reading the same field as
// render keeps CI and the manifests in sync when a repository is renamed.
//
//   - id: image
//     run: echo "ref=$(./homelabctl image)" >> "$GITHUB_OUTPUT"
func imageCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "image",
		Short: "print the image repository this service publishes to",
		Long: "Print image.repository as configured in config.yaml.\n" +
			"Use a single repository path without a tag. CI supplies the tags.",
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			path, err := findConfig()
			if err != nil {
				return err
			}
			return runImage(cmd.OutOrStdout(), path)
		},
	}
}

func runImage(w io.Writer, cfgPath string) error {
	c, err := config.Load(cfgPath)
	if err != nil {
		return err
	}
	// Keep stdout empty when there is no repository to print.
	if c.Image.Repository == "" {
		return fmt.Errorf("image.repository is not set in %s, so there is no image to publish", cfgPath)
	}
	fmt.Fprintln(w, c.Image.Repository)
	return nil
}
