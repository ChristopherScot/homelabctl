package main

import (
	"os"
	"path/filepath"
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
