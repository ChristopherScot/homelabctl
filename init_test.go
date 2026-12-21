package main

import (
	"bytes"
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/ChristopherScot/homelabctl/internal/config"
	"github.com/ChristopherScot/homelabctl/internal/render"
	"github.com/ChristopherScot/homelabctl/internal/runtime"
)

// Every runtime must scaffold end to end. The unit tests call Artifacts()
// directly, which missed a guard in runInit that rejected every go-cli
// scaffold outright - the generation path needs its own coverage.
func TestInitGeneratesEveryRuntime(t *testing.T) {
	for _, name := range runtime.Names() {
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			wd, err := os.Getwd()
			if err != nil {
				t.Fatal(err)
			}
			if err := os.Chdir(dir); err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = os.Chdir(wd) })

			o := initOpts{
				name: "svc", runtimeID: name,
				owner: "o", localOnly: true, yes: true,
				// Dependency resolution needs a network and is covered by
				// the scaffold's own CI; skip it here.
				skipTidy: true,
			}
			if err := runInit(o); err != nil {
				t.Fatalf("runInit(%s) = %v", name, err)
			}

			r, err := runtime.Get(name)
			if err != nil {
				t.Fatal(err)
			}
			// Every runtime declares its own files; assert those rather
			// than assuming a language.
			a := r.Artifacts(runtime.Params{Name: "svc", Module: "m", Owner: "o", Port: 3000})
			var want []string
			for _, f := range a.Files {
				want = append(want, f.Path)
			}
			if a.Deployable {
				// deploy/<name>/, the same layout `render --out deploy`
				// writes, so the copy into the homelab repo is `cp -r`.
				want = append(want, "Dockerfile", "config.yaml", "openapi.yml",
					filepath.Join("deploy", "svc", "kustomization.yaml"),
					filepath.Join("deploy", "svc", "deployment.yaml"))
				if !r.GeneratesClients() {
					for _, path := range []string{"api", "clients"} {
						if _, err := os.Stat(path); !os.IsNotExist(err) {
							t.Errorf("%s: unexpected client directory %s", name, path)
						}
					}
				}
			}
			for _, f := range want {
				if _, err := os.Stat(f); err != nil {
					t.Errorf("%s: expected %s to exist: %v", name, f, err)
				}
			}
		})
	}
}

// A scaffolded service must pass the tool's own deploy check, or the very
// first CI run of every new service fails.
func TestScaffoldPassesItsOwnCheck(t *testing.T) {
	dir := t.TempDir()
	wd, _ := os.Getwd()
	if err := os.Chdir(dir); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chdir(wd) })

	o := initOpts{name: "svc", runtimeID: "go-service",
		owner: "o", localOnly: true, yes: true, skipTidy: true}
	if err := runInit(o); err != nil {
		t.Fatalf("runInit = %v", err)
	}
	if err := runCheck("deploy"); err != nil {
		t.Errorf("a fresh scaffold fails its own check: %v", err)
	}
}

// Go requires a module's path to match where it is fetched from, so a
// wrong value here is a module nobody can `go get` - not a style choice.
func TestModulePath(t *testing.T) {
	for _, tc := range []struct {
		name   string
		owner  string
		parent string
		cfg    config.Config
		want   string
		reason string
	}{
		{
			name:   "its own repo, named after the service",
			owner:  "acme",
			cfg:    config.Config{Name: "widget"},
			want:   "github.com/acme/widget",
			reason: "the ordinary case",
		},
		{
			name:   "a monorepo service",
			owner:  "acme",
			parent: "platform",
			cfg:    config.Config{Name: "widget"},
			want:   "github.com/acme/platform/services/widget",
			reason: "must match the directory, or the module is unfetchable",
		},
		{
			name:   "config overrides",
			owner:  "acme",
			cfg:    config.Config{Name: "widget", Module: "github.com/acme/go-widget"},
			want:   "github.com/acme/go-widget",
			reason: "the repo is not named after the service",
		},
		{
			name:   "config overrides a monorepo too",
			owner:  "acme",
			parent: "platform",
			cfg:    config.Config{Name: "widget", Module: "example.com/custom/widget"},
			want:   "example.com/custom/widget",
			reason: "an explicit path always wins",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := modulePath(&tc.cfg, tc.owner, tc.parent); got != tc.want {
				t.Errorf("modulePath() = %q, want %q (%s)", got, tc.want, tc.reason)
			}
		})
	}
}

// Scaffolded files are handed to the service and never rewritten, which
// is what makes them editable - and also means a template fix cannot
// reach a service that already exists. --force is how one is pulled in,
// and it must touch only what it names.
// --overwrite names the files to rewrite, and a file that does not
// exist in the service is not one of them.
//
// put only consulted o.overwrite for files that already existed, so
// everything else was written unconditionally: `--overwrite
// Dockerfile` in a monorepo service also created a .github/ there,
// where that service's CI does not live.
func TestOverwriteWritesNoFileItDidNotName(t *testing.T) {
	dir := t.TempDir()
	target := filepath.Join(dir, "Dockerfile")
	if err := os.WriteFile(target, []byte("# mine\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	t.Chdir(dir)

	o := initOpts{
		name: "svc", runtimeID: "go-service", owner: "o", yes: true,
		localOnly: true, skipTidy: true,
		overwrite: map[string]bool{"Dockerfile": true},
	}
	if err := runInit(o); err != nil {
		t.Fatal(err)
	}

	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range entries {
		switch e.Name() {
		case "Dockerfile":
		case config.SchemaFileName:
			// Deliberately unconditional: a cache of a constant in this
			// binary, which a stale copy silently contradicts. See
			// config.WriteSchema.
		default:
			t.Errorf("--overwrite Dockerfile also wrote %s", e.Name())
		}
	}
}

// --overwrite edits a service that already exists, so it must never
// reach the remote setup that creates a GitHub repository.
//
// Without this it did: run in a service directory WITHOUT
// --local-only, it created an empty repo named after the service,
// cloned it into the tree it was supposed to be editing, and died on
// a manifest inside that clone.
//
// Asserts the call is never made, rather than letting it run and
// relying on GitHub to refuse: that passes only because the
// authenticated user cannot create a repo under the fixture's owner,
// and on a machine that can, the test creates one.
func TestOverwriteNeverCreatesARemote(t *testing.T) {
	called := false
	orig := setupRemoteFn
	setupRemoteFn = func(initOpts) (string, error) {
		called = true
		return "", errors.New("setupRemote must not be reached by --overwrite")
	}
	t.Cleanup(func() { setupRemoteFn = orig })

	dir := t.TempDir()
	target := filepath.Join(dir, "Dockerfile")
	if err := os.WriteFile(target, []byte("# mine\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	t.Chdir(dir)

	// No --local-only: that flag already skips the remote, so a test
	// that sets it cannot catch this.
	o := initOpts{
		name: "svc", runtimeID: "go-service", owner: "o", yes: true,
		skipTidy:  true,
		overwrite: map[string]bool{"Dockerfile": true},
	}
	if err := runInit(o); err != nil {
		t.Fatal(err)
	}
	if called {
		t.Error("--overwrite reached setupRemote, which creates a GitHub repository")
	}

	got, err := os.ReadFile(target)
	if err != nil {
		t.Fatal(err)
	}
	if string(got) == "# mine\n" {
		t.Error("--overwrite Dockerfile did not rewrite it")
	}
}

// serviceSubdirOf answers where a service sits within its repository,
// which is what --overwrite uses in place of --parent-repo. Getting it
// wrong rendered WORKDIR /repo/. and failed the Docker build on a
// package.json that was never missing.
func TestServiceSubdirOf(t *testing.T) {
	repo := t.TempDir()
	svc := filepath.Join(repo, "services", "web")
	if err := os.MkdirAll(svc, 0o755); err != nil {
		t.Fatal(err)
	}
	withConfig := filepath.Join(svc, configName)
	if err := os.WriteFile(withConfig, []byte("name: web\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	bare := filepath.Join(repo, "services", "nocfg")
	if err := os.MkdirAll(bare, 0o755); err != nil {
		t.Fatal(err)
	}
	// A single-service repo: the service IS the root.
	if err := os.WriteFile(filepath.Join(repo, configName), []byte("name: solo\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	for _, tc := range []struct{ name, root, wd, want string }{
		{"monorepo service", repo, svc, "services/web"},
		{"repo root is the service", repo, repo, ""},
		{"directory holds no service", repo, bare, ""},
		{"not in a repository", "", svc, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := serviceSubdirOf(tc.root, tc.wd); got != tc.want {
				t.Errorf("serviceSubdirOf = %q, want %q", got, tc.want)
			}
		})
	}
}

func TestOverwriteRewritesOnlyTheNamedFiles(t *testing.T) {
	dir := t.TempDir()
	mine := filepath.Join(dir, "main.go")
	keep := filepath.Join(dir, "server.go")
	for _, p := range []string{mine, keep} {
		if err := os.WriteFile(p, []byte("// mine\n"), 0o644); err != nil {
			t.Fatal(err)
		}
	}

	o := initOpts{
		name: "svc", runtimeID: "go-service",
		owner: "o", localOnly: true, yes: true, skipTidy: true,
		overwrite: map[string]bool{"main.go": true},
	}
	c := config.Defaults()
	c.Name, c.Team, c.Runtime = o.name, defaultTeam, o.runtimeID
	c.Image = config.Image{Repository: "ghcr.io/o/svc"}
	if err := c.Complete(); err != nil {
		t.Fatal(err)
	}
	r, err := runtime.Get(o.runtimeID)
	if err != nil {
		t.Fatal(err)
	}
	if err := setupLocal(o, &c, r, dir); err != nil {
		t.Fatal(err)
	}

	got, _ := os.ReadFile(mine)
	if string(got) == "// mine\n" {
		t.Error("--overwrite main.go did not rewrite it")
	}
	untouched, _ := os.ReadFile(keep)
	if string(untouched) != "// mine\n" {
		t.Error("--overwrite main.go rewrote server.go, which it did not name")
	}
}

// Without --force nothing existing is touched, which is the default a
// re-run depends on.
func TestWithoutOverwriteExistingFilesSurvive(t *testing.T) {
	dir := t.TempDir()
	mine := filepath.Join(dir, "main.go")
	if err := os.WriteFile(mine, []byte("// mine\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	o := initOpts{
		name: "svc", runtimeID: "go-service",
		owner: "o", localOnly: true, yes: true, skipTidy: true,
	}
	c := config.Defaults()
	c.Name, c.Team, c.Runtime = o.name, defaultTeam, o.runtimeID
	c.Image = config.Image{Repository: "ghcr.io/o/svc"}
	if err := c.Complete(); err != nil {
		t.Fatal(err)
	}
	r, _ := runtime.Get(o.runtimeID)
	if err := setupLocal(o, &c, r, dir); err != nil {
		t.Fatal(err)
	}
	if got, _ := os.ReadFile(mine); string(got) != "// mine\n" {
		t.Error("a re-run without --overwrite clobbered an existing file")
	}
}

// init and `render --out deploy` must agree on where manifests go.
// init used to write them flat, so the first render moved every file -
// and the next-steps text had to describe a rename ("copy deploy/*.yaml
// into the homelab repo AS <name>/") instead of a copy.
func TestInitWritesManifestsWhereRenderDoes(t *testing.T) {
	dir := t.TempDir()
	o := initOpts{
		name: "svc", runtimeID: "go-service",
		owner: "o", localOnly: true, yes: true, skipTidy: true,
	}
	c := config.Defaults()
	c.Name, c.Team, c.Runtime = o.name, defaultTeam, o.runtimeID
	c.Image = config.Image{Repository: "ghcr.io/o/svc"}
	if err := c.Complete(); err != nil {
		t.Fatal(err)
	}
	r, _ := runtime.Get(o.runtimeID)
	if err := setupLocal(o, &c, r, dir); err != nil {
		t.Fatal(err)
	}

	// Nested under the service name, which is the directory the app
	// occupies in the homelab repo - so the copy is `cp -r`.
	if _, err := os.Stat(filepath.Join(dir, "deploy", "svc", "deployment.yaml")); err != nil {
		t.Errorf("deploy/svc/deployment.yaml missing: %v", err)
	}
	// Not flat beside it.
	if _, err := os.Stat(filepath.Join(dir, "deploy", "deployment.yaml")); err == nil {
		t.Error("a manifest was written flat into deploy/, where render would not put it")
	}
	// argocd.json sits WITH the manifests, unlike the per-service Argo
	// Application it replaced: the ApplicationSet's files generator globs
	// */argocd.json in the homelab repo, so it has to travel with the
	// directory rather than sit above it.
	if _, err := os.Stat(filepath.Join(dir, "deploy", "svc", render.AppEntryFile)); err != nil {
		t.Errorf("deploy/svc/%s missing: %v", render.AppEntryFile, err)
	}
	// And the file it replaced is gone. Leaving it behind would mean two
	// things claiming to define the Application, with the stale one still
	// being applied by app-of-apps.
	if _, err := os.Stat(filepath.Join(dir, "deploy", "_argocd-application.yaml")); err == nil {
		t.Error("init still writes _argocd-application.yaml, which the ApplicationSet replaced")
	}
}

// --overwrite may rewrite anything init writes, including files another
// command also maintains: init renders manifests with render.All and
// generates api/ with the runtime's Generate, so rewriting either
// re-runs the code that owns it rather than reimplementing it.
// Ownership is the module's, not the command's.
//
// What it refuses is content a template cannot restate.
func TestOverwriteRefusesOnlyWhatATemplateCannotRestate(t *testing.T) {
	// This drives the real cobra command rather than an initOpts, so it
	// takes the owner from the environment as any non-interactive caller
	// does. Without it the test depends on whether `gh` happens to be
	// authenticated on the machine running it - which is true on a
	// developer's laptop and false on a CI runner.
	t.Setenv(ownerEnv, "o")

	run := func(arg string) error {
		dir := t.TempDir()
		cmd := initCmd()
		cmd.SetArgs([]string{"svc", "--local-only", "--yes", "--overwrite", arg})
		cmd.SetOut(io.Discard)
		cmd.SetErr(io.Discard)
		wd, _ := os.Getwd()
		os.Chdir(dir)
		defer os.Chdir(wd)
		return cmd.Execute()
	}

	for _, arg := range []string{
		"config.yaml", // the source everything derives from
		"openapi.yml", // the other source
		"go.mod",      // the toolchain's, maintained by `go mod tidy`
		"server.go",   // the seam a service replaces on purpose
		"mian.go",     // a typo
	} {
		if err := run(arg); err == nil {
			t.Errorf("--overwrite %s was accepted", arg)
		} else if !strings.Contains(err.Error(), "not scaffolding") {
			t.Errorf("--overwrite %s: %v", arg, err)
		}
	}

	// Accepted, because init writes these with the same functions the
	// commands that own them use.
	for _, arg := range []string{"deploy/svc/deployment.yaml", "api/client.go", "main.go"} {
		if err := run(arg); err != nil && strings.Contains(err.Error(), "not scaffolding") {
			t.Errorf("--overwrite %s was refused; init writes it with the owning module's code", arg)
		}
	}
}

// The flag's argument is cleaned to the form put looks up. Storing the
// raw string meant `--overwrite ./main.go` passed validation and then
// matched nothing: the file was reported as "kept", having been asked
// for explicitly.
func TestOverwriteNormalisesItsArgument(t *testing.T) {
	for _, spelling := range []string{"main.go", "./main.go"} {
		dir := t.TempDir()
		mine := filepath.Join(dir, "main.go")
		if err := os.WriteFile(mine, []byte("// mine\n"), 0o644); err != nil {
			t.Fatal(err)
		}

		o := initOpts{
			name: "svc", runtimeID: "go-service",
			owner: "o", localOnly: true, yes: true, skipTidy: true,
			overwrite: map[string]bool{filepath.ToSlash(filepath.Clean(spelling)): true},
		}
		c := config.Defaults()
		c.Name, c.Team, c.Runtime = o.name, defaultTeam, o.runtimeID
		c.Image = config.Image{Repository: "ghcr.io/o/svc"}
		if err := c.Complete(); err != nil {
			t.Fatal(err)
		}
		r, _ := runtime.Get(o.runtimeID)
		if err := setupLocal(o, &c, r, dir); err != nil {
			t.Fatal(err)
		}
		if got, _ := os.ReadFile(mine); string(got) == "// mine\n" {
			t.Errorf("--overwrite %s did not rewrite main.go", spelling)
		}
	}
}

// A registry path must be lowercase; a GitHub owner need not be. While
// --owner defaulted to a lowercase literal these were the same string,
// so nothing noticed they are different rules. Reading the owner from gh
// makes "ChristopherScot" real, and ghcr.io/ChristopherScot/svc fails at
// docker push in CI - after init, render and the whole build succeeded.
func TestImagePathIsLowercasedIndependentlyOfTheOwner(t *testing.T) {
	for _, owner := range []string{"ChristopherScot", "christopherscot", "MixedCase"} {
		c, err := buildConfig(initOpts{name: "svc", owner: owner, runtimeID: "go-service"})
		if err != nil {
			t.Fatalf("owner %q: %v", owner, err)
		}
		if got := c.Image.Repository; got != strings.ToLower(got) {
			t.Errorf("owner %q produced image %q, which a registry rejects", owner, got)
		}
	}
	// And the monorepo path, which builds the string separately.
	c, err := buildConfig(initOpts{name: "svc", owner: "ChristopherScot", parentRepo: "MyRepo", runtimeID: "go-service"})
	if err != nil {
		t.Fatal(err)
	}
	if got := c.Image.Repository; got != strings.ToLower(got) {
		t.Errorf("monorepo image %q is not lowercase", got)
	}
}

// The owner decides the GitHub repo, the image path and the module path,
// so it is asked for rather than defaulted. These are the two paths that
// must not reach a prompt: an explicit flag and an exported env var.
//
// The third path - that --yes and --dry-run return instead of waiting to
// be typed at - is NOT tested here, and a test in this process cannot
// test it. `go test` gives the binary a closed stdin, so the prompt's
// ReadString returns EOF immediately: deleting the `o.yes || o.dryRun`
// branch from resolveOwner entirely leaves this file green. The
// assertion that used to sit here spawned the real resolveOwner under a
// 10s deadline, which could only ever catch something ELSE being slow -
// and did, when the gh api call it makes timed out on CI and failed a
// release with "blocked on input", naming a cause that was not there.
//
// Covering it for real needs seams: ghLogin faked so no subprocess runs,
// and the prompt's reader injected so stdin can be made to block.
func TestOwnerResolutionOrder(t *testing.T) {
	t.Setenv(ownerEnv, "from-env")

	if got, err := resolveOwner(initOpts{owner: "from-flag"}); err != nil || got != "from-flag" {
		t.Errorf("flag should win: got %q, %v", got, err)
	}
	if got, err := resolveOwner(initOpts{}); err != nil || got != "from-env" {
		t.Errorf("env should be used when no flag: got %q, %v", got, err)
	}
}

// A trusted publisher is configured against the REPOSITORY, which is the
// parent in a monorepo and the service's own repo otherwise. Getting
// this wrong prints a command naming a repository that does not exist,
// and the failure is an opaque npm error rather than anything about
// repositories.
func TestPublishRepoNamesTheRepositoryNotTheService(t *testing.T) {
	if got := publishRepo(initOpts{name: "widget", parentRepo: "shop"}); got != "shop" {
		t.Errorf("monorepo: publishRepo = %q, want shop", got)
	}
	if got := publishRepo(initOpts{name: "gadget"}); got != "gadget" {
		t.Errorf("standalone: publishRepo = %q, want gadget", got)
	}
}

// The publish workflow is at the repository root in both layouts,
// because one file covers every client in the repo and npm fixes the
// filename at setup.
func TestPublishWorkflowPathIsTheRepoRoot(t *testing.T) {
	if got := publishWorkflowPath(initOpts{name: "widget", parentRepo: "shop"}); got != "../../.github/workflows/publish.yaml" {
		t.Errorf("monorepo: %q", got)
	}
	if got := publishWorkflowPath(initOpts{name: "gadget"}); got != ".github/workflows/publish.yaml" {
		t.Errorf("standalone: %q", got)
	}
}

// npm's trusted publishing compares every field literally, and the
// organization is the one that bites: GitHub's OIDC token carries the
// canonical casing (ChristopherScot), so a configuration created with a
// lowercased owner never matches and every publish 404s with a message
// about the package rather than the owner.
//
// The npm SCOPE is the opposite - npm rejects uppercase there - so the
// two cannot simply share a value, which is exactly how they drift.
func TestTrustCommandKeepsRepoCasingAndLowercasesOnlyTheScope(t *testing.T) {
	var out bytes.Buffer
	printTrustCommand(&out, initOpts{name: "widget", owner: "ChristopherScot", parentRepo: "shop"}, "widget")

	got := out.String()
	if !strings.Contains(got, "--repo ChristopherScot/shop") {
		t.Errorf("repo lost GitHub's casing, which npm compares literally:\n%s", got)
	}
	if !strings.Contains(got, "@christopherscot/widget-client") {
		t.Errorf("npm scope is not lowercased, which npm rejects:\n%s", got)
	}
}

// Every homelabctl command this tool prints has to be one a user can run.
//
// printNext told people to run `homelabctl vault config.yaml --apply`
// for a long time. vaultCmd is cobra.NoArgs, so that fails with
// `unknown command "config.yaml"`. The same wrong string was also baked
// into the generated header in vaultCommands - two copies, both wrong,
// neither checked by anything.
//
// Runs the printed command's arguments through the real command tree
// rather than matching text: the bug was an arity mismatch, and only
// cobra knows the arity.
func TestPrintedCommandsAreRunnable(t *testing.T) {
	var buf bytes.Buffer
	stdout := os.Stdout
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	os.Stdout = w

	c := config.Defaults()
	c.Name = "svc"
	c.Team = "platform"
	c.Runtime = "go-service"
	c.Spec = true
	printNext(initOpts{name: "svc", owner: "Example"}, &c, "svc", runtime.Artifacts{Deployable: true})

	w.Close()
	os.Stdout = stdout
	if _, err := buf.ReadFrom(r); err != nil {
		t.Fatal(err)
	}

	root := rootCmd()
	for _, line := range strings.Split(buf.String(), "\n") {
		line = strings.TrimSpace(line)
		rest, ok := strings.CutPrefix(line, "homelabctl ")
		if !ok {
			continue
		}
		args := strings.Fields(rest)
		// Only the flagless prefix: resolving the subcommand is what
		// catches an argument cobra would reject as a subcommand name.
		var positional []string
		for _, a := range args {
			if strings.HasPrefix(a, "-") {
				break
			}
			positional = append(positional, a)
		}
		cmd, remaining, err := root.Find(positional)
		if err != nil {
			t.Errorf("printed %q, which does not resolve: %v", line, err)
			continue
		}
		if cmd.Args == nil {
			continue
		}
		if err := cmd.Args(cmd, remaining); err != nil {
			t.Errorf("printed %q, but %s rejects those arguments: %v",
				line, cmd.Name(), err)
		}
	}
}

// kustomization.yaml and argocd.json are computed from config.yaml with
// nothing of the author's in them, so init rewrites them on every run.
//
// They used to fall under the "skip what already exists" rule that
// protects a service's source. That rule is right for server.go and
// wrong for these: kustomization.yaml LISTS the other files, so a
// re-run that wrote a new manifest kept a resources: block that did not
// mention it. The manifest was committed, visible in the diff, and
// never applied - argocd.json is the same shape, carrying a repoURL
// that goes stale the same way.
func TestInitRewritesDerivedFiles(t *testing.T) {
	for _, name := range []string{"kustomization.yaml", "argocd.json"} {
		if !derived(filepath.Join("deploy", "svc", name)) {
			t.Errorf("%s is not treated as derived, so a re-run keeps a stale copy", name)
		}
	}
	// Everything a service owns must still be protected, or a re-run
	// silently reverts the author's work.
	for _, name := range []string{
		"server.go", "main.go", "config.yaml", "openapi.yml",
		filepath.Join("deploy", "svc", "deployment.yaml"),
		filepath.Join("deploy", "svc", "manifests", "db.yaml"),
	} {
		if derived(name) {
			t.Errorf("%s would be rewritten on a re-run, discarding edits", name)
		}
	}
}

// --parent-repo identifies the repo by its REMOTE, not by the name of
// the directory it happens to sit in.
//
// Comparing filepath.Base(root) assumed the checkout is named after the
// repo. Clone it anywhere else - a worktree, a CI checkout, or just
// `git clone <url> work` - and init decided it was NOT inside the
// parent repo and created one as a subdirectory:
// <repo>/hlx-mono/services/<name>, inside the repo it was standing in.
func TestParentRepoMatchesOnTheRemote(t *testing.T) {
	dir := t.TempDir()
	for _, args := range [][]string{
		{"init", "-q"},
		{"remote", "add", "origin", "https://github.com/o/the-real-name.git"},
	} {
		cmd := exec.Command("git", args...)
		cmd.Dir = dir
		if err := cmd.Run(); err != nil {
			t.Fatalf("git %v: %v", args, err)
		}
	}

	// The directory is NOT named after the repo, which is the case that
	// used to produce a nested copy.
	if !repoNameMatches(dir, "the-real-name") {
		t.Error("a repo whose directory has a different name was not recognised")
	}
	if repoNameMatches(dir, "some-other-repo") {
		t.Error("an unrelated repo name matched")
	}
}

// With no origin, the directory name is still the answer: a repo that
// was never pushed has nothing else to go on.
func TestParentRepoFallsBackToTheDirectory(t *testing.T) {
	dir := t.TempDir()
	cmd := exec.Command("git", "init", "-q")
	cmd.Dir = dir
	if err := cmd.Run(); err != nil {
		t.Fatal(err)
	}
	if !repoNameMatches(dir, filepath.Base(dir)) {
		t.Error("a remoteless repo did not fall back to its directory name")
	}
}

// scaffold_test.go must stay overwritable.
//
// It is the delivery path for a fix to the scaffolded tests: without
// it, a service scaffolded last month never receives one, which is the
// gap that left a live service's server.go without client logging for
// three versions. A service's OWN tests belong in a file it names, and
// nothing here touches those.
func TestScaffoldTestsCanBeOverwritten(t *testing.T) {
	if !overwritable("scaffold_test.go") {
		t.Error("scaffold_test.go is refused, so a fix to the scaffolded tests " +
			"cannot reach a service that already exists")
	}
}

// A re-run must not change what the service IS.
//
// --runtime carries a default that is right for a new service and wrong
// for every re-run, and nothing read back what was already there. In a
// node-service `--overwrite Makefile` replaced an npm Makefile with a
// go one; in a go-cli - which writes no config.yaml, so nothing on disk
// said what it was - it scaffolded an entire second service on top:
// api/, clients/, deploy/, Dockerfile, openapi.yml, server.go.
func TestARerunDoesNotChangeTheRuntime(t *testing.T) {
	for _, tc := range []struct{ runtime, keeps string }{
		{"node-service", "npm"},
		{"go-cli", "ARGS"},
		{"go-tui", "ARGS"},
		{"go-mobile", "apk"},
	} {
		t.Run(tc.runtime, func(t *testing.T) {
			dir := t.TempDir()
			t.Chdir(dir)

			o := initOpts{
				name: "svc", owner: "o", runtimeID: tc.runtime, runtimeGiven: true,
				noSpec: true, localOnly: true, yes: true,
			}
			if err := runInit(o); err != nil {
				t.Fatal(err)
			}
			before := ls(t, dir)

			// The command a maintainer runs to pick up a template
			// change. No --runtime, so the flag holds its default.
			again := o
			again.runtimeID, again.runtimeGiven = "go-service", false
			again.overwrite = map[string]bool{"Makefile": true}
			if err := runInit(again); err != nil {
				t.Fatal(err)
			}

			for _, unwanted := range []string{"openapi.yml", "server.go", "Dockerfile", "api", "deploy"} {
				if !before[unwanted] {
					if _, err := os.Stat(filepath.Join(dir, unwanted)); err == nil {
						t.Errorf("the re-run scaffolded a go-service on top: %s appeared", unwanted)
					}
				}
			}

			body, err := os.ReadFile("Makefile")
			if err != nil {
				t.Fatal(err)
			}
			if !strings.Contains(string(body), tc.keeps) {
				t.Errorf("Makefile is no longer a %s one (wanted %q):\n%s",
					tc.runtime, tc.keeps, body)
			}
		})
	}
}

func ls(t *testing.T, dir string) map[string]bool {
	t.Helper()
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	out := map[string]bool{}
	for _, e := range entries {
		out[e.Name()] = true
	}
	return out
}

func TestARerunKeepsTheRuntimeFromConfig(t *testing.T) {
	dir := t.TempDir()
	t.Chdir(dir)

	o := initOpts{
		name: "svc", owner: "o", runtimeID: "node-service",
		noSpec: true, localOnly: true, yes: true,
	}
	if err := runInit(o); err != nil {
		t.Fatal(err)
	}
	first, err := os.ReadFile("Makefile")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(first), "npm") {
		t.Fatalf("a node-service Makefile should drive npm:\n%s", first)
	}

	// The same command a maintainer runs to pick up a template change,
	// without repeating --runtime. The default is go-service.
	again := o
	again.runtimeID = "go-service"
	again.overwrite = map[string]bool{"Makefile": true}
	if err := runInit(again); err != nil {
		t.Fatal(err)
	}

	after, err := os.ReadFile("Makefile")
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(after), "go build") {
		t.Errorf("the re-run used the flag's default runtime and rewrote a "+
			"node service with the go template:\n%s", after)
	}
	if !strings.Contains(string(after), "npm") {
		t.Errorf("Makefile is no longer a node-service one:\n%s", after)
	}
}

// render refreshes config.schema.json, not just the manifests.
//
// The schema is a cache of a constant compiled into this binary, and it
// used to be written only by init. So a field added to config.yaml
// passed locally - the CLI validates against the compiled Schema - and
// was rejected in CI, which validates against the committed file. The
// visible failure was a Docker Hub 401 three steps later, because
// `homelabctl image` exited quietly and the image name came out empty.
func TestRenderRefreshesAStaleSchema(t *testing.T) {
	dir := t.TempDir()
	o := initOpts{
		name: "svc", runtimeID: "go-service",
		owner: "o", localOnly: true, yes: true, skipTidy: true,
	}
	c := config.Defaults()
	c.Name, c.Team, c.Runtime = o.name, defaultTeam, o.runtimeID
	c.Image = config.Image{Repository: "ghcr.io/o/svc"}
	if err := c.Complete(); err != nil {
		t.Fatal(err)
	}
	r, _ := runtime.Get(o.runtimeID)
	if err := setupLocal(o, &c, r, dir); err != nil {
		t.Fatal(err)
	}

	schema := filepath.Join(dir, config.SchemaFileName)
	if err := os.WriteFile(schema, []byte(`{"stale":true}`), 0o644); err != nil {
		t.Fatal(err)
	}

	t.Chdir(dir)
	if err := runRender(renderOpts{cfgPath: "config.yaml"}); err != nil {
		t.Fatal(err)
	}

	got, err := os.ReadFile(schema)
	if err != nil {
		t.Fatal(err)
	}
	if string(got) != config.Schema {
		t.Error("render left a stale schema: the CLI would accept a config CI rejects")
	}
}

// --overwrite replaces a file the service may have edited, so it has to
// say what is being lost and get a yes for it. It printed nothing and
// asked nothing: pokedex-web's Dockerfile lost its
// `COPY ... dist/assets ./assets` to a template regen that way, and the
// pod crashlooped 1805 times over a week while the previous ReplicaSet
// kept serving, so nothing paged.
//
// Driven with yes:false and no stdin, which is what a refusal looks
// like: the read returns EOF, that is not "y", and the file survives.
func TestOverwriteWithoutConfirmationLeavesTheFileAlone(t *testing.T) {
	dir := t.TempDir()
	mine := filepath.Join(dir, "main.go")
	const body = "// mine, and not what the template would write\n"
	if err := os.WriteFile(mine, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}

	o := initOpts{
		name: "svc", runtimeID: "go-service",
		owner: "o", localOnly: true, skipTidy: true,
		overwrite: map[string]bool{"main.go": true},
	}
	c := config.Defaults()
	c.Name, c.Team, c.Runtime = o.name, defaultTeam, o.runtimeID
	c.Image = config.Image{Repository: "ghcr.io/o/svc"}
	if err := c.Complete(); err != nil {
		t.Fatal(err)
	}
	r, err := runtime.Get(o.runtimeID)
	if err != nil {
		t.Fatal(err)
	}

	err = setupLocal(o, &c, r, dir)
	if err == nil {
		t.Fatal("an unconfirmed --overwrite succeeded; it must abort")
	}
	if !strings.Contains(err.Error(), "main.go") {
		t.Errorf("abort should name the file it stopped at, got %v", err)
	}
	if got, _ := os.ReadFile(mine); string(got) != body {
		t.Error("file was rewritten despite the overwrite not being confirmed")
	}
}

// Identical content is a no-op, not a question: a service that has not
// diverged from the template should not be prompted about a rewrite that
// changes nothing.
func TestOverwriteOfUnchangedContentAsksNothing(t *testing.T) {
	dir := t.TempDir()

	o := initOpts{
		name: "svc", runtimeID: "go-service",
		owner: "o", localOnly: true, yes: true, skipTidy: true,
	}
	c := config.Defaults()
	c.Name, c.Team, c.Runtime = o.name, defaultTeam, o.runtimeID
	c.Image = config.Image{Repository: "ghcr.io/o/svc"}
	if err := c.Complete(); err != nil {
		t.Fatal(err)
	}
	r, err := runtime.Get(o.runtimeID)
	if err != nil {
		t.Fatal(err)
	}
	// First run scaffolds everything.
	if err := setupLocal(o, &c, r, dir); err != nil {
		t.Fatal(err)
	}
	// Second run names a file for overwrite whose content is unchanged.
	// With yes:false this would block on a prompt if one were asked.
	o.overwrite = map[string]bool{"main.go": true}
	o.yes = false
	if err := setupLocal(o, &c, r, dir); err != nil {
		t.Fatalf("rewriting identical content should not prompt or fail: %v", err)
	}
}
