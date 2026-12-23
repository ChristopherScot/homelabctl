package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// `render --out deploy` writes deploy/<service>/, so check has to look
// there. It used to look in deploy/ itself and reported a missing
// kustomization.yaml for every service - a message naming a real hazard
// that was not actually happening, which is worse than no check.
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

// A flat directory - what someone gets copying manifests by hand - must
// still be checked where they say it is.
func TestManifestDirKeepsAFlatLayout(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "kustomization.yaml"), []byte("images:\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if got := manifestDir(dir); got != dir {
		t.Errorf("manifestDir = %q, want the directory itself %q", got, dir)
	}
}

// Two services under one directory is ambiguous; guessing one would
// check the wrong thing silently.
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

// A kustomization with no images: block fails the check whatever its
// comments say: a comment that mentions "the `images:` block" is not
// the block.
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
