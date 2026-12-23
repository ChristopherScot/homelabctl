package main

import (
	"errors"
	"os"
	"regexp"
	"strings"
	"testing"

	"github.com/ChristopherScot/homelabctl/internal/runtime"
)

// Read the minimum Node version from the generated package.json. With
// engine-strict enabled, a reader who installs an older version from the docs
// gets EBADENGINE during init.
func TestDocsAskForTheNodeTheScaffoldEnforces(t *testing.T) {
	r, err := runtime.Get("node-service")
	if err != nil {
		t.Fatal(err)
	}
	var pkg string
	for _, f := range r.Artifacts(runtime.Params{Name: "svc", Module: "m", Owner: "o", Port: 3000}).Files {
		if f.Path == "package.json" {
			pkg = f.Body
		}
	}
	if pkg == "" {
		t.Fatal("node-service scaffolds no package.json")
	}

	engines := regexp.MustCompile(`"node"\s*:\s*">=\s*(\d+)"`).FindStringSubmatch(pkg)
	if engines == nil {
		t.Fatalf("no engines.node floor in the scaffolded package.json:\n%s", pkg)
	}
	floor := engines[1]

	for _, doc := range []string{"README.md", "docs/runtimes/node-service.md"} {
		b, err := os.ReadFile(doc)
		if err != nil {
			t.Fatal(err)
		}
		body := string(b)

		// Match both the install table ("Node.js 24+") and prose
		// ("Node must be **version 24 or newer**").
		asks := regexp.MustCompile(`Node[^0-9\n]{0,24}?(\d+)`).FindAllStringSubmatch(body, -1)
		if asks == nil {
			t.Errorf("%s names no Node version; the scaffold needs >=%s", doc, floor)
			continue
		}
		for _, a := range asks {
			if a[1] != floor {
				t.Errorf("%s asks for %q, but the scaffold enforces >=%s", doc, a[0], floor)
			}
		}
	}
}

// Compare the warning with each runtime's lock commands. A hardcoded go mod
// tidy once left Node users without a way to retry npm.
func TestTheUnresolvedHintNamesTheRuntimesOwnLockCommand(t *testing.T) {
	for _, name := range runtime.Names() {
		r, err := runtime.Get(name)
		if err != nil {
			t.Fatal(err)
		}
		// Without a lock command the warning gives no recovery step.
		lock := r.Lock(runtime.Params{Spec: true})
		if len(lock) == 0 {
			t.Errorf("%s declares no Lock(), so the warning would name no way to fix it", name)
			continue
		}
		t.Run(name, func(t *testing.T) {
			// Exercise the warning formatter directly.
			var buf strings.Builder
			unresolvedWarning(&buf, r, runtime.Params{Spec: true}, ".", errors.New("boom"))
			got := buf.String()

			// A Go service with a spec needs commands for both Go and
			// the TypeScript client.
			for _, cmd := range lock {
				if !strings.Contains(got, strings.Join(cmd, " ")) {
					t.Errorf("the hint does not name %q:\n%s", strings.Join(cmd, " "), got)
				}
			}
			locksWithGo := false
			for _, cmd := range lock {
				if len(cmd) > 0 && cmd[0] == "go" {
					locksWithGo = true
				}
			}
			if !locksWithGo && strings.Contains(got, "go mod tidy") {
				t.Errorf("%s does not resolve with Go, but the hint says go mod tidy:\n%s", name, got)
			}
		})
	}
}
