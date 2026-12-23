package main

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func writeConfig(t *testing.T, dir, body string) string {
	t.Helper()
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	p := filepath.Join(dir, "config.yaml")
	if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
	return p
}

// Extra stdout would become part of the image name in the workflow.
//
//	echo "ref=$(./homelabctl image)" >> "$GITHUB_OUTPUT"
func TestImagePrintsOnlyTheRepository(t *testing.T) {
	p := writeConfig(t, t.TempDir(),
		"name: svc\nteam: t\nruntime: go-service\nspec: false\n"+
			"image:\n    repository: ghcr.io/o/custom\n")

	var out bytes.Buffer
	if err := runImage(&out, p); err != nil {
		t.Fatalf("runImage() = %v", err)
	}
	if got := out.String(); got != "ghcr.io/o/custom\n" {
		t.Errorf("output = %q, want exactly the repository and a newline", got)
	}
}

// The service shlink-redirector publishes an image with a go- prefix.
func TestImageReportsANameThatDoesNotMatchTheService(t *testing.T) {
	p := writeConfig(t, t.TempDir(),
		"name: shlink-redirector\nteam: t\nruntime: go-service\nspec: false\n"+
			"image:\n    repository: ghcr.io/o/go-shlink-redirector\n")

	var out bytes.Buffer
	if err := runImage(&out, p); err != nil {
		t.Fatalf("runImage() = %v", err)
	}
	if got := strings.TrimSpace(out.String()); got != "ghcr.io/o/go-shlink-redirector" {
		t.Errorf("output = %q, want the repo-named image", got)
	}
}

// CI needs both an error and empty stdout if the repository is missing.
func TestImageRefusesWhenTheRepositoryIsUnset(t *testing.T) {
	p := writeConfig(t, t.TempDir(),
		"name: svc\nteam: t\nruntime: go-service\nspec: false\n")

	var out bytes.Buffer
	err := runImage(&out, p)
	if err == nil {
		t.Fatalf("an unset repository was accepted, printing %q", out.String())
	}
	if out.Len() != 0 {
		t.Errorf("wrote %q to stdout while failing", out.String())
	}
}

// A rename in config.yaml should reach the next build without regenerating the
// workflow.
func TestImageFollowsARenameInConfig(t *testing.T) {
	dir := t.TempDir()
	p := writeConfig(t, dir,
		"name: svc\nteam: t\nruntime: go-service\nspec: false\n"+
			"image:\n    repository: ghcr.io/o/before\n")

	var first bytes.Buffer
	if err := runImage(&first, p); err != nil {
		t.Fatal(err)
	}

	writeConfig(t, dir,
		"name: svc\nteam: t\nruntime: go-service\nspec: false\n"+
			"image:\n    repository: ghcr.io/o/after\n")

	var second bytes.Buffer
	if err := runImage(&second, p); err != nil {
		t.Fatal(err)
	}
	if strings.TrimSpace(second.String()) != "ghcr.io/o/after" {
		t.Errorf("after the rename = %q, want ghcr.io/o/after", second.String())
	}
	if first.String() == second.String() {
		t.Error("the rename did not reach the output")
	}
}

func TestImageRefusesAnInvalidConfig(t *testing.T) {
	p := writeConfig(t, t.TempDir(), "name: svc\nteam: t\nruntime: nonsense\n")
	var out bytes.Buffer
	if err := runImage(&out, p); err == nil {
		t.Errorf("an invalid config was accepted, printing %q", out.String())
	}
}
