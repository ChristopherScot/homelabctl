package main

import (
	"fmt"
	"io"

	"github.com/spf13/cobra"

	"github.com/ChristopherScot/homelabctl/internal/config"
)

// imageCmd prints the untagged repository on one line. CI captures stdout for
// docker/metadata-action, which supplies the tags. Reading the same field as
// render keeps a rename from sending pushes and pulls to different
// repositories.
//
//   - id: image
//     run: echo "ref=$(./homelabctl image)" >> "$GITHUB_OUTPUT"
func imageCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "image",
		Short: "print the image repository this service publishes to",
		Long: "Print image.repository from config.yaml as one line without a tag.\n" +
			"CI uses this name to publish the image referenced by the manifests.",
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
	// Fail here so CI cannot proceed with an empty image name.
	if c.Image.Repository == "" {
		return fmt.Errorf("image.repository is not set in %s, so there is no image to publish", cfgPath)
	}
	fmt.Fprintln(w, c.Image.Repository)
	return nil
}
