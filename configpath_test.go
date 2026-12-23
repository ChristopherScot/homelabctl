package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/ChristopherScot/homelabctl/internal/config"
)

// Run from api/internal to exercise more than one parent directory.
func TestFindConfigWalksUp(t *testing.T) {
	root := t.TempDir()
	if err := os.WriteFile(filepath.Join(root, configName), []byte("name: svc\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	deep := filepath.Join(root, "api", "internal")
	if err := os.MkdirAll(deep, 0o755); err != nil {
		t.Fatal(err)
	}

	wd, _ := os.Getwd()
	defer os.Chdir(wd)
	if err := os.Chdir(deep); err != nil {
		t.Fatal(err)
	}

	got, err := findConfig()
	if err != nil {
		t.Fatalf("findConfig from a subdirectory: %v", err)
	}
	// macOS can reach the same temporary directory through a symlink.
	gotReal, _ := filepath.EvalSymlinks(got)
	wantReal, _ := filepath.EvalSymlinks(filepath.Join(root, configName))
	if gotReal != wantReal {
		t.Errorf("findConfig = %q, want %q", gotReal, wantReal)
	}
}

// An unrelated config.yaml above the checkout must stay out of the search.
func TestFindConfigStopsAtTheRepoRoot(t *testing.T) {
	outer := t.TempDir()
	if err := os.WriteFile(filepath.Join(outer, configName), []byte("name: wrong\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	repo := filepath.Join(outer, "repo")
	if err := os.MkdirAll(filepath.Join(repo, ".git"), 0o755); err != nil {
		t.Fatal(err)
	}

	wd, _ := os.Getwd()
	defer os.Chdir(wd)
	if err := os.Chdir(repo); err != nil {
		t.Fatal(err)
	}

	if got, err := findConfig(); err == nil {
		t.Errorf("findConfig walked past the repo root and found %q", got)
	}
}

func TestFindConfigExplainsItself(t *testing.T) {
	dir := t.TempDir()
	wd, _ := os.Getwd()
	defer os.Chdir(wd)
	if err := os.Chdir(dir); err != nil {
		t.Fatal(err)
	}

	_, err := findConfig()
	if err == nil {
		t.Fatal("findConfig succeeded with no config anywhere")
	}
	for _, want := range []string{configName, "cd into a service directory"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("error does not mention %q: %v", want, err)
		}
	}
}

func TestFindConfigPicksTheNearestServiceInAMonorepo(t *testing.T) {
	repo := t.TempDir()
	if err := os.MkdirAll(filepath.Join(repo, ".git"), 0o755); err != nil {
		t.Fatal(err)
	}
	for _, svc := range []string{"alpha", "beta"} {
		dir := filepath.Join(repo, "services", svc)
		if err := os.MkdirAll(filepath.Join(dir, "api"), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, configName), []byte("name: "+svc+"\n"), 0o644); err != nil {
			t.Fatal(err)
		}
	}

	wd, _ := os.Getwd()
	defer os.Chdir(wd)

	for _, tc := range []struct{ from, want string }{
		{filepath.Join("services", "alpha"), "alpha"},
		{filepath.Join("services", "alpha", "api"), "alpha"},
		{filepath.Join("services", "beta"), "beta"},
		{filepath.Join("services", "beta", "api"), "beta"},
	} {
		if err := os.Chdir(filepath.Join(repo, tc.from)); err != nil {
			t.Fatal(err)
		}
		got, err := findConfig()
		if err != nil {
			t.Errorf("from %s: %v", tc.from, err)
			continue
		}
		body, _ := os.ReadFile(got)
		if !strings.Contains(string(body), "name: "+tc.want) {
			t.Errorf("from %s: found %s, which is not %s's", tc.from, got, tc.want)
		}
	}

	// This repository has no service at its root. Searching downwards
	// could select either sibling.
	if err := os.Chdir(repo); err != nil {
		t.Fatal(err)
	}
	if got, err := findConfig(); err == nil {
		t.Errorf("at the repo root findConfig returned %q, but no service lives there", got)
	}
}

// Init needs the monorepo root even when called from services/alpha/api.
// Checking the current directory name used to create a nested checkout.
func TestRepoRootIsFoundFromAnySubdirectory(t *testing.T) {
	repo := t.TempDir()
	if err := os.MkdirAll(filepath.Join(repo, ".git"), 0o755); err != nil {
		t.Fatal(err)
	}
	deep := filepath.Join(repo, "services", "alpha", "api")
	if err := os.MkdirAll(deep, 0o755); err != nil {
		t.Fatal(err)
	}

	wd, _ := os.Getwd()
	defer os.Chdir(wd)

	want, _ := filepath.EvalSymlinks(repo)
	for _, from := range []string{repo, filepath.Join(repo, "services"), deep} {
		if err := os.Chdir(from); err != nil {
			t.Fatal(err)
		}
		got, _ := filepath.EvalSymlinks(repoRoot())
		if got != want {
			t.Errorf("from %s: repoRoot = %q, want %q", from, got, want)
		}
	}
}

func TestRepoRootIsEmptyOutsideARepository(t *testing.T) {
	dir := t.TempDir()
	wd, _ := os.Getwd()
	defer os.Chdir(wd)
	if err := os.Chdir(dir); err != nil {
		t.Fatal(err)
	}
	if got := repoRoot(); got != "" {
		t.Errorf("repoRoot outside a repository = %q, want empty", got)
	}
}

// Use the same deploy/<name>/ layout at the repository root and in
// services/<name>/.
func TestDeployDirIsOnePlace(t *testing.T) {
	c := config.Defaults()
	c.Name = "svc"

	got := deployDir(filepath.Join("repo", "services", "svc", "config.yaml"), &c)
	want := filepath.Join("repo", "services", "svc", DeployDirName, "svc")
	if got != want {
		t.Errorf("deployDir = %q, want %q", got, want)
	}

	got = deployDir("config.yaml", &c)
	want = filepath.Join(DeployDirName, "svc")
	if got != want {
		t.Errorf("deployDir at repo root = %q, want %q", got, want)
	}
}

// Keep the default path in DeployDirName so the commands agree on where to
// find the manifests.
func TestDeployLayoutIsNotRespelled(t *testing.T) {
	for _, f := range []string{
		"cmd_render.go", "cmd_diff.go", "cmd_init.go", "cmd_check.go", "cmd_status.go",
	} {
		body, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		for i, line := range strings.Split(string(body), "\n") {
			code, _, _ := strings.Cut(line, "//")
			if strings.Contains(code, `"deploy"`) {
				t.Errorf("%s:%d spells the deploy directory again; use deployDir or DeployDirName",
					f, i+1)
			}
		}
	}
}
