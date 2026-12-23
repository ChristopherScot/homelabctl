package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// The render command puts kustomization.yaml in deploy/<service>/. Checking
// deploy/ itself would report it missing.
func TestManifestDirFindsTheRenderedLayout(t *testing.T) {
	dir := t.TempDir()
	svc := filepath.Join(dir, "shlink-redirector")
	if err := os.MkdirAll(svc, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(svc, "kustomization.yaml"), []byte("images:\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if got := manifestDir(dir); got != svc {
		t.Errorf("manifestDir = %q, want %q", got, svc)
	}
}

func TestManifestDirKeepsAFlatLayout(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "kustomization.yaml"), []byte("images:\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if got := manifestDir(dir); got != dir {
		t.Errorf("manifestDir = %q, want the directory itself %q", got, dir)
	}
}

// Choosing the first match could check a different service.
func TestManifestDirDoesNotGuessBetweenServices(t *testing.T) {
	dir := t.TempDir()
	for _, n := range []string{"a", "b"} {
		p := filepath.Join(dir, n)
		if err := os.MkdirAll(p, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(p, "kustomization.yaml"), []byte("images:\n"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	if got := manifestDir(dir); got != dir {
		t.Errorf("manifestDir = %q, want it to fall back to %q", got, dir)
	}
}

// An older header mentioned images: even when the key was missing.
// Check that the header alone cannot satisfy the test.
func TestCheckWantsAnImagesBlockNotTheWord(t *testing.T) {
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
	k := filepath.Join("deploy", "svc", "kustomization.yaml")
	b, err := os.ReadFile(k)
	if err != nil {
		t.Fatal(err)
	}
	before, _, ok := strings.Cut(string(b), "images:\n")
	if !ok {
		t.Fatalf("the rendered kustomization has no images: block to remove:\n%s", b)
	}
	noBlock := "# image-updater writes the digest into the `images:` block below.\n" + before
	if err := os.WriteFile(k, []byte(noBlock), 0o644); err != nil {
		t.Fatal(err)
	}

	err = runCheck("deploy")
	if err == nil || !strings.Contains(err.Error(), "has no `images:` block") {
		t.Errorf("runCheck = %v, want it to report the missing images: block", err)
	}
}
