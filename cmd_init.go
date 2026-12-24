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

	runtimeID string
	// An explicit --runtime overrides project detection on reruns.
	runtimeGiven bool
	owner        string
	parentRepo   string
	private      bool
	noSpec       bool
	localOnly    bool
	remoteOnly   bool
	dryRun       bool
	yes          bool
	overwrite    map[string]bool

	// Tests can skip generators and dependency downloads.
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
	// Detect the existing runtime first. Otherwise a Makefile refresh can
	// replace npm targets with Go commands.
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

	// Rendering reads origin. A template refresh should never create a
	// remote.
	dir := "."
	if !o.localOnly && len(o.overwrite) == 0 {
		d, err := setupRemoteFn(o)
		if err != nil {
			return fmt.Errorf("remote setup: %w", err)
		}
		dir = d
	} else if o.parentRepo != "" {
		// Check origin before the directory name. Worktrees can have
		// different names.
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

	// With --overwrite, --parent-repo leaves dir at the checkout root or
	// supplied path. Workflow paths still start with ../../ and can leave the
	// checkout.
	target := dir
	if o.parentRepo != "" && len(o.overwrite) == 0 {
		target = filepath.Join(dir, "services", o.name)
	}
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

// Joining arguments loses shell quoting. The sh -c hint can need quoting
// before reuse.
func unresolvedWarning(w io.Writer, r runtime.Runtime, params runtime.Params, dir string, cause error) {
	fmt.Fprintln(w)
	fmt.Fprintf(w, "WARNING: dependency setup failed. The commands below show arguments without shell quoting.\n")
	for _, cmd := range r.Lock(params) {
		fmt.Fprintf(w, "  cd %s && %s\n", dir, strings.Join(cmd, " "))
	}
	fmt.Fprintf(w, "  (%v)\n", cause)
}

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

// Use the configured port so a Dockerfile refresh preserves the service's EXPOSE value.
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
		// Node builds need the service subdirectory to find package.json
		// during a template refresh.
		p.PathFilter = sub
	}
	p.Module = modulePath(c, owner, parentRepo)
	return p
}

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

// Only reuse config.yaml in this directory. A parent can hold a different
// service.
func buildConfig(o initOpts) (*config.Config, error) {
	if existing, err := config.Load(configName); err == nil {
		return existing, nil
	}

	image := fmt.Sprintf("ghcr.io/%s/%s", o.owner, o.name)
	if o.parentRepo != "" {
		image = fmt.Sprintf("ghcr.io/%s/%s-%s", o.owner, o.parentRepo, o.name)
	}
	image = strings.ToLower(image)
	// The zero value disables hardening and metrics.
	cfg := config.Defaults()
	c := &cfg
	c.Name = o.name
	c.Team = defaultTeam
	c.Runtime = o.runtimeID
	c.Image = config.Image{Repository: image}
	c.Spec = !o.noSpec
	return c, c.Complete()
}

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

var setupRemoteFn = setupRemote

func setupRemote(o initOpts) (string, error) {
	repo := o.name
	if o.parentRepo != "" {
		repo = o.parentRepo
	}
	slug := o.owner + "/" + repo

	if o.parentRepo != "" {
		if root := repoRoot(); root != "" && filepath.Base(root) == o.parentRepo {
			fmt.Printf("already inside %s, using it\n", root)
			return root, nil
		}
	}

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

	// An empty clone can inherit a local branch name that never triggers the
	// main workflow.
	if err := exec.Command("git", "-C", repo, "rev-parse", "HEAD").Run(); err != nil {
		b := exec.Command("git", "-C", repo, "checkout", "-q", "-B", "main")
		b.Stderr = os.Stderr
		if err := b.Run(); err != nil {
			return "", fmt.Errorf("setting the initial branch to main: %w", err)
		}
	}
	return repo, nil
}

func workflowPath(o initOpts) string {
	if o.parentRepo != "" {
		return filepath.ToSlash(filepath.Join("..", "..", ".github", "workflows", o.name+".yaml"))
	}
	return ".github/workflows/build.yaml"
}

// Lowercase the npm scope but preserve the GitHub owner's spelling for OIDC.
func printTrustCommand(w io.Writer, o initOpts, name string) {
	fmt.Fprintf(w, "      npm trust github @%s/%s-client \\\n", strings.ToLower(o.owner), name)
	fmt.Fprintf(w, "        --file publish.yaml --repo %s/%s --allow-publish\n",
		o.owner, publishRepo(o))
	fmt.Fprintln(w, "    Use npm 11.15 or later for --allow-publish. CI then publishes each new info.version.")
}

func publishRepo(o initOpts) string {
	if o.parentRepo != "" {
		return o.parentRepo
	}
	return o.name
}

// All services share publish.yaml. Its name must match the trusted publisher
// configuration.
func publishWorkflowPath(o initOpts) string {
	if o.parentRepo != "" {
		return filepath.ToSlash(filepath.Join("..", "..", ".github", "workflows", "publish.yaml"))
	}
	return ".github/workflows/publish.yaml"
}

// Keep scaffold_test.go replaceable so existing projects can adopt test
// fixes. Service-specific tests belong in another file.
func overwritable(path string) bool {
	switch path {
	case "config.yaml", "openapi.yml", "go.mod", "go.sum",
		"server.go":
		return false
	}
	return true
}

// Refresh these files on reruns. A stale resource list can omit a new
// manifest, and an old source path can send Argo CD to the wrong repository.
func derived(path string) bool {
	switch filepath.Base(path) {
	case "kustomization.yaml", render.AppEntryFile:
		return true
	}
	return false
}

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

// resolveOwner checks --owner and HOMELAB_OWNER before prompting. In
// noninteractive modes it falls back to the gh login.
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

func offerToPersist(owner string) {
	fmt.Printf("\n  to skip this next time: export %s=%s\n\n", ownerEnv, owner)
}

// repoNameMatches compares the repository name alone, regardless of owner.
func repoNameMatches(root, want string) bool {
	if want == "" {
		return false
	}
	out, err := exec.Command("git", "-C", root, "remote", "get-url", "origin").Output()
	if err != nil {
		return filepath.Base(root) == want
	}
	url := strings.TrimSuffix(strings.TrimSpace(string(out)), ".git")
	return path.Base(url) == want
}

func ghLogin() string {
	out, err := exec.Command("gh", "api", "user", "--jq", ".login").Output()
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(out))
}

func setupLocal(o initOpts, c *config.Config, r runtime.Runtime, dir string) error {
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	params := artifactParams(c, o.owner, o.parentRepo)
	// Use the spec in the target directory even when init runs elsewhere.
	if c.Spec {
		v, err := specVersion(dir)
		if err == nil {
			params.SpecVersion = v
		} else if !errors.Is(err, os.ErrNotExist) {
			return err
		}
	}
	a := r.Artifacts(params)

	// Validate all requested paths before writing. render.Files can list
	// outputs without reading Git metadata or user manifests.
	var manifestPaths []string
	if a.Deployable {
		manifestPaths = render.Files(c)
	}

	scaffolding := map[string]bool{}
	if a.Dockerfile != "" {
		scaffolding["Dockerfile"] = true
	}
	if a.Workflow != "" {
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
			if !o.overwrite[path] {
				skipped = append(skipped, path)
				return nil
			}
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
		// Skip even missing files during selective refreshes. Adding a
		// workflow here could put it inside a monorepo service.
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
		// Refresh the editor's schema on every run to match the one in this
		// binary.
		if err := config.WriteSchema(dir); err != nil {
			return err
		}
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
			if err := put(filepath.Join(DeployDirName, c.Name, out.Path), out.Body); err != nil {
				return err
			}
		}
	}
	wfPath := workflowPath(o)
	if err := put(wfPath, a.Workflow); err != nil {
		return err
	}

	// One publish workflow serves every client in a monorepo. The tag selects
	// which to publish.
	if a.PublishWorkflow != "" {
		if err := put(publishWorkflowPath(o), a.PublishWorkflow); err != nil {
			return err
		}
	}

	// Generate code before resolving its imports.
	if o.skipTidy {
	} else if err := run(dir, r.Generate(params), r.Upgrade(), r.Lock(params)); err != nil {
		err = fmt.Errorf("%w: %w", errDepsUnresolved, err)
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

// errDepsUnresolved tells runInit to warn and return success. The project
// files already exist.
var errDepsUnresolved = errors.New("dependencies did not resolve")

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
			if selfUpdates {
				fmt.Printf("    Download the first release. Use `%s update` for later versions.\n", o.name)
			} else {
				fmt.Println("    Download the APK and install it on the device.")
			}
			return
		}
	}
	// CI can publish later versions only once the package exists.
	if arts.PublishWorkflow != "" {
		fmt.Println("  - Before the first push to main, sign in to npm and publish the")
		fmt.Println("    TypeScript client from the directory where you ran init.")
		fmt.Printf("      (cd %s/clients/ts && npm ci && npm publish)\n", dir)
		fmt.Println()
		fmt.Println("  - Check that --repo names the repository with publish.yaml before configuring npm.")
		printTrustCommand(os.Stdout, o, c.Name)
		fmt.Println()
	}
	if !o.remoteOnly {
		fmt.Println("  - Push to main so CI can build and publish the image.")
	}
	fmt.Println("  - Request registration with Argo CD from the service directory.")
	fmt.Println("      homelabctl register")
	fmt.Println("  - After merging the GitOps pull request, check the rollout.")
	fmt.Println("      homelabctl status")
	if arts.PublishWorkflow != "" {
		fmt.Println("  - After editing openapi.yml, run `homelabctl regen`.")
	} else if !isCLI && c.Spec {
		fmt.Println("  - Keep openapi.yml in sync with your handwritten routes.")
	} else if !isCLI {
		fmt.Println("  - To add an API spec later, set spec: true in config.yaml and run `homelabctl regen`.")
	}
	fmt.Println("  - If you add secrets to config.yaml, review the Vault policy and role with `homelabctl vault`, then apply them.")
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

// The Node starter invokes scripts/build-clients.sh through sh, so it needs
// no execute bit.
func writeFile(path, body string) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	return os.WriteFile(path, []byte(body), 0o644)
}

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
		b.WriteString(`
# secrets:
#   vaultPath: <name>/config      # default path under the kv mount
#   keys: [SOME_TOKEN]
`)
	}
	return b.String()
}

// Clear defaults on a copy for omitempty. Rendering still needs the original
// values.
func minus(c *config.Config, def config.Config) *config.Config {
	out := *c
	if out.Kind == def.Kind {
		out.Kind = ""
	}
	if out.Replicas == def.Replicas {
		out.Replicas = 0
	}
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

// existingRuntime prefers config.yaml over file names. Return an empty string
// to use the default for a new project.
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

// serviceSubdir returns the repository-relative path for a nested service, or
// an empty string at the root.
func serviceSubdir() string {
	wd, err := os.Getwd()
	if err != nil {
		return ""
	}
	return serviceSubdirOf(repoRoot(), wd)
}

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
