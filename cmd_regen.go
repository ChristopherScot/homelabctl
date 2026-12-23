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

// regenCmd refreshes files derived from openapi.yml and runs the dependency
// commands for the service runtime.
func regenCmd() *cobra.Command {
	var check bool
	cmd := &cobra.Command{
		Use:   "regen",
		Short: "create a missing API spec and refresh generated files",
		Long: "With spec enabled, create a starter openapi.yml if missing.\n" +
			"Keep existing specs and handwritten handlers intact. Go services\n" +
			"regenerate their server interface and clients. Node services keep\n" +
			"handwritten routes and refresh their npm lockfile.\n\n" +
			"--check looks for a missing spec, stale templates and client version\n" +
			"mismatches without writing files or running generators.",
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

	// A service can opt out even when an older openapi.yml remains on
	// disk.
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

	// Render templates with the spec's version and the owner's npm scope.
	// Restrict template replacements to SpecFiles so handlers and
	// config.yaml stay intact.
	params := artifactParams(c, ownerFromModule(dir), "")
	params.SpecVersion = version
	// Preserve the full module path. In a monorepo the repository name can
	// differ from the service name, and npm provenance checks
	// repository.url.
	if m := moduleFromGoMod(dir); m != "" {
		params.Module = m
	}
	// Prefer the spelling of the GitHub owner in origin for the provenance
	// check.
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

	// A Node service can document handwritten routes. Refresh its lockfile
	// and leave any old clients alone.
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
	// Use the same comparison for --check and writes. The version strings
	// alone cannot detect a stale generator directive.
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
			// The generator owns the client code. CI runs regen and
			// checks the Git diff to catch changes that version and
			// template checks miss.
			fmt.Println("the files this tool writes are up to date with", version)
			fmt.Println("  the generated client is checked by `homelabctl regen`, which runs the generator")
			return nil
		}
		for _, s := range stale {
			fmt.Println("  -", s)
		}
		return fmt.Errorf("%d file(s) out of date - run `homelabctl regen`", len(stale))
	}

	// Remove retired Go tests only when they carry the generator header.
	// Pass nil because we no longer generate client_test.go or
	// paging_test.go. If either returns, protect it with a bare filename
	// in the second argument. RemoveRetired compares names without the
	// api/ prefix.
	removed, err := apiclient.RemoveRetired(filepath.Join(dir, "api"), nil)
	if err != nil {
		return err
	}
	for _, name := range removed {
		fmt.Println("  removed: api/" + name + " (no longer generated)")
	}

	// Write the templates first so openapi-ts can read its config on an
	// older service. Leave dependency upgrades to init. CI checks for a
	// clean diff after regen.
	if err := run(dir, r.Generate(params), r.Lock(params)); err != nil {
		return err
	}

	for _, s := range stale {
		fmt.Println("  updated:", s)
	}
	fmt.Println("regenerated from openapi.yml at version", version)
	return nil
}

// createStarterSpec uses O_EXCL to protect a spec created between the initial
// read and this write.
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

// Keep the YAML value type so version can reject a number that decoding into a
// string would accept.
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

// specVersion reads info.version from openapi.yml in the service directory.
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

// syncVersions lists existing Go client and npm package files with stale
// versions. Unless checkOnly is set it also updates them. The published
// TypeScript client reads its version from package.json.
func syncVersions(dir, version string, checkOnly bool) ([]string, error) {
	var stale []string

	goClient := filepath.Join(dir, "api", "client.go")
	b, err := os.ReadFile(goClient)
	// Skip absent files but report other read errors. A missing
	// api/client.go also escapes the SpecFiles check because go generate
	// owns it. CI regenerates the file before checking for a diff.
	if err != nil && !os.IsNotExist(err) {
		return nil, err
	}
	if err == nil {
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

	// The TypeScript package lives under clients/ts/ even in a
	// single-service repository.
	pkgRel := filepath.Join("clients", "ts", "package.json")
	pkgPath := filepath.Join(dir, pkgRel)
	pkg, err := os.ReadFile(pkgPath)
	// The SpecFiles comparison catches a missing package.json.
	if err != nil && !os.IsNotExist(err) {
		return nil, err
	}
	if err == nil {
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

// setPackageVersion edits the version text without reformatting the rest of
// package.json.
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

// moduleFromGoMod reads the module path, including any service subdirectory.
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

// ownerFromRemote reads the owner from an origin like git@github.com:owner/repo
// or https://github.com/owner/repo. Keep its spelling for the repository URL
// in package.json.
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

// ownerFromModule takes the second segment of a module path like
// github.com/<owner>/<repo>[/services/<name>]. Return an empty string if that
// segment is missing.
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
