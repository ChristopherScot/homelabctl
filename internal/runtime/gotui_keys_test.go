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

// The scaffold forwards unhandled keys to the Bubbles list. Its default quit
// bindings include v in v2.2.1 and Esc in v2.2.2. Exercise both keys against
// the rendered model.
//
// Run Lock without init's Upgrade so the test uses the version in the
// template. The Esc case guards against a later dependency change.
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
	// go test succeeds if -run matches nothing. Require both pass lines.
	out := runIn(t, dir, "go", "test", "-count=1", "-v", "-run", "^TestQuitKeys", ".")
	for _, name := range []string{"TestQuitKeys", "TestQuitKeysWhileFiltering"} {
		if !strings.Contains(out, "--- PASS: "+name+" ") {
			t.Errorf("%s did not run and pass in the scaffold:\n%s", name, out)
		}
	}
}

// runIn returns the command's combined output and fails the test on an error
// or a five-minute timeout.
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
