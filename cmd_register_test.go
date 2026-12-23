package main

import (
	"os"
	"strings"
	"testing"
)

// A render flag once let --dry-run --register exit successfully without
// attempting registration. Keep register a separate command.
func TestRenderHasNoRegisterFlag(t *testing.T) {
	if f := renderCmd().Flags().Lookup("register"); f != nil {
		t.Error("render has --register again; --dry-run --register silently does nothing")
	}
	if _, _, err := rootCmd().Find([]string{"register"}); err != nil {
		t.Errorf("no register command: %v", err)
	}
}

// Check the guard before the call that builds argocd.json.
func TestRegisterRefusesWithoutARemote(t *testing.T) {
	// Ignore mentions of an old implementation in comments.
	body := codeOnly(readFileForTest(t, "cmd_register.go"))
	if strings.Contains(body, `strings.Contains(entry`) {
		t.Error("the repoURL guard is matching rendered JSON again")
	}
	if !strings.Contains(body, `src.RepoURL == ""`) {
		t.Error("the guard should read Source.RepoURL, the typed field")
	}
	guard := strings.Index(body, `src.RepoURL == ""`)
	render := strings.Index(body, "render.AppEntry(")
	if guard < 0 || render < 0 || guard > render {
		t.Error("the guard runs after rendering; it should run before")
	}
}

func readFileForTest(t *testing.T, name string) string {
	t.Helper()
	b, err := os.ReadFile(name)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

// codeOnly strips everything after the first // on each line. It also cuts
// through string literals, so use it only for simple source checks.
func codeOnly(src string) string {
	var b strings.Builder
	for _, line := range strings.Split(src, "\n") {
		code, _, _ := strings.Cut(line, "//")
		b.WriteString(code)
		b.WriteByte('\n')
	}
	return b.String()
}
