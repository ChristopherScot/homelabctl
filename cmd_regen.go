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

	params := artifactParams(c, ownerFromModule(dir), "")
	params.SpecVersion = version
	// npm checks repository.url for provenance. Preserve the full module path
	// and owner spelling from origin.
	if m := moduleFromGoMod(dir); m != "" {
		params.Module = m
	}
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
	// Matching versions alone can hide a stale generator directive.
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
			fmt.Println("the files this tool writes are up to date with", version)
			fmt.Println("  the generated client is checked by `homelabctl regen`, which runs the generator")
			return nil
		}
		for _, s := range stale {
			fmt.Println("  -", s)
		}
		return fmt.Errorf("%d file(s) out of date - run `homelabctl regen`", len(stale))
	}

	// Remove retired tests only if the generator header proves ownership. If
	// a test returns, pass its filename without the api/ prefix to
	// RemoveRetired.
	removed, err := apiclient.RemoveRetired(filepath.Join(dir, "api"), nil)
	if err != nil {
		return err
	}
	for _, name := range removed {
		fmt.Println("  removed: api/" + name + " (no longer generated)")
	}

	// Write the config before openapi-ts runs. Leave dependency upgrades to
	// init so CI can check for a clean diff.
	if err := run(dir, r.Generate(params), r.Lock(params)); err != nil {
		return err
	}

	for _, s := range stale {
		fmt.Println("  updated:", s)
	}
	fmt.Println("regenerated from openapi.yml at version", version)
	return nil
}

// O_EXCL protects a spec created after the initial read.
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

// Decoding straight into a string would accept numeric YAML versions.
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

// syncVersions reports stale versions in existing clients and updates them
// unless checkOnly is set.
func syncVersions(dir, version string, checkOnly bool) ([]string, error) {
	var stale []string

	goClient := filepath.Join(dir, "api", "client.go")
	b, err := os.ReadFile(goClient)
	// go generate owns api/client.go. Only a full regeneration catches a
	// missing file here.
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

	pkgRel := filepath.Join("clients", "ts", "package.json")
	pkgPath := filepath.Join(dir, pkgRel)
	pkg, err := os.ReadFile(pkgPath)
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

// ownerFromRemote preserves case for the npm repository URL.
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
