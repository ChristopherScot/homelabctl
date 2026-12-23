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

// findConfig looks for config.yaml in the current directory or a parent. This
// lets callers run commands from a service subdirectory such as api/.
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

// findUpwards returns the nearest matching path and the starting directory. It
// checks the directory containing .git before stopping. Outside a repository
// it can reach the filesystem root. A missing file yields an empty path.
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

		// Stop here to avoid picking up an unrelated config above the
		// repository.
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

// repoRoot finds the nearest ancestor containing .git, including the current
// directory. It returns an empty string if it cannot find one. Init uses the
// root to place a new service even when invoked from a sibling directory.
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

// deployDir returns the service directory shared by init, render, diff and
// check. Keep the layout in sync with gitSource and render.AppEntry so Argo CD
// can locate the same files.
func deployDir(cfgPath string, c *config.Config) string {
	return filepath.Join(filepath.Dir(cfgPath), DeployDirName, c.Name)
}

// gitSource reads origin and the repository-relative deploy directory for
// argocd.json. If either Git lookup fails it returns an empty Source. Local
// rendering can proceed, but register requires a repository URL.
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

	// The renderer appends the service name to this directory.
	prefix, err := exec.Command("git", "-C", dir, "rev-parse", "--show-prefix").Output()
	if err != nil {
		return render.Source{}
	}
	return render.Source{
		RepoURL: url,
		Path:    path.Join(strings.TrimSpace(string(prefix)), DeployDirName),
	}
}

// withServiceFiles adds user manifests and the scale-to-zero waking page to
// src. Load them beside config.yaml even if the checkout has no origin.
// Omitting a manifest can leave a database out of the Kustomization.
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
		// Keep the Kustomization resource path inside the output
		// directory.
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
