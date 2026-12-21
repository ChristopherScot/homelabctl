package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"

	"github.com/ChristopherScot/homelabctl/internal/config"
	"github.com/ChristopherScot/homelabctl/internal/runtime"
	"github.com/ChristopherScot/oapi-gen/apiclient"
	"github.com/spf13/cobra"
	"gopkg.in/yaml.v3"
)

// regen is the one command to run after editing openapi.yml.
//
// Before it existed, a spec change meant remembering `go generate`, then
// `go mod tidy`, then the client generator with its pinned version,
// then hand-editing the version in two more files - and
// `homelabctl check` existed partly to catch the steps people forgot.
// Running them is cheaper than checking whether they were run.
func regenCmd() *cobra.Command {
	var check bool
	cmd := &cobra.Command{
		Use:   "regen",
		Short: "create a missing API spec and refresh generated files",
		Long: "With spec enabled, create a starter openapi.yml if missing.\n" +
			"Keep existing specs and handwritten handlers intact. Go services\n" +
			"regenerate their server interface and clients. Node services keep\n" +
			"handwritten routes and refresh their npm lockfile.\n\n" +
			"--check reports a missing spec or stale template files without\n" +
			"writing files, running generators or updating dependencies.",
		Args: cobra.NoArgs,
		RunE: func(*cobra.Command, []string) error {
			path, err := findConfig()
			if err != nil {
				return err
			}
			return runRegen(path, check)
		},
	}
	cmd.Flags().BoolVar(&check, "check", false, "report what is stale instead of regenerating")
	return cmd
}

func runRegen(cfgPath string, checkOnly bool) error {
	c, err := config.Load(cfgPath)
	if err != nil {
		return err
	}
	dir := filepath.Dir(cfgPath)

	// A specless service generates nothing, so there is nothing here to
	// be stale. Saying so beats failing on a missing openapi.yml, which
	// reads like a setup mistake rather than a deliberate choice - and
	// CI runs this on every service.
	if !c.Spec {
		fmt.Println("nothing to regenerate:", c.Name, "is built without a spec (spec: false)")
		return nil
	}

	r, err := runtime.Get(c.Runtime)
	if err != nil {
		return err
	}

	version, err := specVersion(dir)
	missing := errors.Is(err, os.ErrNotExist)
	if missing {
		if checkOnly {
			return fmt.Errorf("openapi.yml is missing - run `homelabctl regen` to create it")
		}
		version = runtime.InitialSpecVersion
	} else if err != nil {
		return err
	}

	// Rewrite the files the TEMPLATES own, not just the ones ogen writes.
	//
	// regen used to run the generate commands and stop, so a fix to a
	// client template reached new services and never existing ones - the
	// only way to pick it up was to know that `init --overwrite` also
	// regenerates, which is not what the command is called. A latent bad
	// import in the TypeScript client survived a regen this way.
	//
	// Only SpecFiles: everything else the templates write is the
	// author's to edit, and rewriting server.go or config.yaml here
	// would discard their work.
	// The owner, read from go.mod rather than passed in. It is the npm
	// scope the TypeScript client publishes under, so getting it wrong
	// renders "@/name-client" - a package name npm rejects, discovered at
	// publish time rather than here.
	params := artifactParams(c, ownerFromModule(dir), "")
	params.SpecVersion = version
	// The module path, not a reconstruction of it. RepoURL and RepoName
	// are derived from Module, and a service in a monorepo lives at
	// github.com/owner/repo/services/<name> - rebuilding that from the
	// service name alone produces github.com/owner/<name>, a repository
	// that does not exist. npm's --provenance then rejects the publish
	// for a repository.url that does not match the OIDC claim.
	if m := moduleFromGoMod(dir); m != "" {
		params.Module = m
	}
	// And the canonical casing, from the remote. go.mod is lowercase by
	// convention while GitHub keeps the owner's real spelling, and
	// provenance compares them literally.
	if owner := ownerFromRemote(dir); owner != "" {
		params.Owner = owner
	}
	rendered := map[string]string{}
	for _, f := range r.Artifacts(params).Files {
		rendered[f.Path] = f.Body
	}
	if missing {
		if err := createStarterSpec(dir, rendered["openapi.yml"]); err != nil {
			return err
		}
		fmt.Println("  created: openapi.yml (starter spec, review it against your routes)")
	}

	// A handwritten service can document its routes without owning any
	// generated clients. Leave any files under api/ or clients/ alone.
	if !r.GeneratesClients() {
		if checkOnly {
			fmt.Println("openapi.yml declares version", version)
			return nil
		}
		if err := run(dir, r.Generate(params), r.Lock(params)); err != nil {
			return err
		}
		fmt.Println("refreshed dependencies for", c.Name)
		return nil
	}

	stale, err := syncVersions(dir, version, checkOnly)
	if err != nil {
		return err
	}
	// --check reports from this same comparison rather than one of its
	// own, so the question "is this file current" has one answer. It
	// used to return before reaching here, on a `stale` list built only
	// from the two version strings, and so called a service up to date
	// while the files this tool owns differed from their templates.
	for _, path := range r.SpecFiles() {
		body, ok := rendered[path]
		if !ok {
			continue
		}
		full := filepath.Join(dir, path)
		if old, err := os.ReadFile(full); err == nil && string(old) == body {
			continue
		}
		if checkOnly {
			stale = append(stale, path)
			continue
		}
		if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
			return err
		}
		if err := os.WriteFile(full, []byte(body), 0o644); err != nil {
			return fmt.Errorf("write %s: %w", path, err)
		}
		fmt.Println("  updated:", path)
	}

	if checkOnly {
		if len(stale) == 0 {
			// Names what was compared, because it is not everything.
			// The generated client is the generator's, written by the
			// service's own go:generate, and this returns before the
			// generate step runs - so a client file that is edited or
			// deleted passes here and is caught by CI's `regen` plus
			// `git diff --exit-code`, which does generate.
			fmt.Println("the files this tool writes are up to date with", version)
			fmt.Println("  the generated client is checked by `homelabctl regen`, which runs the generator")
			return nil
		}
		for _, s := range stale {
			fmt.Println("  -", s)
		}
		return fmt.Errorf("%d file(s) out of date - run `homelabctl regen`", len(stale))
	}

	// Files this tool used to write and no longer does. Writing the
	// current list leaves the dropped ones on disk, unmanaged, in a
	// service that was scaffolded before they were dropped.
	//
	// Nil because neither retired name is one this tool renders: it
	// writes api/client.go and api/paging.go through apiclient.Go,
	// and the retired names are generated TESTS, from GoTests, which
	// nothing here calls.
	//
	// If that changes, pass the rendered set as BARE filenames.
	// RemoveRetired keys on those, and this tool's paths carry the
	// "api/" prefix - which does not match, so the file named would
	// be deleted rather than protected. Failing open, and silently.
	removed, err := apiclient.RemoveRetired(filepath.Join(dir, "api"), nil)
	if err != nil {
		return err
	}
	for _, name := range removed {
		fmt.Println("  removed: api/" + name + " (no longer generated)")
	}

	// Generate AFTER the templates, not before.
	//
	// A generator reads config the templates own - openapi-ts.config.ts
	// says where the TypeScript client is written - and a service
	// created before that file existed does not have it yet. Generating
	// first failed on exactly the file this step was about to write,
	// with an error from inside the generator that named neither.
	//
	// Generate and Lock, never Upgrade. Both are deterministic - the
	// same spec and the same manifest give the same output - which is
	// what lets CI run this and fail on a diff. Upgrade belongs to
	// creating a service; running it here would be a red build on any
	// day a dependency published.
	if err := run(dir, r.Generate(params), r.Lock(params)); err != nil {
		return err
	}

	for _, s := range stale {
		fmt.Println("  updated:", s)
	}
	fmt.Println("regenerated from openapi.yml at version", version)
	return nil
}

// openapi.yml belongs to the author from the moment it exists. Even a
// file added between the initial read and this write must survive.
func createStarterSpec(dir, body string) error {
	if body == "" {
		return fmt.Errorf("this runtime has no starter openapi.yml")
	}
	f, err := os.OpenFile(filepath.Join(dir, "openapi.yml"), os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o644)
	if err != nil {
		return err
	}
	_, err = f.WriteString(body)
	return errors.Join(err, f.Close())
}

// A string field would let the YAML decoder coerce numbers to strings.
// Both oapi-gen and the release workflow require an actual YAML string.
type specInfo struct {
	Version any `yaml:"version"`
}

func (i specInfo) version() (string, error) {
	v, ok := i.Version.(string)
	if !ok || v == "" {
		return "", fmt.Errorf("openapi.yml needs a non-empty string at info.version")
	}
	return v, nil
}

// specVersion reads info.version, which is the one version a service has.
func specVersion(dir string) (string, error) {
	b, err := os.ReadFile(filepath.Join(dir, "openapi.yml"))
	if err != nil {
		return "", err
	}
	var spec struct {
		Info specInfo `yaml:"info"`
	}
	if err := yaml.Unmarshal(b, &spec); err != nil {
		return "", fmt.Errorf("parsing openapi.yml: %w", err)
	}
	return spec.Info.version()
}

var goClientVersion = regexp.MustCompile(`(ClientVersion\s*=\s*")[^"]*(")`)

// syncVersions rewrites the versions that cannot be derived at runtime,
// and reports what it changed. The TypeScript client is not among them:
// it reads package.json, so there is nothing there to sync.
func syncVersions(dir, version string, checkOnly bool) ([]string, error) {
	var stale []string

	goClient := filepath.Join(dir, "api", "client.go")
	b, err := os.ReadFile(goClient)
	// A file that is not there is not an error: a service without a
	// spec has no generated client to sync. Anything else - a
	// permission, an I/O failure, a directory where the file should
	// be - is not "nothing to sync" and must not pass for it.
	//
	// Note what does NOT catch a missing api/client.go: the service's
	// own go:generate writes it, so SpecFiles leaves it out
	// deliberately (embedded.go, issue #66) and regen --check's render
	// comparison never looks. CI's regen plus `git diff --exit-code`
	// is what covers that.
	if err != nil && !os.IsNotExist(err) {
		return nil, err
	}
	if err == nil { // if NO error: the file is there and was read
		want := goClientVersion.ReplaceAll(b, []byte("${1}"+version+"${2}"))
		if string(want) != string(b) {
			stale = append(stale, "api/client.go")
			if !checkOnly {
				if err := os.WriteFile(goClient, want, 0o644); err != nil {
					return nil, err
				}
			}
		}
	}

	// clients/ts/, not the service root: that is where the generated
	// TypeScript client lives. It used to be at the root, and when it
	// moved this path did not - so os.ReadFile failed silently and the
	// published package advertised whatever version it was created
	// with, regardless of what the spec said.
	pkgRel := filepath.Join("clients", "ts", "package.json")
	pkgPath := filepath.Join(dir, pkgRel)
	pkg, err := os.ReadFile(pkgPath)
	// Same split as api/client.go, with one difference worth knowing:
	// this file IS in SpecFiles, so a missing one is reported out of
	// date by the render comparison rather than going unnoticed.
	if err != nil && !os.IsNotExist(err) {
		return nil, err
	}
	if err == nil { // if NO error
		updated, changed, err := setPackageVersion(pkg, version)
		if err != nil {
			return nil, err
		}
		if changed {
			stale = append(stale, pkgRel)
			if !checkOnly {
				if err := os.WriteFile(pkgPath, updated, 0o644); err != nil {
					return nil, err
				}
			}
		}
	}
	return stale, nil
}

// setPackageVersion edits the version in place rather than re-marshalling
// the whole file, which would reorder keys and reformat a file a person
// maintains.
func setPackageVersion(b []byte, version string) ([]byte, bool, error) {
	var pkg struct {
		Version string `json:"version"`
	}
	if err := json.Unmarshal(b, &pkg); err != nil {
		return nil, false, fmt.Errorf("parsing package.json: %w", err)
	}
	if pkg.Version == version {
		return b, false, nil
	}
	re := regexp.MustCompile(`("version"\s*:\s*")[^"]*(")`)
	return re.ReplaceAll(b, []byte("${1}"+version+"${2}")), true, nil
}

// moduleFromGoMod is the full module path, which encodes the repository
// and, in a monorepo, the directory within it.
func moduleFromGoMod(dir string) string {
	b, err := os.ReadFile(filepath.Join(dir, "go.mod"))
	if err != nil {
		return ""
	}
	for _, line := range strings.Split(string(b), "\n") {
		line = strings.TrimSpace(line)
		if strings.HasPrefix(line, "module ") {
			return strings.TrimSpace(strings.TrimPrefix(line, "module "))
		}
	}
	return ""
}

// ownerFromRemote reads the owner from the git remote, which carries
// GitHub's canonical casing.
//
// go.mod is conventionally lowercase - Go import paths are compared
// case-insensitively on the module proxy but written lowercase - while
// GitHub preserves the account's real spelling, and npm's provenance
// check compares the two literally. Taking the owner from go.mod alone
// publishes a package whose repository.url can never match.
func ownerFromRemote(dir string) string {
	out, err := exec.Command("git", "-C", dir, "remote", "get-url", "origin").Output()
	if err != nil {
		return ""
	}
	url := strings.TrimSpace(string(out))
	url = strings.TrimSuffix(url, ".git")
	url = strings.TrimPrefix(url, "git@github.com:")
	url = strings.TrimPrefix(url, "https://github.com/")
	if parts := strings.Split(url, "/"); len(parts) >= 2 {
		return parts[0]
	}
	return ""
}

// ownerFromModule reads the GitHub owner out of go.mod.
//
// init knows the owner because it asked; regen has only the service
// directory, and the module path is where init recorded it:
//
//	module github.com/<owner>/<repo>[/services/<name>]
//
// Empty when it cannot be determined, which renders an unscoped package
// name rather than a wrong one.
func ownerFromModule(dir string) string {
	b, err := os.ReadFile(filepath.Join(dir, "go.mod"))
	if err != nil {
		return ""
	}
	for _, line := range strings.Split(string(b), "\n") {
		line = strings.TrimSpace(line)
		if !strings.HasPrefix(line, "module ") {
			continue
		}
		parts := strings.Split(strings.TrimSpace(strings.TrimPrefix(line, "module ")), "/")
		if len(parts) >= 2 {
			return parts[1]
		}
		return ""
	}
	return ""
}
