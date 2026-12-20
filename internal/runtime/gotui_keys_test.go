package runtime

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// A scaffolded TUI quits on q and ctrl+c and on nothing else.
//
// Update passes every key it does not handle on to the bubbles list,
// so any quit binding the list keeps quits the program on a key the
// scaffold never mentions. Which key depends on the bubbles release,
// so this renders a real scaffold, locks it as init would, and presses
// keys against its own model.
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
	runIn(t, dir, "go", "test", "-count=1", "-run", "^TestQuitKeys", ".")
}

func runIn(t *testing.T, dir string, argv ...string) {
	t.Helper()
	cmd := exec.Command(argv[0], argv[1:]...)
	cmd.Dir = dir
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("%s: %v\n%s", strings.Join(argv, " "), err, out)
	}
}
