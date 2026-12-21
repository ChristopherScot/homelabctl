package runtime

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// A scaffolded TUI quits on q and ctrl+c and on nothing else.
//
// Update passes every key it does not handle on to the bubbles list,
// so any quit binding the list keeps quits the program on a key the
// scaffold never mentions. This renders a real scaffold, runs the
// runtime's Lock commands, and presses keys against its own model.
//
// It runs Lock only, not init's Upgrade (`go get -u`), whose result
// changes whenever bubbles releases, so it tests the template's pinned
// bubbles. There the list's extra quit key is v. esc is checked as well
// because it is the list's quit key in later releases, which is what
// init's upgrade installs; at the pin, that row cannot fail.
func TestScaffoldedTUIQuitsOnlyOnItsOwnKeys(t *testing.T) {
	if testing.Short() {
		t.Skip("downloads the scaffold's dependencies")
	}
	r, err := Get("go-tui")
	if err != nil {
		t.Fatal(err)
	}
	p := testParams()
	dir := t.TempDir()
	for _, f := range r.Artifacts(p).Files {
		writeFile(t, filepath.Join(dir, f.Path), f.Body)
	}
	keys, err := os.ReadFile(filepath.Join("testdata", "go-tui", "quit_keys_test.go"))
	if err != nil {
		t.Fatal(err)
	}
	writeFile(t, filepath.Join(dir, "quit_keys_test.go"), string(keys))

	for _, argv := range r.Lock(p) {
		runIn(t, dir, argv...)
	}
	// go test passes when -run matches nothing, so check each ran.
	out := runIn(t, dir, "go", "test", "-count=1", "-v", "-run", "^TestQuitKeys", ".")
	for _, name := range []string{"TestQuitKeys", "TestQuitKeysWhileFiltering"} {
		if !strings.Contains(out, "--- PASS: "+name+" ") {
			t.Errorf("%s did not run and pass in the scaffold:\n%s", name, out)
		}
	}
}

// runIn runs argv in dir and returns its combined output, failing the
// test if it exits non-zero or takes over five minutes - a stalled
// module download, say.
func runIn(t *testing.T, dir string, argv ...string) string {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Minute)
	defer cancel()
	cmd := exec.CommandContext(ctx, argv[0], argv[1:]...)
	cmd.Dir = dir
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("%s: %v\n%s", strings.Join(argv, " "), err, out)
	}
	return string(out)
}
