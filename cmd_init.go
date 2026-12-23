package main

import (
	"bufio"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"sort"
	"strings"

	"github.com/ChristopherScot/homelabctl/internal/config"
	"github.com/ChristopherScot/homelabctl/internal/render"
	"github.com/ChristopherScot/homelabctl/internal/runtime"
	"github.com/spf13/cobra"
	"gopkg.in/yaml.v3"
)

const ownerEnv = "HOMELAB_OWNER"

const defaultTeam = "me-myself-and-i"

type initOpts struct {
	name string

	// runtimeID selects the scaffold templates.
	runtimeID string
	// runtimeGiven distinguishes an explicit --runtime from the default on
	// a rerun.
	runtimeGiven bool
	owner        string
	parentRepo   string // repository that holds services/<name>
	private      bool
	noSpec       bool // omit the starter spec for a new service
	localOnly    bool
	remoteOnly   bool
	dryRun       bool
	yes          bool
	// overwrite holds the cleaned paths that init may replace.
	overwrite map[string]bool

	// skipTidy lets tests bypass generators and dependency commands
	// that may contact package registries.
	skipTidy bool
}

func initCmd() *cobra.Command {
	var o initOpts
	var overwriteFiles []string
	cmd := &cobra.Command{
		Use:   "init <name>",
		Short: "create a service, command-line tool or app",
		Long: "Create a project in its own repository or under services/<name>/ in a\n" +
			"monorepo. Rerunning init keeps existing source files by default. It can\n" +
			"refresh deployment metadata, regenerate code and upgrade dependencies.\n\n" +
			"Run --overwrite from the project directory without --parent-repo.\n" +
			"Combining them targets the checkout root or the supplied directory.\n" +
			"Workflow paths can then point outside the checkout.",
		Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			o.name = args[0]
			o.runtimeGiven = cmd.Flags().Changed("runtime")
			// Use the same key for --overwrite ./main.go and --overwrite
			// main.go.
			o.overwrite = make(map[string]bool, len(overwriteFiles))
			for _, f := range overwriteFiles {
				o.overwrite[filepath.ToSlash(filepath.Clean(f))] = true
			}
			return runInit(o)
		},
	}
	f := cmd.Flags()
	f.StringVar(&o.runtimeID, "runtime", "go-service",
		"runtime: "+strings.Join(runtime.Names(), ", "))
	f.StringVar(&o.owner, "owner", "", "GitHub owner (defaults to $HOMELAB_OWNER, then prompts or uses the gh login with --yes or --dry-run)")
	f.StringVar(&o.parentRepo, "parent-repo", "", "set up a new project under services/<name>/ in this monorepo")
	f.BoolVar(&o.private, "private", false, "make a new GitHub repository private (private images need registry credentials)")
	// An existing config supplies its own spec setting. --no-spec applies
	// when creating one.
	f.BoolVar(&o.noSpec, "no-spec", false,
		"start without an OpenAPI spec. To add one later, set spec: true in config.yaml and run homelabctl regen")
	f.BoolVar(&o.localOnly, "local-only", false, "skip GitHub repository setup and generate files locally")
	f.BoolVar(&o.remoteOnly, "remote-only", false, "set up the repository and checkout without scaffolding files")
	f.BoolVar(&o.dryRun, "dry-run", false, "preview setup without creating a repository or writing files")
	f.BoolVar(&o.yes, "yes", false, "skip setup and file replacement prompts")
	f.StringSliceVar(&overwriteFiles, "overwrite", nil,
		"refresh named scaffold files, e.g. --overwrite main.go,Dockerfile.\n"+
			"Selected kustomization.yaml and argocd.json files get no per-file prompt.\n"+
			"Generation and dependency steps can update other files.\n"+
			"Pass an unknown path to list eligible files.")

	cmd.MarkFlagsMutuallyExclusive("local-only", "remote-only")
	_ = cmd.RegisterFlagCompletionFunc("runtime",
		func(_ *cobra.Command, _ []string, _ string) ([]string, cobra.ShellCompDirective) {
			return runtime.Names(), cobra.ShellCompDirectiveNoFileComp
		})
	return cmd
}

func runInit(o initOpts) error {
	// Without an explicit --runtime, check the current directory before
	// using go-service. Otherwise a Makefile refresh can replace a Node
	// project's npm targets with Go commands.
	if !o.runtimeGiven {
		switch known, err := existingRuntime(); {
		case err != nil:
			return err
		case known != "":
			o.runtimeID = known
		}
	}

	r, err := runtime.Get(o.runtimeID)
	if err != nil {
		return err
	}

	if o.owner, err = resolveOwner(o); err != nil {
		return err
	}

	c, err := buildConfig(o)
	if err != nil {
		return err
	}
	// Use the runtime artifacts to decide whether the project needs pod
	// security settings.
	arts := r.Artifacts(artifactParams(c, o.owner, o.parentRepo))
	isCLI := !arts.Deployable
	if isCLI {
		// A tool can have its own openapi.yml. Leave it out of service
		// generation.
		c.Spec = false
	}

	if arts.Deployable && c.Hardened && !r.SupportsHardened() {
		return fmt.Errorf("runtime %q cannot run hardened; set `hardened: false` in config.yaml", r.Name())
	}
	if err := confirm(o, c, isCLI); err != nil {
		return err
	}
	if o.dryRun {
		return nil
	}

	// Set up the remote first so local rendering can read origin. With
	// --overwrite, avoid creating a GitHub repository for an existing
	// project.
	dir := "."
	if !o.localOnly && len(o.overwrite) == 0 {
		d, err := setupRemoteFn(o)
		if err != nil {
			return fmt.Errorf("remote setup: %w", err)
		}
		dir = d
	} else if o.parentRepo != "" {
		// For a local monorepo, look up the checkout root even when
		// invoked from services/alpha. Match origin first since
		// worktrees and CI checkouts can have other directory names.
		if root := repoRoot(); root != "" && repoNameMatches(root, o.parentRepo) {
			dir = root
		} else {
			dir = o.parentRepo
		}
	}
	if o.remoteOnly {
		printNext(o, c, dir, arts)
		return nil
	}

	// Append services/<name> only for a new scaffold. With --overwrite,
	// --parent-repo leaves the target at the checkout root or the
	// supplied path. The workflow paths still begin with ../../.
	target := dir
	if o.parentRepo != "" && len(o.overwrite) == 0 {
		target = filepath.Join(dir, "services", o.name)
	}
	// The scaffold can survive a generator or dependency failure. Print
	// the recovery commands after the other instructions so they stay
	// visible.
	tidyErr := setupLocal(o, c, r, target)
	if tidyErr != nil && !errors.Is(tidyErr, errDepsUnresolved) {
		return fmt.Errorf("local setup: %w", tidyErr)
	}
	printNext(o, c, target, arts)
	if tidyErr != nil {
		unresolvedWarning(os.Stderr, r, artifactParams(c, o.owner, o.parentRepo), target, tidyErr)
	}
	return nil
}

// unresolvedWarning lists the runtime's lock commands and the original
// error. Joining arguments drops shell quoting, so the sh -c line for a
// generated client cannot be pasted back into a shell as written.
func unresolvedWarning(w io.Writer, r runtime.Runtime, params runtime.Params, dir string, cause error) {
	fmt.Fprintln(w)
	fmt.Fprintf(w, "WARNING: dependency setup failed. The commands below show arguments without shell quoting.\n")
	for _, cmd := range r.Lock(params) {
		fmt.Fprintf(w, "  cd %s && %s\n", dir, strings.Join(cmd, " "))
	}
	fmt.Fprintf(w, "  (%v)\n", cause)
}

// run executes the command groups in dir, stopping at the first failure.
// Include the command and its combined output in the error.
func run(dir string, groups ...[][]string) error {
	for _, cmds := range groups {
		for _, argv := range cmds {
			if len(argv) == 0 {
				continue
			}
			cmd := exec.Command(argv[0], argv[1:]...)
			cmd.Dir = dir
			if out, err := cmd.CombinedOutput(); err != nil {
				return fmt.Errorf("%s in %s: %w\n%s", strings.Join(cmd.Args, " "), dir, err, out)
			}
		}
	}
	return nil
}

// artifactParams builds template inputs from the completed config and
// repository details. Read the port from the config even on a rerun. Using a
// flag value once put EXPOSE 0 in the Dockerfile.
func artifactParams(c *config.Config, owner, parentRepo string) runtime.Params {
	p := runtime.Params{
		Name:        c.Name,
		Team:        c.Team,
		Spec:        c.Spec,
		SpecVersion: runtime.InitialSpecVersion,
		Owner:       owner,
		Port:        c.Port,
		Image:       c.Image.Repository,
	}
	if parentRepo != "" {
		p.PathFilter = filepath.Join("services", c.Name)
	} else if sub := serviceSubdir(); sub != "" {
		// During --overwrite, infer the service path from the
		// checkout. A Node Docker build needs the directory with the
		// service's package.json.
		p.PathFilter = sub
	}
	p.Module = modulePath(c, owner, parentRepo)
	return p
}

// modulePath uses an explicit module from config.yaml when present. Otherwise
// it builds the GitHub import path, including services/<name> for a monorepo.
func modulePath(c *config.Config, owner, parentRepo string) string {
	if c.Module != "" {
		return c.Module
	}
	if parentRepo != "" {
		return fmt.Sprintf("github.com/%s/%s/%s", owner, parentRepo,
			filepath.ToSlash(filepath.Join("services", c.Name)))
	}
	return fmt.Sprintf("github.com/%s/%s", owner, c.Name)
}

// buildConfig reuses a valid config.yaml in the working directory. If it
// cannot load one, it constructs a config from defaults and flags.
func buildConfig(o initOpts) (*config.Config, error) {
	// A parent directory can hold a different service.
	if existing, err := config.Load(configName); err == nil {
		return existing, nil
	}

	image := fmt.Sprintf("ghcr.io/%s/%s", o.owner, o.name)
	if o.parentRepo != "" {
		// Include the service name so sibling images have distinct
		// registry paths.
		image = fmt.Sprintf("ghcr.io/%s/%s-%s", o.owner, o.parentRepo, o.name)
	}
	// Lowercase the full image path. Both the GitHub owner and the parent
	// repository can contain capitals.
	image = strings.ToLower(image)
	// Start with Defaults so hardening and metrics stay enabled. A zero
	// Config would write false for both fields.
	cfg := config.Defaults()
	c := &cfg
	c.Name = o.name
	c.Team = defaultTeam
	c.Runtime = o.runtimeID
	c.Image = config.Image{Repository: image}
	c.Spec = !o.noSpec
	// New services start without ingress. Add hosts to config.yaml and run
	// render to expose one.
	return c, c.Complete()
}

// confirm previews the setup and requires an explicit yes unless --dry-run or
// --yes skips the prompt.
func confirm(o initOpts, c *config.Config, isCLI bool) error {
	vis := "public"
	if o.private {
		vis = "private"
	}
	fmt.Println()
	fmt.Println("about to create:")
	if !o.localOnly {
		if o.parentRepo != "" {
			fmt.Printf("  services/%s/ in the existing repo %s/%s\n", o.name, o.owner, o.parentRepo)
		} else {
			fmt.Printf("  github.com/%s/%s   (%s)\n", o.owner, o.name, vis)
		}
	}
	if !o.remoteOnly {
		if isCLI {
			fmt.Printf("  %s source and release CI\n", o.runtimeID)
		} else {
			fmt.Printf("  %s source, Dockerfile and CI\n", o.runtimeID)
			fmt.Printf("  deploy/ manifests for namespace %s\n", c.Namespace)
		}
	}
	if !isCLI {
		fmt.Printf("  image %s\n", c.Image.Repository)
	}
	if c.Ingress != nil && !isCLI {
		class := "external (LAN)"
		if c.Ingress.Public {
			class = "public (internet)"
		}
		fmt.Printf("  ingress %s via %s\n", c.Ingress.Hosts[0].Name, class)
	}
	if o.private {
		// The image updater needs its own registry credentials for a
		// private package.
		fmt.Println()
		fmt.Println("  note: a private package needs a registry credential for")
		fmt.Println("        argocd-image-updater, which it does not have by default")
	}
	fmt.Println()
	if o.dryRun || o.yes {
		return nil
	}
	fmt.Print("continue? [y/N] ")
	line, _ := bufio.NewReader(os.Stdin).ReadString('\n')
	if s := strings.TrimSpace(strings.ToLower(line)); s != "y" && s != "yes" {
		return fmt.Errorf("aborted")
	}
	return nil
}

// confirmOverwrite asks before replacing a file the author may have edited. An
// empty reply cancels the write.
func confirmOverwrite(o initOpts, path string) error {
	if o.dryRun || o.yes {
		return nil
	}
	fmt.Printf("overwrite %s? [y/N] ", path)
	line, _ := bufio.NewReader(os.Stdin).ReadString('\n')
	if s := strings.TrimSpace(strings.ToLower(line)); s != "y" && s != "yes" {
		return fmt.Errorf("aborted at %s", path)
	}
	return nil
}

// setupRemoteFn lets tests detect an unexpected GitHub operation without
// risking a real repository creation.
var setupRemoteFn = setupRemote

// setupRemote finds or creates the GitHub repository, then reuses the local
// path if it exists or clones into it. It returns the project checkout path.
func setupRemote(o initOpts) (string, error) {
	repo := o.name
	if o.parentRepo != "" {
		repo = o.parentRepo
	}
	slug := o.owner + "/" + repo

	// Reuse the checkout if its root directory has the parent repository
	// name. Check the root even when invoked from a service subdirectory.
	if o.parentRepo != "" {
		if root := repoRoot(); root != "" && filepath.Base(root) == o.parentRepo {
			fmt.Printf("already inside %s, using it\n", root)
			return root, nil
		}
	}

	// Try to create the repository when gh repo view fails. The first
	// service in a monorepo can create its parent too.
	if err := exec.Command("gh", "repo", "view", slug).Run(); err != nil {
		vis := "--public"
		if o.private {
			vis = "--private"
		}
		fmt.Printf("creating github.com/%s\n", slug)
		desc := fmt.Sprintf("%s service", o.name)
		if o.parentRepo != "" {
			desc = fmt.Sprintf("%s services", o.parentRepo)
		}
		cmd := exec.Command("gh", "repo", "create", slug, vis, "--description", desc)
		cmd.Stderr = os.Stderr
		if err := cmd.Run(); err != nil {
			return "", fmt.Errorf("gh repo create: %w", err)
		}
	} else {
		fmt.Printf("github.com/%s already exists, reusing it\n", slug)
	}

	if _, err := os.Stat(repo); err == nil {
		fmt.Printf("%s/ already cloned\n", repo)
		return repo, nil
	}
	fmt.Printf("cloning %s\n", slug)
	cmd := exec.Command("gh", "repo", "clone", slug, repo)
	cmd.Stderr = os.Stderr
	if err := cmd.Run(); err != nil {
		return "", fmt.Errorf("gh repo clone: %w", err)
	}

	// An empty clone can inherit the local Git default branch. Start on
	// main to match the generated push workflow.
	if err := exec.Command("git", "-C", repo, "rev-parse", "HEAD").Run(); err != nil {
		b := exec.Command("git", "-C", repo, "checkout", "-q", "-B", "main")
		b.Stderr = os.Stderr
		if err := b.Run(); err != nil {
			return "", fmt.Errorf("setting the initial branch to main: %w", err)
		}
	}
	return repo, nil
}

// workflowPath returns the build workflow path relative to the project. Use it
// for both --overwrite validation and file writes.
func workflowPath(o initOpts) string {
	if o.parentRepo != "" {
		// Each service gets its own workflow at the repository root.
		return filepath.ToSlash(filepath.Join("..", "..", ".github", "workflows", o.name+".yaml"))
	}
	return ".github/workflows/build.yaml"
}

// printTrustCommand writes the npm trusted publisher setup command. Lowercase
// the npm scope and keep the GitHub owner's spelling for the OIDC claim.
func printTrustCommand(w io.Writer, o initOpts, name string) {
	fmt.Fprintf(w, "      npm trust github @%s/%s-client \\\n", strings.ToLower(o.owner), name)
	fmt.Fprintf(w, "        --file publish.yaml --repo %s/%s --allow-publish\n",
		o.owner, publishRepo(o))
	fmt.Fprintln(w, "    Use npm 11.15 or later for --allow-publish. Run publish.yaml on a tag that points to the release commit.")
}

// publishRepo returns the repository that runs the publish workflow.
func publishRepo(o initOpts) string {
	if o.parentRepo != "" {
		return o.parentRepo
	}
	return o.name
}

// publishWorkflowPath locates the shared publish.yaml from the service
// directory. The workflow discovers clients by their package.json files. Keep
// the filename in sync with printTrustCommand.
func publishWorkflowPath(o initOpts) string {
	if o.parentRepo != "" {
		return filepath.ToSlash(filepath.Join("..", "..", ".github", "workflows", "publish.yaml"))
	}
	return ".github/workflows/publish.yaml"
}

// overwritable protects the config, API spec, Go module files and the service
// implementation in server.go from template replacement. Keep scaffold_test.go
// eligible so existing projects can pick up test fixes.
func overwritable(path string) bool {
	switch path {
	case "config.yaml", "openapi.yml", "go.mod", "go.sum",
		"server.go":
		return false
	}
	return true
}

// derived identifies the files that a normal rerun should refresh even if they
// exist. A stale kustomization.yaml can omit a new manifest, and a stale
// argocd.json can point to the old repository path.
func derived(path string) bool {
	switch filepath.Base(path) {
	case "kustomization.yaml", render.AppEntryFile:
		return true
	}
	return false
}

// checkOverwrite reports unknown paths and the available choices before
// setupLocal writes any scaffold files.
func checkOverwrite(want, scaffolding map[string]bool) error {
	var unknown []string
	for p := range want {
		if !scaffolding[p] {
			unknown = append(unknown, p)
		}
	}
	if len(unknown) == 0 {
		return nil
	}
	sort.Strings(unknown)

	names := make([]string, 0, len(scaffolding))
	for p := range scaffolding {
		names = append(names, p)
	}
	sort.Strings(names)

	return fmt.Errorf("--overwrite %s: not scaffolding for this service.\n"+
		"manifests come from config.yaml (`homelabctl render`) and generated code\n"+
		"from openapi.yml (`homelabctl regen`). this service scaffolds:\n  %s",
		strings.Join(unknown, ", "), strings.Join(names, "\n  "))
}

// resolveOwner prefers --owner, then HOMELAB_OWNER. Otherwise suggest the gh
// login at the prompt. With --yes or --dry-run, use that login directly or
// fail if gh cannot provide one.
func resolveOwner(o initOpts) (string, error) {
	if o.owner != "" {
		return o.owner, nil
	}
	if env := strings.TrimSpace(os.Getenv(ownerEnv)); env != "" {
		return env, nil
	}
	if o.yes || o.dryRun {
		if gh := ghLogin(); gh != "" {
			return gh, nil
		}
		return "", fmt.Errorf("no GitHub owner: pass --owner or set %s", ownerEnv)
	}

	suggestion := ghLogin()
	if suggestion != "" {
		fmt.Printf("GitHub owner or org [%s]: ", suggestion)
	} else {
		fmt.Print("GitHub owner or org: ")
	}
	line, _ := bufio.NewReader(os.Stdin).ReadString('\n')
	owner := strings.TrimSpace(line)
	if owner == "" {
		owner = suggestion
	}
	if owner == "" {
		return "", fmt.Errorf("no GitHub owner given; pass --owner or set %s", ownerEnv)
	}
	offerToPersist(owner)
	return owner, nil
}

// offerToPersist prints the export command so the user can choose which shell
// profile to edit.
func offerToPersist(owner string) {
	fmt.Printf("\n  to skip this next time: export %s=%s\n\n", ownerEnv, owner)
}

// repoNameMatches compares want with the repository name from origin, ignoring
// the owner.
func repoNameMatches(root, want string) bool {
	if want == "" {
		return false
	}
	out, err := exec.Command("git", "-C", root, "remote", "get-url", "origin").Output()
	if err != nil {
		// Fall back to the directory name if Git cannot read origin.
		return filepath.Base(root) == want
	}
	url := strings.TrimSuffix(strings.TrimSpace(string(out)), ".git")
	return path.Base(url) == want
}

// ghLogin returns the login for the active gh account or an empty string on
// failure.
func ghLogin() string {
	out, err := exec.Command("gh", "api", "user", "--jq", ".login").Output()
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(out))
}

// setupLocal validates overwrite requests, writes project files and runs
// the generator and dependency commands for the selected runtime.
func setupLocal(o initOpts, c *config.Config, r runtime.Runtime, dir string) error {
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	params := artifactParams(c, o.owner, o.parentRepo)
	// Use the spec in the target directory, which can differ from the
	// working directory.
	if c.Spec {
		v, err := specVersion(dir)
		if err == nil {
			params.SpecVersion = v
		} else if !errors.Is(err, os.ErrNotExist) {
			return err
		}
	}
	a := r.Artifacts(params)

	// Collect the paths for --overwrite before writing files. render.Files
	// gives us the manifest names without reading Git metadata, user
	// manifests or the waking page.
	var manifestPaths []string
	if a.Deployable {
		manifestPaths = render.Files(c)
	}

	scaffolding := map[string]bool{}
	if a.Dockerfile != "" {
		scaffolding["Dockerfile"] = true
	}
	if a.Workflow != "" {
		// Monorepo workflows sit two directories above the service.
		scaffolding[workflowPath(o)] = true
	}
	if a.PublishWorkflow != "" {
		scaffolding[publishWorkflowPath(o)] = true
	}
	for _, f := range a.Files {
		if overwritable(f.Path) {
			scaffolding[f.Path] = true
		}
	}
	for _, mp := range manifestPaths {
		scaffolding[filepath.Join(DeployDirName, c.Name, mp)] = true
	}
	if err := checkOverwrite(o.overwrite, scaffolding); err != nil {
		return err
	}

	var written, skipped, overwritten []string
	var tidyErr error

	put := func(path, body string) error {
		full := filepath.Join(dir, path)
		if _, err := os.Stat(full); err == nil && !derived(path) {
			// Keep existing files unless --overwrite selected them.
			// checkOverwrite already validated the requested paths.
			if !o.overwrite[path] {
				skipped = append(skipped, path)
				return nil
			}
			// Show the raw diff before replacing local edits. A template
			// refresh once removed the COPY for dist/assets from the
			// pokedex-web Dockerfile and broke startup. Identical
			// content needs no prompt.
			if cur, err := os.ReadFile(full); err == nil && string(cur) != body {
				fmt.Printf("\noverwriting %s:\n", path)
				printRawDiff(string(cur), body)
				if err := confirmOverwrite(o, path); err != nil {
					return err
				}
			}
			overwritten = append(overwritten, path)
			if err := writeFile(full, body); err != nil {
				return err
			}
			return nil
		}
		// During --overwrite, skip unrequested paths even when
		// missing. Otherwise refreshing a Dockerfile can also create a
		// new workflow in the service directory.
		if len(o.overwrite) > 0 && !o.overwrite[path] {
			skipped = append(skipped, path)
			return nil
		}
		if path == "openapi.yml" {
			if err := createStarterSpec(dir, body); err != nil {
				return err
			}
		} else if err := writeFile(full, body); err != nil {
			return err
		}
		written = append(written, path)
		return nil
	}

	for _, f := range a.Files {
		if err := put(f.Path, f.Body); err != nil {
			return err
		}
	}
	if a.Dockerfile != "" {
		if err := put("Dockerfile", a.Dockerfile); err != nil {
			return err
		}
	}
	if a.Deployable {
		if err := put("config.yaml", configYAML(c)); err != nil {
			return err
		}
		// Refresh the editor schema even during --overwrite.
		// config.yaml points to the copy beside it, while the CLI
		// validates against the embedded schema.
		if err := config.WriteSchema(dir); err != nil {
			return err
		}
		// Render with the actual service files and any available
		// origin. Argo CD uses the resulting repoURL and manifestPath
		// to fetch the manifests.
		cfgPath := filepath.Join(dir, "config.yaml")
		src, err := withServiceFiles(gitSource(cfgPath), c, cfgPath)
		if err != nil {
			return err
		}
		manifests, err := render.All(c, src)
		if err != nil {
			return err
		}
		for _, out := range manifests {
			// Keep the deploy/<name>/ layout used by homelabctl render.
			if err := put(filepath.Join(DeployDirName, c.Name, out.Path), out.Body); err != nil {
				return err
			}
		}
	}
	wfPath := workflowPath(o)
	if err := put(wfPath, a.Workflow); err != nil {
		return err
	}

	// One publish workflow handles all clients in a monorepo. A second
	// service can reuse the existing file.
	if a.PublishWorkflow != "" {
		if err := put(publishWorkflowPath(o), a.PublishWorkflow); err != nil {
			return err
		}
	}

	// Generate code before resolving its imports. Even on reruns, init
	// runs any upgrades the runtime defines before locking dependencies.
	if o.skipTidy {
	} else if err := run(dir, r.Generate(params), r.Upgrade(), r.Lock(params)); err != nil {
		err = fmt.Errorf("%w: %w", errDepsUnresolved, err)
		// Finish reporting the file changes before returning this
		// warning to runInit.
		tidyErr = err
	}

	if len(overwritten) > 0 {
		fmt.Println()
		fmt.Println("overwritten:")
		for _, p := range overwritten {
			fmt.Println(" ", p)
		}
	}

	fmt.Println()
	fmt.Println("created:")
	for _, p := range written {
		fmt.Println("  " + filepath.Join(dir, p))
	}
	if len(skipped) > 0 {
		fmt.Println("kept (already existed):")
		for _, p := range skipped {
			fmt.Println("  " + filepath.Join(dir, p))
		}
	}

	return tidyErr
}

// errDepsUnresolved marks a generator, upgrade or lock failure after the
// scaffold files were written. runInit prints a warning and returns success in
// this case.
var errDepsUnresolved = errors.New("dependencies did not resolve")

// printNext chooses instructions from the runtime artifacts. Deployment
// support and self-update support are independent. These examples assume
// an initial scaffold. A remote-only run creates no project files, and
// --overwrite can lack the parent repository for npm publishing.
func printNext(o initOpts, c *config.Config, dir string, arts runtime.Artifacts) {
	isCLI := !arts.Deployable
	selfUpdates := arts.SelfUpdates
	fmt.Println()
	fmt.Println("Next steps for a new project. Skip these after --remote-only or --overwrite.")
	if !o.remoteOnly {
		fmt.Printf("  - Review and commit the files in %s\n", dir)
		if isCLI {
			fmt.Println("  - Bump VERSION and push to main. After tests pass, CI builds missing releases.")
			fmt.Println()
			// An Android app ships an APK that the user installs on the
			// device.
			if selfUpdates {
				fmt.Printf("    Download the first release. Use `%s update` for later versions.\n", o.name)
			} else {
				fmt.Println("    Download the APK and install it on the device.")
			}
			return
		}
		fmt.Println("  - Push to main so CI can build and publish the image.")
	}
	// The register command builds the ApplicationSet entry and handles the
	// GitOps pull request.
	fmt.Println("  - Request registration with Argo CD from the service directory.")
	fmt.Println("      homelabctl register")
	// A rejected manifest can surface as an Application condition only
	// after Argo CD attempts the sync.
	fmt.Println("  - After merging the GitOps pull request, check the rollout.")
	fmt.Println("      homelabctl status")
	if arts.PublishWorkflow != "" {
		fmt.Println("  - After editing openapi.yml, run `homelabctl regen`.")
		// Show the first manual publish before the trusted publisher
		// setup for that package.
		fmt.Println()
		fmt.Println("  - After the first push, sign in to npm and publish the")
		fmt.Println("    TypeScript client from the directory where you ran init.")
		fmt.Printf("      (cd %s/clients/ts && npm ci && npm publish)\n", dir)
		fmt.Println()
		fmt.Println("  - Check that --repo names the repository with publish.yaml before configuring npm.")
		printTrustCommand(os.Stdout, o, c.Name)
		fmt.Println()
	} else if !isCLI && c.Spec {
		fmt.Println("  - Keep openapi.yml in sync with your handwritten routes.")
	} else if !isCLI {
		fmt.Println("  - To add an API spec later, set spec: true in config.yaml and run `homelabctl regen`.")
	}
	// A service can add secrets later. The generated SecretStore needs a
	// matching Vault role.
	fmt.Println("  - If you add secrets to config.yaml, review the Vault policy and role with `homelabctl vault`, then apply them.")
	// The vault command finds config.yaml itself and accepts no positional
	// arguments.
	fmt.Println("      homelabctl vault --apply")
	fmt.Println()
	fmt.Println("Image Updater pins the digest of :latest on the Argo CD Application.")
	fmt.Println("Argo CD syncs the workload without cluster credentials in this repository.")
	if o.private {
		fmt.Println()
		fmt.Println("If the image is private, give Image Updater and the cluster")
		fmt.Println("credentials to pull it from the registry.")
	}
}

// writeFile creates parent directories and writes new files with mode 0644
// before umask. The Node scaffold invokes scripts/build-clients.sh through sh,
// so the script needs no execute bit.
func writeFile(path, body string) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	return os.WriteFile(path, []byte(body), 0o644)
}

// configYAML marshals a copy of the service config with selected defaults
// omitted. Using the struct tags keeps new fields such as scaleToZero in the
// output without a second list of fields to print.
func configYAML(c *config.Config) string {
	body, err := yaml.Marshal(minus(c, config.Defaults()))
	if err != nil {
		panic(fmt.Sprintf("marshalling config: %v", err))
	}

	var b strings.Builder
	b.WriteString("# yaml-language-server: $schema=config.schema.json\n" +
		"# Edit this file and run homelabctl render to update deploy/.\n" +
		"# Rendering can replace manual edits in deploy/. Use patches for\n" +
		"# changes to generated resources and manifests for extra files.\n")
	b.Write(body)
	if c.Secrets == nil {
		// Keep the example commented out. An active secrets block
		// would require a Vault path and keys.
		b.WriteString(`
# secrets:
#   vaultPath: <name>/config      # default path under the kv mount
#   keys: [SOME_TOKEN]
`)
	}
	return b.String()
}

// minus clears selected default values on a copy so omitempty can leave them
// out of config.yaml. Keep the original config intact for rendering.
func minus(c *config.Config, def config.Config) *config.Config {
	out := *c
	if out.Kind == def.Kind {
		out.Kind = ""
	}
	if out.Replicas == def.Replicas {
		out.Replicas = 0
	}
	// The namespace defaults to the service name.
	if out.Namespace == out.Name {
		out.Namespace = ""
	}
	if out.Probes != nil && def.Probes != nil && *out.Probes == *def.Probes {
		out.Probes = nil
	}
	if out.Resources != nil && def.Resources != nil && *out.Resources == *def.Resources {
		out.Resources = nil
	}
	return &out
}

// existingRuntime checks the current directory for a valid service config,
// then for files characteristic of each scaffold. An unrecognised Go module
// needs an explicit --runtime. With no clues, return an empty string so init
// can use the default.
func existingRuntime() (string, error) {
	if c, err := config.Load(configName); err == nil && c.Runtime != "" {
		return c.Runtime, nil
	}

	// Check model.go first because go-tui shares update.go with go-cli.
	for _, m := range []struct{ file, runtime string }{
		{"model.go", "go-tui"},
		{"state.go", "go-mobile"},
		{"update.go", "go-cli"},
		{"package.json", "node-service"},
	} {
		if _, err := os.Stat(m.file); err == nil {
			return m.runtime, nil
		}
	}

	// A go.mod alone cannot distinguish a service from a command.
	if _, err := os.Stat("go.mod"); err == nil {
		return "", fmt.Errorf(
			"this directory already holds a service, but nothing here says which runtime.\n"+
				"Pass --runtime explicitly (one of %s) if you are sure.",
			strings.Join(runtime.Names(), ", "))
	}

	return "", nil
}

// serviceSubdir returns the working directory relative to the repository root
// when it contains config.yaml below the root. A service at the root needs no
// path prefix.
func serviceSubdir() string {
	wd, err := os.Getwd()
	if err != nil {
		return ""
	}
	return serviceSubdirOf(repoRoot(), wd)
}

// serviceSubdirOf takes explicit paths so tests need no process-wide chdir.
func serviceSubdirOf(root, wd string) string {
	if root == "" {
		return ""
	}
	rel, err := filepath.Rel(root, wd)
	if err != nil || rel == "." || strings.HasPrefix(rel, "..") {
		return ""
	}
	if _, err := os.Stat(filepath.Join(wd, configName)); err != nil {
		return ""
	}
	return filepath.ToSlash(rel)
}
