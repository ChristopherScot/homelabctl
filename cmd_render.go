package main

import (
	"fmt"
	"os"
	"path/filepath"

	"github.com/spf13/cobra"

	"github.com/ChristopherScot/homelabctl/internal/config"
	"github.com/ChristopherScot/homelabctl/internal/render"
)

// Abbreviated SHAs are the mistake this catches: they look like valid tags
// and fail only at pull time, as ImagePullBackOff with the app still
// showing Synced.

// renderOpts is what `render` was asked to do. A struct rather than eight
// positional parameters, matching initOpts: four consecutive strings at a
// call site are indistinguishable from each other, and the compiler
// cannot catch a transposition.
type renderOpts struct {
	cfgPath string

	out string // directory to write manifests into

	dryRun bool
	force  bool
}

func renderCmd() *cobra.Command {
	var o renderOpts
	cmd := &cobra.Command{
		Use:   "render",
		Short: "render manifests from a config",
		Long: "Render every manifest from config.yaml. Run it after changing the\n" +
			"config; the manifests are derived from it and nothing else.\n\n" +
			"It takes no image reference. argocd-image-updater owns the running\n" +
			"version: it resolves :latest to a digest and records it on the live\n" +
			"Argo Application, not in git. A rendered manifest always names\n" +
			":latest, so rendering is deterministic and CI can diff its output.",
		Args: cobra.NoArgs,
		RunE: func(*cobra.Command, []string) error {
			var err error
			if o.cfgPath, err = findConfig(); err != nil {
				return err
			}
			return runRender(o)
		},
	}
	// Empty, not ".": the default is deploy/ beside config.yaml, which
	// is where init writes and where the files already are. Defaulting
	// to the working directory wrote them wherever you happened to
	// stand; defaulting to the config's directory wrote them one level
	// above the ones it should have replaced, leaving the originals
	// stale while reporting success.
	cmd.Flags().StringVar(&o.out, "out", "", "directory to write manifests into (default: deploy/ beside config.yaml)")
	cmd.Flags().BoolVar(&o.dryRun, "dry-run", false, "check against the running service and write nothing")
	cmd.Flags().BoolVar(&o.force, "force", false, "write even if the change would break the running service")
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

	// Compare against what is actually running before touching anything.
	// Regenerating a live service can silently drop env vars it declares
	// nowhere, or rename an identity Vault still authorizes by the old
	// name - both invisible until the pod crashloops.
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
		// nothing to report
	default:
		fmt.Println("preflight: no drift from the running service")
	}
	if o.dryRun {
		fmt.Println("dry run: nothing written")
		return nil
	}

	// An override naming a file that is never generated is a typo, and
	// silently dropping it leaves the author believing it applied.
	src, err := withServiceFiles(gitSource(o.cfgPath), c, o.cfgPath)
	if err != nil {
		return err
	}
	outs, err := render.All(c, src)
	if err != nil {
		return err
	}
	// --out overrides the BASE, not the layout: manifests still land in
	// <out>/<name>, so a redirected render has the same shape as a
	// normal one and diff can still read it.
	dir := deployDir(o.cfgPath, c)
	if o.out != "" {
		dir = filepath.Join(o.out, c.Name)
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	for _, o := range outs {
		p := filepath.Join(dir, o.Path)
		// An Output path may be nested - hand-written manifests render
		// under manifests/ - so the directory is created per file rather
		// than once for the service.
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			return err
		}
		if err := os.WriteFile(p, []byte(o.Body), 0o644); err != nil {
			return fmt.Errorf("write %s: %w", p, err)
		}
		fmt.Println("wrote", p)
	}

	// The schema too, beside config.yaml rather than in deploy/.
	//
	// It is a cache of a constant compiled into this binary, so a copy
	// left by an older homelabctl describes fields the tool no longer
	// has and omits the ones it gained. It used to be written only by
	// init, which meant a field added to config.yaml passed locally -
	// the CLI validates against the compiled Schema - and was rejected
	// in CI, which validates against the committed file. The visible
	// failure was a Docker Hub 401 three steps later, because
	// `homelabctl image` exited quietly and the image name came out
	// empty.
	//
	// Not under --out: that redirects the manifests, and the schema
	// belongs to the service directory whatever deploy/ is doing.
	if err := config.WriteSchema(filepath.Dir(o.cfgPath)); err != nil {
		return err
	}

	return nil
}
