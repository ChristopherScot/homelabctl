package main

import (
	"fmt"
	"os"
	"path/filepath"

	"github.com/spf13/cobra"

	"github.com/ChristopherScot/homelabctl/internal/config"
	"github.com/ChristopherScot/homelabctl/internal/render"
)

// renderOpts holds the config path and render flags.
type renderOpts struct {
	cfgPath string

	out string // output base directory

	dryRun bool
	force  bool
}

func renderCmd() *cobra.Command {
	var o renderOpts
	cmd := &cobra.Command{
		Use:   "render",
		Short: "render manifests from a config",
		Long: "Write manifests under deploy/<service>/ and refresh the editor schema\n" +
			"beside config.yaml. Render reads the config, any files it names and\n" +
			"the Git origin when available.\n\n" +
			"Generated workloads use :latest by default. In this cluster the image\n" +
			"updater pins the digest on the live Argo CD Application.\n" +
			"Use --dry-run to run preflight without rendering or writing files.",
		Args: cobra.NoArgs,
		RunE: func(*cobra.Command, []string) error {
			var err error
			if o.cfgPath, err = findConfig(); err != nil {
				return err
			}
			return runRender(o)
		},
	}
	// An empty --out lets runRender resolve deploy/ relative to the
	// config, even when invoked from a subdirectory.
	cmd.Flags().StringVar(&o.out, "out", "", "directory to write manifests into (default: deploy/ beside config.yaml)")
	cmd.Flags().BoolVar(&o.dryRun, "dry-run", false, "load the config and run preflight without rendering files")
	cmd.Flags().BoolVar(&o.force, "force", false, "continue despite blocking preflight findings")
	return cmd
}

func runRender(o renderOpts) error {
	c, err := config.Load(o.cfgPath)
	if err != nil {
		return err
	}

	if c.Image.Repository == "" {
		return fmt.Errorf("image.repository is required to render")
	}

	// Check the live Deployment before overwriting the local files. An
	// omitted environment variable or a renamed ServiceAccount can break
	// the next rollout.
	findings, err := preflight(c)
	switch {
	case err != nil:
		fmt.Println("preflight skipped:", err)
	case len(findings) > 0:
		if reportPreflight(findings) && !o.force {
			return fmt.Errorf("\nrefusing to render: the above would break the running service.\n" +
				"fix config.yaml, or pass --force if this is intended")
		}
	case !o.dryRun:
	default:
		fmt.Println("preflight: no drift from the running service")
	}
	if o.dryRun {
		fmt.Println("dry run: nothing written")
		return nil
	}

	// A dry run stops before reading extra files or validating the
	// rendered output.
	src, err := withServiceFiles(gitSource(o.cfgPath), c, o.cfgPath)
	if err != nil {
		return err
	}
	outs, err := render.All(c, src)
	if err != nil {
		return err
	}
	// --out changes the base directory. Keep the service subdirectory and
	// the Git-derived path in argocd.json.
	dir := deployDir(o.cfgPath, c)
	if o.out != "" {
		dir = filepath.Join(o.out, c.Name)
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	for _, o := range outs {
		p := filepath.Join(dir, o.Path)
		// User manifests and generated files can live in different
		// subdirectories.
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			return err
		}
		if err := os.WriteFile(p, []byte(o.Body), 0o644); err != nil {
			return fmt.Errorf("write %s: %w", p, err)
		}
		fmt.Println("wrote", p)
	}

	// Refresh the local editor schema from this binary. Even with --out,
	// config.yaml refers to a schema beside it.
	if err := config.WriteSchema(filepath.Dir(o.cfgPath)); err != nil {
		return err
	}

	return nil
}
