package runtime

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// Run the scaffold's script with an npm stub to see which directories it
// visits. The old ../*/clients/ts glob built a service's own client twice
// (issue #55) and ran npm in unrelated checkouts (issue #62).
func TestNodeServiceBuildsOnlyDeclaredClients(t *testing.T) {
	if _, err := exec.LookPath("sh"); err != nil {
		t.Skipf("sh unavailable: %v", err)
	}
	if _, err := exec.LookPath("node"); err != nil {
		t.Skipf("node unavailable: %v", err)
	}
	script := fileBody(t, nodeServiceArtifacts(t), clientBuildScript)

	for _, tc := range []struct {
		name string
		// Service directory relative to the temporary root.
		service string
		// Client directories relative to the temporary root.
		clients []string
		// Local dependency paths relative to the service.
		declares []string
		// Owners of the clients that should build.
		want []string
	}{
		{
			name:     "single-service repo beside an unrelated checkout",
			service:  "repo",
			clients:  []string{"neighbour/clients/ts"},
			declares: nil,
			want:     nil,
		},
		{
			name:     "service depending on its own client",
			service:  "repo",
			clients:  []string{"repo/clients/ts"},
			declares: []string{"./clients/ts"},
			want:     []string{"repo"},
		},
		{
			name:     "monorepo, one sibling of two declared",
			service:  "mono/services/web",
			clients:  []string{"mono/services/api/clients/ts", "mono/services/other/clients/ts"},
			declares: []string{"../api/clients/ts"},
			want:     []string{"api"},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root := t.TempDir()
			for _, c := range tc.clients {
				dir := filepath.Join(root, c)
				if err := os.MkdirAll(dir, 0o755); err != nil {
					t.Fatal(err)
				}
				owner := filepath.Base(filepath.Dir(filepath.Dir(dir)))
				// The script builds local packages that declare a build
				// script.
				writeFile(t, filepath.Join(dir, "package.json"),
					`{"name":"`+owner+`-client","version":"1.0.0","scripts":{"build":"tsc"}}`)
			}

			svc := filepath.Join(root, tc.service)
			writeFile(t, filepath.Join(svc, "scripts", "build-clients.sh"), script)

			var deps []string
			for i, d := range tc.declares {
				deps = append(deps, `"@o/c`+string(rune('0'+i))+`":"file:`+d+`"`)
			}
			writeFile(t, filepath.Join(svc, "package.json"),
				`{"name":"svc","version":"0.1.0","dependencies":{`+strings.Join(deps, ",")+`}}`)

			// Record the working directory of each npm invocation.
			bin := t.TempDir()
			npm := filepath.Join(bin, "npm")
			if err := os.WriteFile(npm, []byte("#!/bin/sh\necho RAN \"$PWD\"\n"), 0o755); err != nil {
				t.Fatal(err)
			}

			cmd := exec.Command("sh", "scripts/build-clients.sh")
			cmd.Dir = svc
			// Put the npm stub first but keep node and dirname on PATH.
			cmd.Env = append(os.Environ(), "PATH="+bin+string(os.PathListSeparator)+os.Getenv("PATH"))
			out, err := cmd.CombinedOutput()
			if err != nil {
				t.Fatalf("build-clients.sh failed: %v\n%s", err, out)
			}

			// Expect two npm invocations per client, one for ci and one
			// for run build. A lone install leaves dist/ missing.
			const perClient = 2
			seen := map[string]int{}
			for _, l := range strings.Split(string(out), "\n") {
				dir, ok := strings.CutPrefix(l, "RAN ")
				if !ok {
					continue
				}
				if !strings.HasSuffix(dir, filepath.Join("clients", "ts")) {
					t.Errorf("npm ran somewhere that is not a client: %q", dir)
					continue
				}
				seen[filepath.Base(filepath.Dir(filepath.Dir(dir)))]++
			}

			for _, w := range tc.want {
				if n := seen[w]; n != perClient {
					t.Errorf("npm ran %d times in %s's client, want %d (ci, then run build):\n%s",
						n, w, perClient, out)
				}
				delete(seen, w)
			}
			for extra, n := range seen {
				t.Errorf("built %s's client (%d npm calls), which this service does not depend on:\n%s",
					extra, n, out)
			}
		})
	}
}

// Report the missing file: path as the author wrote it in package.json.
func TestNodeServiceRefusesAFileDependencyThatIsNotThere(t *testing.T) {
	if _, err := exec.LookPath("sh"); err != nil {
		t.Skipf("sh unavailable: %v", err)
	}
	if _, err := exec.LookPath("node"); err != nil {
		t.Skipf("node unavailable: %v", err)
	}

	svc := t.TempDir()
	writeFile(t, filepath.Join(svc, "scripts", "build-clients.sh"),
		fileBody(t, nodeServiceArtifacts(t), clientBuildScript))
	writeFile(t, filepath.Join(svc, "package.json"),
		`{"name":"svc","version":"0.1.0","dependencies":{"@o/gone":"file:../nope/clients/ts"}}`)

	bin := t.TempDir()
	if err := os.WriteFile(filepath.Join(bin, "npm"), []byte("#!/bin/sh\nexit 0\n"), 0o755); err != nil {
		t.Fatal(err)
	}

	cmd := exec.Command("sh", "scripts/build-clients.sh")
	cmd.Dir = svc
	cmd.Env = append(os.Environ(), "PATH="+bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	out, err := cmd.CombinedOutput()
	if err == nil {
		t.Fatalf("build-clients.sh passed a file: dependency that is not there:\n%s", out)
	}
	if !strings.Contains(string(out), "../nope/clients/ts") {
		t.Errorf("the failure does not name the missing path:\n%s", out)
	}
}

// A local dependency can be a utility package without a build script. The
// client build should skip it.
func TestNodeServiceSkipsALocalPackageThatIsNotAClient(t *testing.T) {
	if _, err := exec.LookPath("sh"); err != nil {
		t.Skipf("sh unavailable: %v", err)
	}
	if _, err := exec.LookPath("node"); err != nil {
		t.Skipf("node unavailable: %v", err)
	}

	root := t.TempDir()
	writeFile(t, filepath.Join(root, "util", "package.json"),
		`{"name":"@o/util","version":"1.0.0","main":"index.js"}`)
	writeFile(t, filepath.Join(root, "api", "clients", "ts", "package.json"),
		`{"name":"@o/api-client","version":"1.0.0","scripts":{"build":"tsc"}}`)

	svc := filepath.Join(root, "web")
	writeFile(t, filepath.Join(svc, "scripts", "build-clients.sh"),
		fileBody(t, nodeServiceArtifacts(t), clientBuildScript))
	writeFile(t, filepath.Join(svc, "package.json"),
		`{"name":"svc","version":"0.1.0","dependencies":{`+
			`"@o/util":"file:../util",`+
			`"@o/api-client":"file:../api/clients/ts"}}`)

	bin := t.TempDir()
	if err := os.WriteFile(filepath.Join(bin, "npm"), []byte("#!/bin/sh\necho RAN \"$PWD\"\n"), 0o755); err != nil {
		t.Fatal(err)
	}

	cmd := exec.Command("sh", "scripts/build-clients.sh")
	cmd.Dir = svc
	cmd.Env = append(os.Environ(), "PATH="+bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("build-clients.sh failed on a local package that is not a client: %v\n%s", err, out)
	}
	if strings.Contains(string(out), filepath.Join(root, "util")) {
		t.Errorf("ran npm in a local package with no build script:\n%s", out)
	}
	if !strings.Contains(string(out), filepath.Join("api", "clients", "ts")) {
		t.Errorf("did not build the client declared beside it:\n%s", out)
	}
}
