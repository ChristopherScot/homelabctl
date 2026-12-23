package runtime

import (
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// Calling ogen's api.NewClient bypasses the timeouts and retries in api.New
// (#28). Stub Go to isolate the Makefile guard.
func TestGoMakefileTestRefusesOgensConstructor(t *testing.T) {
	if _, err := exec.LookPath("make"); err != nil {
		t.Skipf("make unavailable: %v", err)
	}

	checked := 0
	for _, name := range Names() {
		makefile := renderedMakefile(t, name)
		if !strings.Contains(makefile, "go test") {
			continue
		}
		checked++
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			writeFile(t, filepath.Join(dir, "Makefile"), makefile)

			// The comment must match the guard's pattern to test --exclude-dir=api.
			writeFile(t, filepath.Join(dir, "api", "oas_client_gen.go"), `package api

// Prefer api.NewClient(serverURL) over NewClient.
func NewClient() {}
`)
			writeFile(t, filepath.Join(dir, "main.go"), `package main

func main() {
	c, _ := api.New(url, "svc")
	d, _ := otherapi.NewClient(url)
}
`)
			if out, err := makeTest(t, dir, nil); err != nil {
				t.Fatalf("make test failed with no api.NewClient call in sight:\n%s", out)
			}

			writeFile(t, filepath.Join(dir, "main.go"), `package main

func main() { c, _ := api.NewClient(url) }
`)
			out, err := makeTest(t, dir, nil)
			if err == nil {
				t.Fatalf("make test passed a call to api.NewClient:\n%s", out)
			}
			if !strings.Contains(out, "main.go") {
				t.Errorf("the failure does not name the offending file:\n%s", out)
			}
			if !strings.Contains(out, "Call api.New(") {
				t.Errorf("the failure does not say to call api.New:\n%s", out)
			}

			writeFile(t, filepath.Join(dir, "main.go"), `package main

func main() {}
`)
			writeFile(t, filepath.Join(dir, "client_test.go"), `package main

func TestIt(t *testing.T) { c, _ := api.NewClient(srv.URL) }
`)
			if out, err := makeTest(t, dir, nil); err != nil {
				t.Fatalf("make test refused api.NewClient in a _test.go file:\n%s", out)
			}

			// Only _test.go files get the exemption. testhelpers.go still
			// ships.
			writeFile(t, filepath.Join(dir, "testhelpers.go"), `package main

func helper() { c, _ := api.NewClient(url) }
`)
			out, err = makeTest(t, dir, nil)
			if err == nil {
				t.Fatalf("make test passed a call in testhelpers.go, which is not a test file:\n%s", out)
			}
			if !strings.Contains(out, "testhelpers.go") {
				t.Errorf("the failure does not name the offending file:\n%s", out)
			}
			if err := os.Remove(filepath.Join(dir, "testhelpers.go")); err != nil {
				t.Fatal(err)
			}

			// A grep error must fail the build. Exit status 1 means no
			// matches.
			out, err = makeTest(t, dir, map[string]string{"grep": "exit 2"})
			if err == nil {
				t.Fatalf("make test passed although grep could not run:\n%s", out)
			}
			if !strings.Contains(out, "grep could not run") {
				t.Errorf("the failure does not say grep could not run:\n%s", out)
			}
		})
	}
	if checked == 0 {
		t.Fatal("no runtime's Makefile runs go test; the guard has nothing to protect")
	}
}

func renderedMakefile(t *testing.T, name string) string {
	t.Helper()
	r, err := Get(name)
	if err != nil {
		t.Fatalf("Get(%q) = %v", name, err)
	}
	for _, f := range r.Artifacts(testParams()).Files {
		if f.Path == "Makefile" {
			return f.Body
		}
	}
	t.Fatalf("%q has no Makefile", name)
	return ""
}

func makeTest(t *testing.T, dir string, stubs map[string]string) (string, error) {
	t.Helper()
	bin := t.TempDir()
	all := map[string]string{"go": "exit 0"}
	maps.Copy(all, stubs)
	for name, body := range all {
		if err := os.WriteFile(filepath.Join(bin, name), []byte("#!/bin/sh\n"+body+"\n"), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	cmd := exec.Command("make", "test")
	cmd.Dir = dir
	cmd.Env = append(os.Environ(), "PATH="+bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	out, err := cmd.CombinedOutput()
	return string(out), err
}

func writeFile(t *testing.T, path, body string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
}
