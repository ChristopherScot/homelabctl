package main

import (
	"fmt"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"strings"
	"unicode/utf8"

	"github.com/ChristopherScot/homelabctl/internal/config"
	"github.com/ChristopherScot/homelabctl/internal/render"
)

// configName is the file every command works from.
const configName = "config.yaml"

// findConfig locates the service's config.yaml by walking up from the
// working directory, the way git finds .git.
//
// Commands used to read "config.yaml" relative to the working
// directory, so `homelabctl render` from api/ or deploy/ failed with
// "open config.yaml: no such file or directory" - a message about a
// file that exists two directories up. A tool that operates on a repo
// should work anywhere inside it.
//
// It stops at a filesystem boundary rather than walking to /: reaching
// the root would find someone else's config.yaml in a home directory
// and act on the wrong service.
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

// findUpwards walks up from the working directory looking for name,
// stopping at the repository boundary. It returns the path found (empty
// when there is none) and the directory the search started from, so a
// caller can name it in its own not-found message.
//
// Shared rather than reimplemented per command, because the stopping
// rule is the part that matters and the part that gets forgotten:
// walking all the way to / finds someone else's file in a home
// directory and acts on it. A second copy of this loop written without
// the .git check did exactly that.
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

		// A repository boundary is as far up as a service can be. Going
		// past it would pick up an unrelated file.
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

// repoRoot is the directory holding .git, walking up from the working
// directory. Empty when there is none.
//
// Used to tell "I am inside the repo already" from "I need to descend
// into it", which --parent-repo previously answered by comparing the
// working directory's BASENAME to the repo name. That is only right in
// the repo root: from services/alpha the basename is alpha, so init
// descended anyway and produced services/alpha/<repo>/services/<name>.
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

// DeployDirName is the directory a service's rendered manifests live
// in, relative to its config.yaml.
//
// One constant because seven places used to spell it, and they agreed
// only by coincidence.
const DeployDirName = "deploy"

// deployDir is where a service's rendered manifests go.
//
// render writes here, diff compares here, init scaffolds here, and
// gitSource derives the repo-relative form of this same path for
// argocd.json. Four callers that must agree about one layout decision,
// which was encoded separately in each of them.
//
// The agreement was accidental: gitSource computed <git-prefix>/deploy
// while render wrote to <config-dir>/deploy/<name>, and those coincide
// only because the config sits at the git prefix. --out could break it
// at any time - manifests written to one place, argocd.json telling
// Argo to look in another. Renders fine, PR opens, Argo syncs an empty
// path.
func deployDir(cfgPath string, c *config.Config) string {
	return filepath.Join(filepath.Dir(cfgPath), DeployDirName, c.Name)
}

// gitSource reports where a service's manifests live, as Argo must fetch
// them: the repository its working tree came from, and the deploy
// directory within it.
//
// Read from git rather than derived from config, because it is a fact
// about the checkout rather than about the service. go.mod would answer
// it for a Go service and not for a Node one; the origin remote answers
// it for both.
//
// Everything is zero when the service is not in a repo with an origin -
// a scaffold that has not been pushed. The ApplicationSet skips an entry
// with no repoURL rather than pointing Argo at nothing.
func gitSource(cfgPath string) render.Source {
	dir := filepath.Dir(cfgPath)

	out, err := exec.Command("git", "-C", dir, "remote", "get-url", "origin").Output()
	if err != nil {
		return render.Source{}
	}
	url := strings.TrimSpace(string(out))
	// Normalise to the https form Argo stores, so an Application created
	// from an ssh remote does not look different from an https one and
	// register as drift.
	url = strings.TrimSuffix(url, ".git")
	if rest, ok := strings.CutPrefix(url, "git@github.com:"); ok {
		url = "https://github.com/" + rest
	}

	// The service's own directory inside the repo, plus the deploy
	// directory render writes into.
	prefix, err := exec.Command("git", "-C", dir, "rev-parse", "--show-prefix").Output()
	if err != nil {
		return render.Source{}
	}
	return render.Source{
		RepoURL: url,
		Path:    path.Join(strings.TrimSpace(string(prefix)), DeployDirName),
	}
}

// withServiceFiles reads the files the config names in the service
// directory - its manifests, keyed by the name the config used, and its
// waking page - so render can copy them.
//
// Separate from gitSource, and applied after it, because the two answer
// different questions and fail independently: gitSource returns a zero
// Source for a scaffold with no origin remote, and a service's own
// manifests must still render there. Folding this in would make a
// missing remote silently drop a database.
func withServiceFiles(src render.Source, c *config.Config, cfgPath string) (render.Source, error) {
	dir := filepath.Dir(cfgPath)
	if s := c.ScaleToZero; s != nil && s.WakingPage != "" {
		b, err := os.ReadFile(filepath.Join(dir, s.WakingPage))
		if err != nil {
			return src, fmt.Errorf("scaleToZero.wakingPage: %w", err)
		}
		// A ConfigMap's data holds UTF-8 text; anything else would be
		// written as !!binary and no longer served as this file.
		if !utf8.Valid(b) {
			return src, fmt.Errorf("scaleToZero.wakingPage: %s is not UTF-8; save it as UTF-8", s.WakingPage)
		}
		src.WakingPage = string(b)
	}
	if len(c.Manifests) == 0 {
		return src, nil
	}
	src.Manifests = make(map[string]string, len(c.Manifests))
	for _, name := range c.Manifests {
		// Base name only: these are listed in kustomization.yaml, which
		// Argo reads from the deploy directory, so a path that climbs out
		// of it renders a resources: entry Argo cannot resolve.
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
