package main

import (
	"fmt"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"strings"

	"github.com/ChristopherScot/homelabctl/internal/config"
	"github.com/ChristopherScot/homelabctl/internal/render"
)

const configName = "config.yaml"

func findConfig() (string, error) {
	path, start, err := findUpwards(configName)
	if err != nil {
		return "", err
	}
	if path == "" {
		return "", fmt.Errorf("no %s in %s or any parent up to the repository root.\n"+
			"cd into a service directory - the one holding its %s - and run this there",
			configName, start, configName)
	}
	return path, nil
}

// findUpwards checks the repository root before stopping. Outside a checkout
// it can reach the filesystem root. It returns an empty path if the file is
// absent.
func findUpwards(name string) (found, start string, err error) {
	dir, err := os.Getwd()
	if err != nil {
		return "", "", fmt.Errorf("working directory: %w", err)
	}
	start = dir

	for {
		candidate := filepath.Join(dir, name)
		if _, err := os.Stat(candidate); err == nil {
			return candidate, start, nil
		}

		if _, err := os.Stat(filepath.Join(dir, ".git")); err == nil {
			break
		}

		parent := filepath.Dir(dir)
		if parent == dir {
			break
		}
		dir = parent
	}
	return "", start, nil
}

func repoRoot() string {
	dir, err := os.Getwd()
	if err != nil {
		return ""
	}
	for {
		if _, err := os.Stat(filepath.Join(dir, ".git")); err == nil {
			return dir
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			return ""
		}
		dir = parent
	}
}

// DeployDirName is the default output directory relative to config.yaml.
const DeployDirName = "deploy"

// Keep this path in sync with gitSource and render.AppEntry so Argo CD reads
// the directory we write.
func deployDir(cfgPath string, c *config.Config) string {
	return filepath.Join(filepath.Dir(cfgPath), DeployDirName, c.Name)
}

// gitSource returns an empty Source if either Git lookup fails. Local
// rendering can continue, but registration requires a URL.
func gitSource(cfgPath string) render.Source {
	dir := filepath.Dir(cfgPath)

	out, err := exec.Command("git", "-C", dir, "remote", "get-url", "origin").Output()
	if err != nil {
		return render.Source{}
	}
	url := strings.TrimSpace(string(out))
	// Give GitHub SSH and HTTPS checkouts the same URL in argocd.json.
	url = strings.TrimSuffix(url, ".git")
	if rest, ok := strings.CutPrefix(url, "git@github.com:"); ok {
		url = "https://github.com/" + rest
	}

	prefix, err := exec.Command("git", "-C", dir, "rev-parse", "--show-prefix").Output()
	if err != nil {
		return render.Source{}
	}
	return render.Source{
		RepoURL: url,
		Path:    path.Join(strings.TrimSpace(string(prefix)), DeployDirName),
	}
}

// Load these files even without an origin. Omitting a manifest can drop a
// database from the Kustomization.
func withServiceFiles(src render.Source, c *config.Config, cfgPath string) (render.Source, error) {
	dir := filepath.Dir(cfgPath)
	if s := c.ScaleToZero; s != nil && s.WakingPage != "" {
		b, err := os.ReadFile(filepath.Join(dir, s.WakingPage))
		if err != nil {
			return src, fmt.Errorf("scaleToZero.wakingPage: %w", err)
		}
		src.WakingPage = string(b)
	}
	if len(c.Manifests) == 0 {
		return src, nil
	}
	src.Manifests = make(map[string]string, len(c.Manifests))
	for _, name := range c.Manifests {
		if name != filepath.Base(name) {
			return src, fmt.Errorf("manifest %q must be a file in the service directory, not a path", name)
		}
		b, err := os.ReadFile(filepath.Join(dir, name))
		if err != nil {
			return src, fmt.Errorf("manifest %s: %w", name, err)
		}
		src.Manifests[name] = string(b)
	}
	return src, nil
}
