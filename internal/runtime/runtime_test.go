package runtime

import (
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
)

// isSource recognises the Go, JavaScript and TypeScript files these checks
// inspect.
func isSource(path string) bool {
	for _, ext := range []string{".go", ".js", ".ts"} {
		if strings.HasSuffix(path, ext) {
			return true
		}
	}
	return false
}

func testParams() Params {
	return Params{Name: "svc", Module: "github.com/o/svc", Owner: "o", Port: 3000,
		Image: "ghcr.io/o/svc", Spec: true}
}

// Render each built-in runtime here so a template error fails the test before
// anyone runs init.
func TestEveryRuntimeRendersCleanly(t *testing.T) {
	for _, name := range Names() {
		t.Run(name, func(t *testing.T) {
			r, err := Get(name)
			if err != nil {
				t.Fatalf("Get(%q) = %v", name, err)
			}
			a := r.Artifacts(testParams())

			if len(a.Files) == 0 {
				t.Fatal("Artifacts returned no files")
			}
			for _, f := range a.Files {
				if f.Path == "" {
					t.Error("file with empty path")
				}
				if strings.Contains(f.Body, "{{") {
					t.Errorf("%s still contains an unrendered action:\n%s", f.Path, f.Body)
				}
			}
			if strings.TrimSpace(a.Workflow) == "" {
				t.Error("Workflow is empty")
			}
			// Go templates must preserve GitHub Actions expressions.
			if !strings.Contains(a.Workflow, "${{") {
				t.Error("workflow has no ${{ }} expressions; templating likely ate them")
			}
			if strings.Contains(a.Workflow, "{{ .") {
				t.Errorf("workflow contains an unrendered action:\n%s", a.Workflow)
			}

			if a.Deployable {
				if !strings.Contains(a.Dockerfile, "EXPOSE 3000") {
					t.Errorf("Dockerfile did not substitute Port:\n%s", a.Dockerfile)
				}
			} else if a.Dockerfile != "" {
				t.Errorf("non-deployable runtime produced a Dockerfile:\n%s", a.Dockerfile)
			}
		})
	}
}

// The default pod security context runs the container as UID 65532.
func TestHardenedRuntimesRunAsNonroot(t *testing.T) {
	for _, name := range Names() {
		r, _ := Get(name)
		a := r.Artifacts(testParams())
		if !r.SupportsHardened() || !a.Deployable {
			continue
		}
		if !strings.Contains(a.Dockerfile, "65532") {
			t.Errorf("runtime %q claims hardened support but its Dockerfile does not use uid 65532", name)
		}
	}
}

// Use SelfUpdates to select these projects. Android also ships release assets,
// but it installs APKs through the OS.
func TestCLIRuntimesShipSelfUpdate(t *testing.T) {
	p := Params{Name: "mytool", Module: "github.com/o/mytool", Owner: "o", Port: 3000, Spec: true}
	for _, name := range Names() {
		r, _ := Get(name)
		a := r.Artifacts(p)
		if !a.SelfUpdates {
			continue
		}
		var hasUpdate, hasVersion bool
		for _, f := range a.Files {
			switch f.Path {
			case "update.go":
				hasUpdate = true
				if !strings.Contains(f.Body, `repoOwner = "o"`) {
					t.Errorf("%s: update.go did not substitute Owner", name)
				}
				// In this fixture the repository and project have the same
				// name.
				if !strings.Contains(f.Body, `repoName = "mytool"`) {
					t.Errorf("%s: update.go did not substitute the repo name", name)
				}
			case "VERSION":
				hasVersion = true
			}
		}
		if !hasUpdate {
			t.Errorf("CLI runtime %q ships no update.go", name)
		}
		if !hasVersion {
			t.Errorf("CLI runtime %q ships no VERSION file", name)
		}
		// The updater looks up archives by project, OS and
		// architecture.
		if !strings.Contains(a.Workflow, "mytool_${GOOS}_${GOARCH}.tar.gz") {
			t.Errorf("CLI runtime %q: release asset name does not match what update expects", name)
		}
		if !strings.Contains(a.Workflow, "main.Version=") {
			t.Errorf("CLI runtime %q: release does not inject Version, so the binary reports dev and refuses to update", name)
		}
	}
}

func TestMonorepoWorkflowIsPathFiltered(t *testing.T) {
	r, _ := Get("go-service")
	p := testParams()
	p.PathFilter = "services/svc"
	a := r.Artifacts(p)

	if !strings.Contains(a.Workflow, "services/svc/**") {
		t.Error("monorepo workflow has no path filter; every push would rebuild every service")
	}
	if !strings.Contains(a.Workflow, "working-directory: services/svc") {
		t.Error("monorepo workflow does not set working-directory")
	}
}

// A monorepo CLI uses its own module and VERSION file. Looking for VERSION at
// the repository root once prevented releases.
func TestMonorepoCLIWorkflowIsScopedToItsDirectory(t *testing.T) {
	r, _ := Get("go-cli")
	p := testParams()
	p.PathFilter = "services/svc"
	a := r.Artifacts(p)

	for _, want := range []string{
		"services/svc/**",
		"working-directory: services/svc",
		"head -n1 services/svc/VERSION",
		`tag="svc/$version"`, // scope the release tag to this service
		"go-version-file: services/svc/go.mod",
		"services/svc/checksums.txt",
	} {
		if !strings.Contains(a.Workflow, want) {
			t.Errorf("monorepo CLI workflow missing %q", want)
		}
	}
}

func TestSingleRepoCLIWorkflowStaysAtTheRoot(t *testing.T) {
	r, _ := Get("go-cli")
	a := r.Artifacts(testParams()) // no PathFilter

	if !strings.Contains(a.Workflow, "head -n1 VERSION") {
		t.Error("single-repo CLI should read a bare VERSION")
	}
	if !strings.Contains(a.Workflow, `tag="$version"`) {
		t.Error("single-repo CLI tag should not be namespaced")
	}
	// Ignore comments about the monorepo layout.
	var live []string
	for _, l := range strings.Split(a.Workflow, "\n") {
		if t := strings.TrimSpace(l); t != "" && !strings.HasPrefix(t, "#") {
			live = append(live, l)
		}
	}
	yaml := strings.Join(live, "\n")
	for _, unwanted := range []string{"working-directory:", "services/"} {
		if strings.Contains(yaml, unwanted) {
			t.Errorf("single-repo CLI workflow should not contain %q", unwanted)
		}
	}
}

func TestGetUnknownRuntimeListsAvailable(t *testing.T) {
	_, err := Get("cobol")
	if err == nil {
		t.Fatal("Get(cobol) succeeded")
	}
	if !strings.Contains(err.Error(), "go-service") {
		t.Errorf("error should list available runtimes; got %v", err)
	}
}

// Iterating over the template map used to change the file order between runs.
func TestArtifactsAreDeterministic(t *testing.T) {
	for _, name := range Names() {
		r, err := Get(name)
		if err != nil {
			t.Fatalf("Get(%q) = %v", name, err)
		}
		p := Params{Name: "svc", Module: "example.com/svc", Port: 3000, Spec: true}

		var first []string
		for i := 0; i < 25; i++ {
			var paths []string
			for _, f := range r.Artifacts(p).Files {
				paths = append(paths, f.Path)
			}
			if i == 0 {
				first = paths
				continue
			}
			if !slices.Equal(paths, first) {
				t.Fatalf("%s: file order changed between runs:\n  run 0: %v\n  run %d: %v",
					name, first, i, paths)
			}
		}
	}
}

// Look for dependency manifests in the output. A runtime's name need not start
// with go- or node-.
func TestRuntimesDeclareDependencyResolution(t *testing.T) {
	manifests := map[string]string{
		"go.mod":       "go",
		"package.json": "npm",
	}

	for _, name := range Names() {
		r, err := Get(name)
		if err != nil {
			t.Fatalf("Get(%q) = %v", name, err)
		}
		files := r.Artifacts(Params{Name: "svc", Module: "example.com/svc", Port: 3000, Spec: true}).Files

		for _, f := range files {
			tool, needsLock := manifests[f.Path]
			if !needsLock {
				continue
			}
			// The Go service's TypeScript client has its own dependency
			// step under clients/ts/.
			if f.Path == "package.json" && name == "go-service" {
				continue
			}
			cmds := r.Lock(Params{Spec: true})
			if len(cmds) == 0 {
				t.Errorf("%s generates %s but declares no Lock command; its scaffold will not build",
					name, f.Path)
				continue
			}
			// A Go service can run both go and npm during dependency
			// resolution.
			var found bool
			for _, argv := range cmds {
				if len(argv) > 0 && argv[0] == tool {
					found = true
				}
			}
			if !found {
				t.Errorf("%s generates %s but no resolve command runs %q: %v", name, f.Path, tool, cmds)
			}
		}
	}
}

// A log line copied out of Loki loses its pod labels. The templates include
// service and team in the logger configuration.
func TestDeployableRuntimesStampLogContext(t *testing.T) {
	for _, name := range Names() {
		r, err := Get(name)
		if err != nil {
			t.Fatalf("Get(%q) = %v", name, err)
		}
		a := r.Artifacts(Params{
			Spec: true,
			Name: "svc", Team: "platform",
			Module: "example.com/svc", Port: 3000,
		})
		if !a.Deployable {
			continue
		}

		// Logging setup can move between files.
		var entry string
		for _, f := range a.Files {
			if isSource(f.Path) {
				entry += f.Body
			}
		}
		if entry == "" {
			t.Errorf("%s: no source files among its artifacts", name)
			continue
		}
		for _, want := range []string{"svc", "platform"} {
			if !strings.Contains(entry, want) {
				t.Errorf("%s: entrypoint does not carry %q in its log context", name, want)
			}
		}
	}
}

// Truncating duration_ms to whole milliseconds made sub-millisecond requests
// look instantaneous. Check for the two calls that lost precision in the Go
// and Node templates.
func TestDeployableRuntimesLogFractionalDuration(t *testing.T) {
	// Ignore comments that mention the old calls.
	truncating := []string{
		".Milliseconds()",          // returns whole milliseconds
		"Math.round(reply.elapsed", // rounds to the nearest millisecond
	}
	for _, name := range Names() {
		r, err := Get(name)
		if err != nil {
			t.Fatalf("Get(%q) = %v", name, err)
		}
		a := r.Artifacts(Params{
			Spec: true,
			Name: "svc", Team: "platform",
			Module: "example.com/svc", Port: 3000,
		})
		if !a.Deployable {
			continue
		}
		for _, f := range a.Files {
			if !isSource(f.Path) {
				continue
			}
			for _, line := range strings.Split(f.Body, "\n") {
				code, _, _ := strings.Cut(line, "//")
				if !strings.Contains(code, "duration_ms") {
					continue
				}
				for _, bad := range truncating {
					if strings.Contains(code, bad) {
						t.Errorf("%s: %s truncates duration_ms with %s; "+
							"sub-millisecond handlers all log 0", name, f.Path, bad)
					}
				}
			}
		}
	}
}

// Check the generated source for request logging, metrics and health
// endpoints.
func TestDeployableRuntimesSetServiceDefaults(t *testing.T) {
	for _, name := range Names() {
		r, err := Get(name)
		if err != nil {
			t.Fatalf("Get(%q) = %v", name, err)
		}
		a := r.Artifacts(Params{
			Spec: true,
			Name: "svc", Team: "platform",
			Module: "example.com/svc", Port: 3000,
		})
		if !a.Deployable {
			continue
		}

		var entry string
		for _, f := range a.Files {
			if isSource(f.Path) {
				entry += f.Body
			}
		}

		for _, want := range []string{"request", "http_requests_total", "duration_ms"} {
			if !strings.Contains(entry, want) {
				t.Errorf("%s: no %s in its entrypoint", name, want)
			}
		}

		// Use the matched route for labels and logs. Raw paths can
		// expose tokens and create a label for each distinct ID.
		if !strings.Contains(entry, "route") {
			t.Errorf("%s: does not log a route", name)
		}

		if !strings.Contains(entry, "/metrics") || !strings.Contains(entry, "/healthz") {
			t.Errorf("%s: does not exclude its own probe endpoints", name)
		}
	}
}

// Server timeouts limit how long a slow client can hold a connection open.
func TestGoServiceSetsServerTimeouts(t *testing.T) {
	r, err := Get("go-service")
	if err != nil {
		t.Fatalf("Get: %v", err)
	}
	var main string
	for _, f := range r.Artifacts(Params{Name: "svc", Module: "example.com/svc", Port: 3000, Spec: true}).Files {
		if f.Path == "main.go" {
			main = f.Body
		}
	}
	for _, want := range []string{"ReadHeaderTimeout", "ReadTimeout", "WriteTimeout", "IdleTimeout"} {
		if !strings.Contains(main, want) {
			t.Errorf("go-service does not set %s", want)
		}
	}
}

// Update the expected versions here when changing the scaffold's pins.
func TestTemplatesPinSupportedVersions(t *testing.T) {
	wants := map[string][]string{
		"go-service":   {"go 1.27", "client_golang v1.24"},
		"go-cli":       {"go 1.27"},
		"node-service": {"nodejs24", "node:24", "node-version: 24", "fastify", "prom-client"},
	}

	for name, want := range wants {
		r, err := Get(name)
		if err != nil {
			t.Fatalf("Get(%q) = %v", name, err)
		}
		a := r.Artifacts(Params{Name: "svc", Team: "t", Module: "example.com/svc", Port: 3000, Spec: true})

		// The runtime version can appear in source files, a Dockerfile
		// or CI.
		var all strings.Builder
		for _, f := range a.Files {
			all.WriteString(f.Body)
		}
		all.WriteString(a.Dockerfile)
		all.WriteString(a.Workflow)

		for _, w := range want {
			if !strings.Contains(all.String(), w) {
				t.Errorf("%s: no %q in its artifacts - a version pin was bumped in one place only", name, w)
			}
		}
	}
}

// CI reads the Go version from go.mod in both the service and CLI workflows.
func TestGoRuntimesAgreeOnToolchain(t *testing.T) {
	var seen string
	for _, name := range []string{"go-service", "go-cli"} {
		r, err := Get(name)
		if err != nil {
			t.Fatalf("Get(%q) = %v", name, err)
		}
		for _, f := range r.Artifacts(Params{Name: "svc", Module: "example.com/svc", Port: 3000, Spec: true}).Files {
			if f.Path != "go.mod" {
				continue
			}
			for _, line := range strings.Split(f.Body, "\n") {
				if !strings.HasPrefix(line, "go ") {
					continue
				}
				if seen == "" {
					seen = line
				} else if line != seen {
					t.Errorf("go runtimes disagree on toolchain: %q vs %q", seen, line)
				}
			}
		}
	}
	if seen == "" {
		t.Fatal("no go directive found in either Go runtime's go.mod")
	}
}

// A test command can succeed without finding tests. The Node scaffold once
// included a test script without a test file.
func TestRuntimesShipATestFile(t *testing.T) {
	suffixes := []string{"_test.go", ".test.js", ".test.ts", ".spec.js"}

	for _, name := range Names() {
		r, err := Get(name)
		if err != nil {
			t.Fatalf("Get(%q) = %v", name, err)
		}

		var found string
		for _, f := range r.Artifacts(Params{
			Spec: true,
			Name: "svc", Team: "t", Module: "example.com/svc", Port: 3000,
		}).Files {
			for _, suffix := range suffixes {
				if strings.HasSuffix(f.Path, suffix) {
					found = f.Path
				}
			}
		}
		if found == "" {
			t.Errorf("%s ships no test file; its CI test step would pass without running anything", name)
		}
	}
}

// A Go service generates its API from openapi.yml and checks for stale output
// in CI.
func TestGoServiceIsSpecFirst(t *testing.T) {
	r, err := Get("go-service")
	if err != nil {
		t.Fatalf("Get: %v", err)
	}
	a := r.Artifacts(Params{Name: "svc", Team: "t", Module: "example.com/svc", Port: 3000, Spec: true})

	files := map[string]string{}
	for _, f := range a.Files {
		files[f.Path] = f.Body
	}

	if _, ok := files["openapi.yml"]; !ok {
		t.Error("no openapi.yml: the service has no API contract to generate from")
	}
	gen, ok := files["generate_clients.go"]
	if !ok {
		t.Fatal("no generate_clients.go: nothing regenerates the API")
	}
	// Match the full directive so a mention of the generator in a comment
	// cannot satisfy this check.
	if !strings.Contains(gen, "//go:generate "+testParams().OapiGenCommand()+" generate self") {
		t.Errorf("generate_clients.go does not invoke the generator:\n%s", gen)
	}

	// Init generates api/ before resolving imports with Lock.
	if len(r.Generate(testParams())) == 0 {
		t.Error("go-service generates nothing, so the spec derives no code")
	}
	if len(r.Lock(Params{Spec: true})) == 0 {
		t.Error("go-service locks nothing, so a scaffold has no go.sum")
	}

	// Regen runs Generate and Lock. Keep dependency upgrades in init's
	// separate Upgrade step.
	for phase, cmds := range map[string][][]string{
		"Generate": r.Generate(testParams()),
		"Lock":     r.Lock(Params{Spec: true}),
	} {
		for _, cmd := range cmds {
			if strings.Contains(strings.Join(cmd, " "), " -u") {
				t.Errorf("%s runs an upgrading command, which belongs in Upgrade: %v", phase, cmd)
			}
		}
	}
	if len(r.Upgrade()) == 0 {
		t.Error("go-service never upgrades, so a new service starts on stale transitive versions")
	}

	if !strings.Contains(a.Workflow, "git diff --exit-code") {
		t.Error("CI does not check that generated code is current")
	}
}

// The wrapper adds retry policies, a circuit breaker and client identification
// to the ogen transport.
func TestGoServiceClientHasResilienceDefaults(t *testing.T) {
	r, err := Get("go-service")
	if err != nil {
		t.Fatalf("Get: %v", err)
	}
	a := r.Artifacts(Params{
		Spec: true,
		Name: "svc", Team: "t", Module: "example.com/svc",
		Port: 3000, SpecVersion: InitialSpecVersion,
	})

	var client string
	for _, f := range a.Files {
		if f.Path == "api/client.go" {
			client = f.Body
		}
	}
	if client == "" {
		t.Fatal("go-service ships no client.go")
	}

	for _, want := range []string{
		"Client-Version",   // spec version
		"SingleRetry",      // default retry policy
		"ExponentialRetry", // optional backoff with jitter
		"NoRetry",
		"ErrCircuitOpen",
		"ht.Client = (*HTTPClient)", // ogen interface assertion
	} {
		if !strings.Contains(client, want) {
			t.Errorf("client.go has no %s", want)
		}
	}

	// The paging wrapper exposes a Go iterator for cursor-based APIs.
	var paging string
	for _, f := range a.Files {
		if f.Path == "api/paging.go" {
			paging = f.Body
		}
	}
	if !strings.Contains(paging, "iter.Seq2") {
		t.Error("paging.go does not return a range-able sequence")
	}

	if !strings.Contains(client, `ClientVersion = "`+InitialSpecVersion+`"`) {
		t.Error("client.go does not report the spec version")
	}
}

// Consumers import the api package without the service executable. Keep the
// transport and paging helpers there.
func TestGoServiceClientIsImportable(t *testing.T) {
	r, err := Get("go-service")
	if err != nil {
		t.Fatalf("Get: %v", err)
	}
	a := r.Artifacts(Params{
		Spec: true,
		Name: "svc", Team: "t", Module: "example.com/svc",
		Port: 3000, SpecVersion: InitialSpecVersion,
	})

	paths := map[string]string{}
	for _, f := range a.Files {
		paths[f.Path] = f.Body
	}

	for _, want := range []string{"api/client.go", "api/paging.go"} {
		body, ok := paths[want]
		if !ok {
			t.Errorf("%s is not generated into api/, so a consumer cannot import it", want)
			continue
		}
		if strings.HasPrefix(strings.TrimSpace(body), "package main") {
			t.Errorf("%s is in package main; a consumer importing api/ cannot use it", want)
		}
	}

	for path, body := range paths {
		if !strings.HasPrefix(path, "api/") {
			continue
		}
		if strings.Contains(body, `"example.com/svc"`) {
			t.Errorf("%s imports the service's main package", path)
		}
	}
}

// The Go scaffold also supplies a TypeScript client for Node consumers.
func TestGoServiceShipsATypeScriptClient(t *testing.T) {
	r, err := Get("go-service")
	if err != nil {
		t.Fatalf("Get: %v", err)
	}
	a := r.Artifacts(Params{
		Spec: true,
		Name: "svc", Team: "t", Module: "example.com/svc", Owner: "acme",
		Port: 3000, SpecVersion: InitialSpecVersion,
	})

	files := map[string]string{}
	for _, f := range a.Files {
		files[f.Path] = f.Body
	}

	// Keep package.json with the client. A monorepo can publish several
	// clients from different service directories.
	pkg, ok := files["clients/ts/package.json"]
	if !ok {
		t.Fatal("no clients/ts/package.json; there is nothing to publish")
	}
	if !strings.Contains(pkg, `"version": "`+InitialSpecVersion+`"`) {
		t.Error("package.json version does not track the spec version")
	}
	// Scoped packages need public access for this publish workflow.
	if !strings.Contains(pkg, `"access": "public"`) {
		t.Error("package.json does not request public access; a scoped publish would be private")
	}
	if files["package.json"] != "" {
		t.Error("a package.json at the service root is the old git-install layout")
	}

	js, ok := files["clients/ts/resilience.ts"]
	if !ok {
		t.Fatal("no clients/ts/resilience.ts")
	}
	// Read the installed package version for Client-Version.
	if !strings.Contains(js, "pkg.version") {
		t.Error("the TypeScript client hardcodes its version instead of reading package.json")
	}
	// An import of ../../package.json would point outside the published
	// package.
	if !strings.Contains(js, "from './package.json'") {
		t.Error("the client's package.json import does not point beside it")
	}

	// The error interceptor throws on transport failures so callers can
	// distinguish them from HTTP error responses.
	if !strings.Contains(js, "interceptors.error.use") {
		t.Error("a transport failure is not re-thrown; it reaches callers looking like an answer")
	}

	// Check the exports consumers import. A name such as Breaker can also
	// occur in a comment or type annotation.
	for _, want := range []string{
		"export const ClientVersionHeader", "export const ClientNameHeader",
		"export const singleRetry", "export const exponentialRetry",
		"export const noRetry", "export class CircuitOpenError",
		"export class Breaker",
	} {
		if !strings.Contains(js, want) {
			t.Errorf("the TypeScript client has no %s; it does not match the Go client's defaults", want)
		}
	}

	// The package ships compiled JavaScript and declarations in dist/. The
	// prepack script builds both.
	pkg, hasPkg := files["clients/ts/package.json"]
	if !hasPkg {
		t.Fatal("no clients/ts/package.json")
	}
	for _, want := range []string{`"main": "dist/index.js"`, `"types": "dist/index.d.ts"`, `"prepack"`} {
		if !strings.Contains(pkg, want) {
			t.Errorf("the published package does not declare %s; it would ship unbuilt TypeScript", want)
		}
	}
	if _, ok := files["clients/ts/tsconfig.json"]; !ok {
		t.Error("no clients/ts/tsconfig.json; the package cannot be built")
	}

	// Expose the operations and transport from one entry point.
	index, ok := files["clients/ts/index.ts"]
	if !ok {
		t.Fatal("no clients/ts/index.ts")
	}
	for _, want := range []string{"./generated/sdk.gen.ts", "./resilience.ts"} {
		if !strings.Contains(index, want) {
			t.Errorf("the package entry does not re-export %s", want)
		}
	}

	// Keep wrappers outside the directory that hey-api clears on
	// generation.
	cfg, ok := files["clients/ts/openapi-ts.config.ts"]
	if !ok {
		t.Fatal("no clients/ts/openapi-ts.config.ts")
	}
	if !strings.Contains(cfg, `"./generated"`) {
		t.Error("the generator writes beside the hand-written client files; it clears that directory on every run")
	}

	// CI runs regen for both clients.
	if !strings.Contains(a.Workflow, "homelabctl regen") {
		t.Error("CI does not regenerate from the spec before diffing")
	}
	if !strings.Contains(a.Workflow, "git diff --exit-code") {
		t.Error("CI regenerates but never diffs, so nothing fails on stale output")
	}
}

func TestGoServiceShipsAReadme(t *testing.T) {
	r, err := Get("go-service")
	if err != nil {
		t.Fatalf("Get: %v", err)
	}
	a := r.Artifacts(Params{
		Spec: true,
		Name: "svc", Team: "platform", Module: "example.com/svc", Owner: "acme",
		Port: 3000, SpecVersion: InitialSpecVersion,
	})

	files := map[string]string{}
	for _, f := range a.Files {
		files[f.Path] = f.Body
	}

	readme, ok := files["README.md"]
	if !ok {
		t.Fatal("go-service ships no README")
	}

	for _, want := range []string{"# svc", "platform", "acme"} {
		if !strings.Contains(readme, want) {
			t.Errorf("README does not mention %q, so it is not about this service", want)
		}
	}

	// Check these README references against the runtime files. Init writes
	// config.yaml and deploy/ separately.
	for _, path := range []string{"openapi.yml", "main.go", "api/client.go", "api/paging.go"} {
		if !strings.Contains(readme, path) {
			continue
		}
		if _, ok := files[path]; !ok {
			t.Errorf("README describes %s, which the runtime does not generate", path)
		}
	}

	if !strings.Contains(readme, "homelabctl regen") {
		t.Error("README does not say how to regenerate after a spec change")
	}
}

// Invoke oapi-gen to pick up its ogen settings, including the OpenTelemetry
// configuration. Running ogen directly would bypass them.
func TestGoServiceGeneratesThroughOapiGen(t *testing.T) {
	r, err := Get("go-service")
	if err != nil {
		t.Fatalf("Get: %v", err)
	}
	a := r.Artifacts(Params{
		Spec: true,
		Name: "svc", Team: "t", Module: "example.com/svc", Owner: "acme",
		Port: 3000, SpecVersion: InitialSpecVersion,
	})

	files := map[string]string{}
	for _, f := range a.Files {
		files[f.Path] = f.Body
	}

	gen, ok := files["generate_clients.go"]
	if !ok {
		t.Fatal("no generate_clients.go")
	}
	if !strings.Contains(gen, "oapi-gen@"+OapiGenVersion+" generate self") {
		t.Errorf("generate_clients.go does not generate through oapi-gen %s", OapiGenVersion)
	}
	// Check go run independently of OapiGenCommand. A new checkout need
	// not have oapi-gen on PATH.
	if !strings.Contains(gen, "//go:generate go run github.com/") {
		t.Error("generate_clients.go does not run the generator with `go run`, so a checkout needs it installed")
	}
	if strings.Contains(gen, "go run github.com/ogen-go/ogen") {
		t.Error("generate_clients.go runs ogen directly, which takes every default and instruments with otel")
	}
}

// Here the module name carries a go- prefix that also appears on the built
// binary.
func TestGitignoreCoversTheBuiltBinary(t *testing.T) {
	r, err := Get("go-service")
	if err != nil {
		t.Fatal(err)
	}
	p := testParams()
	p.Name = "shlink-redirector"
	p.Module = "github.com/ChristopherScot/go-shlink-redirector"

	var ignore string
	for _, f := range r.Artifacts(p).Files {
		if f.Path == ".gitignore" {
			ignore = f.Body
		}
	}
	if ignore == "" {
		t.Fatal("go-service ships no .gitignore")
	}
	if !strings.Contains(ignore, "/go-shlink-redirector") {
		t.Errorf(".gitignore does not cover the built binary:\n%s", ignore)
	}
}

func TestBinaryNameComesFromTheModulePath(t *testing.T) {
	for _, tc := range []struct{ module, name, want string }{
		{"github.com/o/go-shlink-redirector", "shlink-redirector", "go-shlink-redirector"},
		{"github.com/o/widget", "widget", "widget"},
		{"github.com/o/platform/services/widget", "widget", "widget"},
		{"", "fallback", "fallback"},
	} {
		if got := (Params{Module: tc.module, Name: tc.name}).BinaryName(); got != tc.want {
			t.Errorf("BinaryName(%q) = %q, want %q", tc.module, got, tc.want)
		}
	}
}

// Artifacts renders the workflow separately from the project files. It once
// missed the alternate template and ran regen without a spec.
func TestSpeclessServiceGetsSpeclessCI(t *testing.T) {
	r, err := Get("go-service")
	if err != nil {
		t.Fatal(err)
	}
	p := testParams()
	p.Spec = false

	// Skip comment lines that explain the missing spec.
	var steps []string
	for _, line := range strings.Split(r.Artifacts(p).Workflow, "\n") {
		if t := strings.TrimSpace(line); t != "" && !strings.HasPrefix(t, "#") {
			steps = append(steps, line)
		}
	}
	wf := strings.Join(steps, "\n")
	for _, absent := range []string{"openapi.yml", "homelabctl regen", "info.version"} {
		if strings.Contains(wf, absent) {
			t.Errorf("specless CI runs %q, which this service has no source for:\n%s", absent, wf)
		}
	}
	for _, required := range []string{"docker/build-push-action", "check deploy"} {
		if !strings.Contains(wf, required) {
			t.Errorf("specless CI lost %q", required)
		}
	}
}

func TestSpecFirstServiceKeepsTheStalenessCheck(t *testing.T) {
	r, err := Get("go-service")
	if err != nil {
		t.Fatal(err)
	}
	wf := r.Artifacts(testParams()).Workflow
	check := strings.Index(wf, "./homelabctl regen --check")
	regen := strings.Index(wf, "./homelabctl regen\n")
	if check < 0 || regen < check {
		t.Error("spec-first CI must report a missing spec before regenerating")
	}
}

// The Node workflow once requested a GitHub Actions cache without setting up
// Buildx. Check both spec variants of each runtime that exports to this cache.
func TestWorkflowsSetUpBuildxForTheirCache(t *testing.T) {
	for _, name := range Names() {
		r, err := Get(name)
		if err != nil {
			t.Fatal(err)
		}
		for _, tc := range []struct {
			label string
			spec  bool
		}{{"spec-first", true}, {"specless", false}} {
			t.Run(name+"/"+tc.label, func(t *testing.T) {
				p := testParams()
				p.Spec = tc.spec
				wf := r.Artifacts(p).Workflow
				if !strings.Contains(wf, "cache-to: type=gha") {
					return // this workflow has no GitHub Actions cache export
				}
				if !strings.Contains(wf, "docker/setup-buildx-action") {
					t.Errorf("uses a gha cache without setting up buildx; the build fails on the docker driver:\n%s", wf)
				}
			})
		}
	}
}

// A caller once passed false to mean that spec generation was enabled. Check
// both settings to guard against another inversion.
func TestGenerateFollowsTheConfigsSpecSetting(t *testing.T) {
	r, err := Get("go-service")
	if err != nil {
		t.Fatal(err)
	}

	spec := testParams()
	if len(r.Generate(spec)) == 0 {
		t.Error("a spec-first service generates nothing; regen would be a no-op")
	}

	specless := testParams()
	specless.Spec = false
	if got := r.Generate(specless); len(got) != 0 {
		t.Errorf("a specless service would run %v, against a spec it does not have", got)
	}
}

// A project without a spec has no generated clients for main.go to describe.
func TestMainDocumentsWhatItOwns(t *testing.T) {
	r, err := Get("go-service")
	if err != nil {
		t.Fatal(err)
	}
	mainOf := func(p Params) string {
		for _, f := range r.Artifacts(p).Files {
			if f.Path == "main.go" {
				return f.Body
			}
		}
		t.Fatal("no main.go")
		return ""
	}

	spec := mainOf(testParams())
	for _, want := range []string{"THIS FILE IS YOURS", "api/, clients/", "deploy/*.yaml"} {
		if !strings.Contains(spec, want) {
			t.Errorf("spec-first main.go does not mention %q", want)
		}
	}

	p := testParams()
	p.Spec = false
	if s := mainOf(p); strings.Contains(s, "api/, clients/") {
		t.Error("specless main.go claims api/ and clients/, which it does not have")
	}
}

// The CLI author can edit the scaffold. The updater and release workflow must
// still agree on the archive name.
func TestCLIMainDocumentsItsCouplings(t *testing.T) {
	r, err := Get("go-cli")
	if err != nil {
		t.Fatal(err)
	}
	a := r.Artifacts(testParams())

	var mainGo, updateGo string
	for _, f := range a.Files {
		switch f.Path {
		case "main.go":
			mainGo = f.Body
		case "update.go":
			updateGo = f.Body
		}
	}
	for _, want := range []string{"THIS WHOLE REPO IS YOURS", "VERSION", "update.go"} {
		if !strings.Contains(mainGo, want) {
			t.Errorf("go-cli main.go does not mention %q", want)
		}
	}
	if strings.Contains(mainGo, "deploy/*.yaml") {
		t.Error("go-cli main.go names deploy/, which a CLI does not have")
	}

	// Check the archive name in both the downloader and release workflow.
	asset := testParams().Name + "_%s_%s.tar.gz"
	if !strings.Contains(updateGo, asset) {
		t.Errorf("update.go does not download %q", asset)
	}
	if !strings.Contains(a.Workflow, testParams().Name+"_${GOOS}_${GOARCH}.tar.gz") {
		t.Error("CI does not build the asset name update.go downloads")
	}
}

// A typo in a separate list of spec templates once gave a file an empty
// destination.
func TestEverySpecOnlyTemplateHasADestination(t *testing.T) {
	for _, name := range Names() {
		r, err := Get(name)
		if err != nil {
			t.Fatal(err)
		}
		e, ok := r.(embedded)
		if !ok {
			continue // no template map
		}
		for src, tm := range e.files {
			if tm.specOnly && tm.dst == "" {
				t.Errorf("%s: spec-only template %q has no destination", name, src)
			}
		}
	}
}

// A missing required template panics during rendering. The workflow has a
// separate field in Artifacts and no entry in Files.
func TestEveryDeclaredTemplateResolves(t *testing.T) {
	for _, name := range Names() {
		r, err := Get(name)
		if err != nil {
			t.Fatal(err)
		}
		for _, f := range r.Artifacts(testParams()).Files {
			if f.Path == "" {
				t.Errorf("%s: a file was rendered with no destination", name)
			}
			if f.Body == "" {
				t.Errorf("%s: %s rendered empty", name, f.Path)
			}
		}
	}
}

// A valid manifest can still be stale. Go and Node service workflows
// render the config and compare tracked files under deploy/ with Git.
func TestWorkflowsCheckManifestsAgainstConfig(t *testing.T) {
	for _, tc := range []struct {
		name    string
		runtime string
		spec    bool
	}{
		{"go-service spec-first", "go-service", true},
		{"go-service specless", "go-service", false},
		{"node-service", "node-service", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r, err := Get(tc.runtime)
			if err != nil {
				t.Fatal(err)
			}
			p := testParams()
			p.Spec = tc.spec
			wf := r.Artifacts(p).Workflow
			if !strings.Contains(wf, "homelabctl render") {
				t.Error("CI does not re-render, so a stale manifest ships unnoticed")
			}
			if !strings.Contains(wf, "git diff --exit-code -- deploy/") {
				t.Error("CI renders but does not diff, so the render proves nothing")
			}
		})
	}
}

// Action inputs such as go-version-file and cache-dependency-path use paths
// relative to the repository root, even if shell steps run in a service
// directory.
func TestSetupActionsGetRepoRootPathsInAMonorepo(t *testing.T) {
	for _, tc := range []struct {
		runtime string
		inputs  []string
	}{
		// The tag job also reads the spec from the repository root.
		{"go-service", []string{
			"go-version-file: services/svc/go.mod",
			"cache-dependency-path: services/svc/go.sum",
			"spec=services/svc/openapi.yml",
		}},
		{"go-cli", []string{"go-version-file: services/svc/go.mod", "cache-dependency-path: services/svc/go.sum"}},
		{"node-service", []string{"cache-dependency-path: services/svc/package-lock.json"}},
	} {
		r, err := Get(tc.runtime)
		if err != nil {
			t.Fatal(err)
		}
		p := testParams()
		p.PathFilter = "services/svc"
		wf := r.Artifacts(p).Workflow

		for _, want := range tc.inputs {
			if !strings.Contains(wf, want) {
				t.Errorf("%s: workflow missing %q", tc.runtime, want)
			}
		}
	}
}

// The explicit prerelease version must win over the merged default. Stub Git
// to stop at tag creation before the push.
func TestGoServiceTagsTheSpecVersion(t *testing.T) {
	if err := exec.Command("yq", "--yaml-fix-merge-anchor-to-spec", "-n", "true").Run(); err != nil {
		t.Skipf("need yq with YAML merge support: %v", err)
	}
	r, err := Get("go-service")
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	writeFile(t, filepath.Join(dir, "workflow.yaml"), r.Artifacts(testParams()).Workflow)
	writeFile(t, filepath.Join(dir, "openapi.yml"), `openapi: 3.0.3
x-build: &defaults
  version: 9.0.0
info:
  title: Widget
  version: "1.2.3-rc.1"
  <<: *defaults
paths: {}
`)
	step := runIn(t, dir, "yq", "-r", `.jobs.tag.steps[] | select(.id == "spec") | .run`, "workflow.yaml")
	const git = `git() {
  case "$1" in
    ls-remote) return 2 ;;
    tag) echo "$2"; exit 0 ;;
    *) exit 1 ;;
  esac
}
`
	if got := runIn(t, dir, "bash", "-e", "-c", git+step); got != "v1.2.3-rc.1\n" {
		t.Errorf("expected tag v1.2.3-rc.1, got %q", got)
	}
}

// The npm publish job needs id-token permission to request an OIDC token.
func TestTypeScriptClientPublishesByOIDC(t *testing.T) {
	r, err := Get("go-service")
	if err != nil {
		t.Fatal(err)
	}
	p := testParams()
	p.Spec = true
	a := r.Artifacts(p)

	// Trusted publishing identifies the workflow by filename. Use the
	// shared publish.yaml.
	wf := a.PublishWorkflow
	if wf == "" {
		t.Fatal("no publish workflow")
	}

	for _, want := range []string{"id-token: write", "npm publish --provenance"} {
		if !strings.Contains(wf, want) {
			t.Errorf("publish workflow missing %q", want)
		}
	}

	// The per-service workflow has a different filename.
	if strings.Contains(a.Workflow, "npm publish") {
		t.Error("the service workflow still publishes; that is publish.yaml's job")
	}
	for _, unwanted := range []string{"NPM_TOKEN", "NODE_AUTH_TOKEN"} {
		if strings.Contains(wf, unwanted) {
			t.Errorf("workflow uses %s; trusted publishing needs no stored credential", unwanted)
		}
	}
}

// Regen may replace generate_clients.go, but it must preserve the author's
// directives in generate.go and endpoints in openapi.yml. Rewriting the spec
// from its template once erased a service's API.
func TestRegenRewritesOnlyGeneratedFiles(t *testing.T) {
	r, err := Get("go-service")
	if err != nil {
		t.Fatal(err)
	}
	files := r.SpecFiles()
	set := map[string]bool{}
	for _, f := range files {
		set[f] = true
	}

	for _, authored := range []string{"openapi.yml", "server.go", "config.yaml", "main.go", "generate.go"} {
		if set[authored] {
			t.Errorf("regen would overwrite %s, which the author owns", authored)
		}
	}
	for _, generated := range []string{"generate_clients.go", "clients/ts/package.json"} {
		if !set[generated] {
			t.Errorf("regen does not rewrite %s; a template fix would never reach existing services", generated)
		}
	}

	// oapi-gen reads pagination and security settings from the spec.
	// Comparing the resulting clients with starter templates gave false
	// stale-file errors on paginated APIs (issue #66).
	for _, generated := range []string{"api/client.go", "clients/ts/index.ts", "clients/ts/resilience.ts"} {
		if set[generated] {
			t.Errorf("regen renders %s, which the generator owns and derives from the spec", generated)
		}
	}
}

// The output flag, rendered client sources and package files must agree on one
// directory. The config in that directory must still resolve the service's
// spec.
func TestEverythingAgreesOnTheClientDirectory(t *testing.T) {
	r, err := Get("go-service")
	if err != nil {
		t.Fatal(err)
	}
	files := map[string]string{}
	for _, f := range r.Artifacts(testParams()).Files {
		files[f.Path] = f.Body
	}

	// List the expected files so the test also catches a missing source.
	for _, name := range []string{
		"index.ts", "paging.ts", "resilience.ts",
		"package.json", "openapi-ts.config.ts", "tsconfig.json",
	} {
		if _, ok := files[TSClientDir+"/"+name]; !ok {
			var elsewhere string
			for path := range files {
				if strings.HasSuffix(path, "/"+name) {
					elsewhere = path
					break
				}
			}
			if elsewhere != "" {
				t.Errorf("%s is rendered to %s, not under %s, so the client is split across two directories",
					name, elsewhere, TSClientDir)
				continue
			}
			t.Errorf("%s is not rendered under %s", name, TSClientDir)
		}
	}

	gen, ok := files["generate_clients.go"]
	if !ok {
		t.Fatal("no generate_clients.go")
	}
	if !strings.Contains(gen, "--ts-out "+TSClientDir+" ") {
		t.Errorf("the directive does not send --ts-out to %s:\n%s", TSClientDir, gen)
	}

	cfg, ok := files[TSClientDir+"/openapi-ts.config.ts"]
	if !ok {
		t.Fatalf("no %s/openapi-ts.config.ts, so the generator has nothing to read", TSClientDir)
	}
	// Resolve the rendered path from the package directory. Counting ../
	// segments here would repeat the production logic.
	spec := specPathFrom(t, cfg)
	if got := resolveFrom(TSClientDir, spec); got != "openapi.yml" {
		t.Errorf("the config's spec path %q resolves to %q from %s, want the service's openapi.yml",
			spec, got, TSClientDir)
	}
}

// Accept either quote style in the generated TypeScript config.
var (
	specDoubleQuoted = regexp.MustCompile(`input:\s*"([^"]*)"`)
	specSingleQuoted = regexp.MustCompile(`input:\s*'([^']*)'`)
)

// specPathFrom extracts the input path from openapi-ts.config.ts.
func specPathFrom(t *testing.T, cfg string) string {
	t.Helper()
	for _, re := range []*regexp.Regexp{specDoubleQuoted, specSingleQuoted} {
		if m := re.FindStringSubmatch(cfg); m != nil {
			return m[1]
		}
	}
	t.Fatalf("openapi-ts.config.ts names no input path:\n%s", cfg)
	return ""
}

// resolveFrom resolves a slash-separated path inside the scaffold without
// depending on host filesystem conventions.
func resolveFrom(dir, rel string) string {
	segs := strings.Split(dir, "/")
	for _, part := range strings.Split(rel, "/") {
		switch part {
		case "..":
			if len(segs) == 0 {
				return "<above the service root>"
			}
			segs = segs[:len(segs)-1]
		case ".", "":
		default:
			segs = append(segs, part)
		}
	}
	return strings.Join(segs, "/")
}

// A moving generator version can change output in CI without any change to the
// spec.
func TestTheScaffoldedGeneratorIsPinned(t *testing.T) {
	// A shortened version like v0.1 can resolve to a newer patch release.
	if !versionRE.MatchString(OapiGenVersion) {
		t.Errorf("OapiGenVersion is %q, want a full release tag like v0.1.2", OapiGenVersion)
	}
}

// Ask the pinned generator for the flags in the scaffold's directive. An older
// release can have a valid tag but lack the generate self command.
func TestThePinnedGeneratorAcceptsTheDirective(t *testing.T) {
	if testing.Short() {
		t.Skip("downloads the pinned generator")
	}
	argv := append(strings.Fields(testParams().OapiGenCommand()), "generate", "self", "--help")
	out, err := exec.Command(argv[0], argv[1:]...).CombinedOutput()
	if err != nil {
		t.Fatalf("%s: %v\n%s", strings.Join(argv, " "), err, out)
	}
	// Cobra can print the parent command's help and exit successfully. The
	// flags distinguish generate self from generate.
	for _, flag := range []string{"--ts-out", "--npm-package"} {
		if !strings.Contains(string(out), flag) {
			t.Errorf("oapi-gen %s has no %s: the scaffolded directive would fail",
				OapiGenVersion, flag)
		}
	}
}

// A Node service can import a sibling client through a file: dependency.
// Docker needs the repository root in its build context to include that
// client.
func TestNodeServiceBuildsFromTheRepoRoot(t *testing.T) {
	r, err := Get("node-service")
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct{ pathFilter, wantFile string }{
		{"", "file: Dockerfile"},
		{"services/svc", "file: services/svc/Dockerfile"},
	} {
		p := testParams()
		p.PathFilter = tc.pathFilter
		a := r.Artifacts(p)

		// In a monorepo the Dockerfile sits below the context root.
		if !strings.Contains(a.Workflow, "context: .") {
			t.Errorf("PathFilter %q: build context is not the repo root", tc.pathFilter)
		}
		if !strings.Contains(a.Workflow, tc.wantFile) {
			t.Errorf("PathFilter %q: workflow missing %q", tc.pathFilter, tc.wantFile)
		}

		// Use Dockerfile.dockerignore for exclusions beside the
		// service Dockerfile. Docker looks for a plain .dockerignore
		// at the context root.
		var found bool
		for _, f := range a.Files {
			if f.Path == "Dockerfile.dockerignore" {
				found = true
			}
			if f.Path == ".dockerignore" {
				t.Errorf("PathFilter %q: a plain .dockerignore is never read from a root context", tc.pathFilter)
			}
		}
		if !found {
			t.Errorf("PathFilter %q: no Dockerfile.dockerignore", tc.pathFilter)
		}
	}
}

func TestGoTUIIsACLIThatDraws(t *testing.T) {
	r, err := Get("go-tui")
	if err != nil {
		t.Fatal(err)
	}
	p := testParams()
	a := r.Artifacts(p)

	if a.Deployable {
		t.Error("go-tui should not be deployable")
	}
	if a.Dockerfile != "" {
		t.Error("go-tui should have no Dockerfile")
	}

	files := map[string]string{}
	for _, f := range a.Files {
		files[f.Path] = f.Body
	}

	if _, ok := files["model.go"]; !ok {
		t.Error("no model.go")
	}
	// The TUI uses the CLI release and update conventions.
	for _, want := range []string{"update.go", "completion.go", "VERSION"} {
		if _, ok := files[want]; !ok {
			t.Errorf("missing %s", want)
		}
	}

	// Bubble Tea v1 and v2 have incompatible APIs.
	if !strings.Contains(files["go.mod"], "charm.land/bubbletea/v2") {
		t.Error("go.mod does not require bubbletea v2 at its charm.land path")
	}

	// The root command should launch the TUI on a bare invocation.
	if !strings.Contains(files["main.go"], "RunE:") {
		t.Error("root command has no RunE, so the bare command cannot start the TUI")
	}
}

// For a monorepo tool such as pokedex-tui, GitHub stores releases on the
// parent repository. A lookup using the tool's name would miss them.
func TestSelfUpdateNamesTheRepoThatHoldsTheReleases(t *testing.T) {
	for _, tc := range []struct {
		name, module, want string
	}{
		{"dedicated repo", "github.com/owner/svc", "svc"},
		{"monorepo", "github.com/owner/mono/services/svc", "mono"},
		{"module with no host", "svc", "svc"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p := testParams()
			p.Module = tc.module
			if got := p.RepoName(); got != tc.want {
				t.Errorf("RepoName() = %q, want %q", got, tc.want)
			}
		})
	}

	// Check the constant in both generated updaters.
	for _, rt := range []string{"go-cli", "go-tui"} {
		r, err := Get(rt)
		if err != nil {
			t.Fatal(err)
		}
		p := testParams()
		p.Module = "github.com/owner/mono/services/svc"
		p.PathFilter = "services/svc"

		for _, f := range r.Artifacts(p).Files {
			if f.Path != "update.go" {
				continue
			}
			if !strings.Contains(f.Body, `repoName = "mono"`) {
				t.Errorf("%s: update.go does not name the parent repo", rt)
			}
		}
	}
}

// All services in a repository share publish.yaml. It finds clients by package
// path so adding a service needs no workflow edit.
func TestPublishWorkflowIsIdenticalEverywhere(t *testing.T) {
	r, err := Get("go-service")
	if err != nil {
		t.Fatal(err)
	}

	standalone := r.Artifacts(testParams()).PublishWorkflow
	if standalone == "" {
		t.Fatal("go-service ships no publish workflow")
	}

	mono := testParams()
	mono.Name = "other"
	mono.PathFilter = "services/other"
	if got := r.Artifacts(mono).PublishWorkflow; got != standalone {
		t.Error("the publish workflow differs between layouts; it must be identical to be written once per repo")
	}

	for _, name := range []string{"svc", "other", "services/svc"} {
		if strings.Contains(standalone, name) {
			t.Errorf("publish workflow mentions %q; it must be service-agnostic", name)
		}
	}
	if !strings.Contains(standalone, "clients/ts/package.json") {
		t.Error("publish workflow does not search for generated clients")
	}
}

func TestOnlySpecFirstServicesShipAPublishWorkflow(t *testing.T) {
	for _, name := range Names() {
		r, err := Get(name)
		if err != nil {
			t.Fatal(err)
		}
		p := testParams()
		got := r.Artifacts(p).PublishWorkflow

		// The Go service generates a TypeScript client when the spec
		// is enabled.
		want := name == "go-service"
		if (got != "") != want {
			t.Errorf("%s: publish workflow present = %v, want %v", name, got != "", want)
		}
	}

	r, _ := Get("go-service")
	p := testParams()
	p.Spec = false
	if r.Artifacts(p).PublishWorkflow != "" {
		t.Error("a specless service ships a publish workflow with nothing to publish")
	}
}

// npm package scopes must be lowercase even if the GitHub owner uses mixed
// case.
func TestNPMScopeIsLowercased(t *testing.T) {
	p := testParams()
	p.Owner = "ChristopherScot"
	if got := p.NPMScope(); got != "christopherscot" {
		t.Errorf("NPMScope() = %q, want christopherscot", got)
	}
	if strings.Contains(p.Module, "christopherscot") && !strings.Contains(p.Module, "ChristopherScot") {
		t.Error("lowercasing leaked into the module path")
	}
}

// The repository URL in package.json must match GitHub's OIDC claim for npm
// provenance, including the owner's casing.
func TestGeneratedClientCarriesItsRepositoryURL(t *testing.T) {
	r, err := Get("go-service")
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name   string
		params func() Params
		want   string
	}{
		{"standalone", func() Params {
			p := testParams()
			p.Owner = "ChristopherScot"
			p.Module = "github.com/ChristopherScot/svc"
			return p
		}, "https://github.com/ChristopherScot/svc"},
		{"monorepo", func() Params {
			p := testParams()
			p.Owner = "ChristopherScot"
			p.Module = "github.com/ChristopherScot/mono/services/svc"
			p.PathFilter = "services/svc"
			return p
		}, "https://github.com/ChristopherScot/mono"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p := tc.params()
			if got := p.RepoURL(); got != tc.want {
				t.Errorf("RepoURL() = %q, want %q", got, tc.want)
			}

			var pkg string
			for _, f := range r.Artifacts(p).Files {
				if f.Path == "clients/ts/package.json" {
					pkg = f.Body
				}
			}
			if pkg == "" {
				t.Fatal("no generated client package.json")
			}
			if !strings.Contains(pkg, tc.want) {
				t.Errorf("package.json does not carry the repository URL:\n%s", pkg)
			}
			if !strings.Contains(pkg, `"@christopherscot/`) {
				t.Errorf("npm scope is not lowercased:\n%s", pkg)
			}
		})
	}
}

// npm start runs server.ts. The container runs the Vite bundle, and tsc checks
// the source without emitting files.
func TestNodeServiceIsTypeScriptWithNoBuildStep(t *testing.T) {
	r, err := Get("node-service")
	if err != nil {
		t.Fatal(err)
	}
	a := r.Artifacts(testParams())

	files := map[string]string{}
	for _, f := range a.Files {
		files[f.Path] = f.Body
	}

	for _, want := range []string{"server.ts", "server.test.ts", "tsconfig.json"} {
		if _, ok := files[want]; !ok {
			t.Errorf("no %s", want)
		}
	}
	if _, ok := files["server.js"]; ok {
		t.Error("still ships server.js")
	}

	if !strings.Contains(files["tsconfig.json"], `"noEmit": true`) {
		t.Error("tsconfig emits output; the point is that Node runs the source")
	}
	if !strings.Contains(files["package.json"], `"start": "node server.ts"`) {
		t.Error("start does not run the TypeScript source")
	}
	// The dev script watches the Vite bundle. dev:fast watches the
	// TypeScript source with Node.
	for _, want := range []string{`"dev":`, `"dev:fast": "node --watch server.ts"`} {
		if !strings.Contains(files["package.json"], want) {
			t.Errorf("package.json missing %s", want)
		}
	}
	if !strings.Contains(files["package.json"], "vite build --watch") {
		t.Error("the default dev loop does not go through Vite, so it does not match what ships")
	}
	// Keep both watchers under concurrently so Ctrl-C can stop them
	// together.
	if !strings.Contains(files["package.json"], "concurrently") {
		t.Error("dev backgrounds a process without a supervisor to kill it")
	}

	// The bundled image can include sibling dependencies without shipping
	// node_modules.
	if !strings.Contains(a.Dockerfile, `CMD ["server.js"]`) {
		t.Error("the image does not start the bundle")
	}
	if strings.Contains(a.Dockerfile, "node_modules ./node_modules") {
		t.Error("the image still copies node_modules; the bundle should make that unnecessary")
	}

	// Local execution relies on type stripping. Reject TypeScript syntax
	// that requires code generation.
	if !strings.Contains(files["tsconfig.json"], `"erasableSyntaxOnly": true`) {
		t.Error("tsconfig allows syntax Node's type stripping cannot execute")
	}

	if !strings.Contains(files["package.json"], `"typecheck"`) {
		t.Error("no typecheck script; stripping types is not checking them")
	}
	// CI reaches the type check through make test.
	if !strings.Contains(a.Workflow, "run: make test") {
		t.Error("CI does not call make test, so it does not typecheck either")
	}
	var mk string
	for _, f := range a.Files {
		if f.Path == "Makefile" {
			mk = f.Body
		}
	}
	if !strings.Contains(mk, "npm run typecheck") {
		t.Error("make test does not typecheck; stripping types is not checking them")
	}
}

// Importing the server in a test should leave the listener closed. The startup
// guard must recognise both filenames or the container can exit without
// serving a request.
func TestStartupGuardMatchesBothEntrypoints(t *testing.T) {
	r, err := Get("node-service")
	if err != nil {
		t.Fatal(err)
	}
	var server string
	for _, f := range r.Artifacts(testParams()).Files {
		if f.Path == "server.ts" {
			server = f.Body
		}
	}
	if server == "" {
		t.Fatal("no server.ts")
	}
	for _, want := range []string{"server.ts", "server.js"} {
		if !strings.Contains(server, "endsWith('"+want+"')") {
			t.Errorf("the startup guard does not match %s; that entrypoint would start nothing", want)
		}
	}
}

// Use a mixed-case owner and inspect comments too. A client once had the
// correct lowercase package name but an install example that npm rejected.
func TestNPMScopesAreLowercase(t *testing.T) {
	p := testParams()
	p.Owner = "ChristopherScot"
	p.Spec = true

	for _, name := range Names() {
		r, err := Get(name)
		if err != nil {
			t.Fatalf("Get(%q) = %v", name, err)
		}
		for _, f := range r.Artifacts(p).Files {
			for i, line := range strings.Split(f.Body, "\n") {
				for _, at := range scopeMentions(line) {
					if at != strings.ToLower(at) {
						t.Errorf("%s: %s:%d names scope %q; npm rejects an uppercase scope",
							name, f.Path, i+1, at)
					}
				}
			}
		}
	}
}

// scopeMentions collects likely npm scopes from @scope/name references.
func scopeMentions(line string) []string {
	var out []string
	for _, part := range strings.Split(line, "@")[1:] {
		scope, _, ok := strings.Cut(part, "/")
		if !ok || scope == "" || strings.ContainsAny(scope, " \t'\"`") {
			continue
		}
		out = append(out, scope)
	}
	return out
}

// The Go and TypeScript clients must agree on the header names the servers
// read. RFC 6648 deprecated the X- prefix.
func TestClientHeadersAgreeAcrossTemplates(t *testing.T) {
	p := testParams()
	p.Spec = true
	r, err := Get("go-service")
	if err != nil {
		t.Fatal(err)
	}

	bodies := map[string]string{}
	for _, f := range r.Artifacts(p).Files {
		bodies[f.Path] = f.Body
	}

	for path, body := range bodies {
		if strings.Contains(body, "X-Client-") {
			t.Errorf("%s uses an X- prefixed header; RFC 6648 deprecated it", path)
		}
	}

	for _, h := range []string{"Client-Name", "Client-Version"} {
		for _, path := range []string{"api/client.go", "clients/ts/resilience.ts"} {
			body, ok := bodies[path]
			if !ok {
				t.Fatalf("no %s in the artifacts", path)
			}
			if !strings.Contains(body, h) {
				t.Errorf("%s does not send %s, so the server logs it empty", path, h)
			}
		}
	}
}

// Read the image name from config.yaml in CI. A literal in the workflow can
// leave CI pushing to the old repository after a rename.
func TestWorkflowAsksForTheImageRatherThanBakingItIn(t *testing.T) {
	for _, id := range Names() {
		t.Run(id, func(t *testing.T) {
			r, err := Get(id)
			if err != nil {
				t.Fatal(err)
			}
			// Go services select different workflows with and without a
			// spec.
			for _, spec := range []bool{true, false} {
				a := r.Artifacts(Params{
					Name:   "svc",
					Team:   "t",
					Module: "github.com/o/svc",
					Owner:  "o",
					Image:  "ghcr.io/o/custom-image-name",
					Port:   3000,
					Spec:   spec,
				})
				if !strings.Contains(a.Workflow, "docker/metadata-action") {
					t.Skip("this runtime publishes no image")
				}
				if strings.Contains(a.Workflow, "ghcr.io/o/custom-image-name") {
					t.Errorf("spec=%v: the image name is baked into the workflow:\n%s", spec, a.Workflow)
				}
				if !strings.Contains(a.Workflow, "homelabctl image") {
					t.Errorf("spec=%v: the workflow does not ask homelabctl for the image name", spec)
				}
				if !strings.Contains(a.Workflow, "steps.image.outputs.ref") {
					t.Errorf("spec=%v: metadata-action does not read the resolved image", spec)
				}
			}
		})
	}
}

func TestWorkflowInstallsHomelabctlBeforeAskingForTheImage(t *testing.T) {
	for _, id := range Names() {
		t.Run(id, func(t *testing.T) {
			r, err := Get(id)
			if err != nil {
				t.Fatal(err)
			}
			for _, spec := range []bool{true, false} {
				a := r.Artifacts(Params{
					Name: "svc", Team: "t", Module: "github.com/o/svc",
					Owner: "o", Image: "ghcr.io/o/svc", Port: 3000, Spec: spec,
				})
				ask := strings.Index(a.Workflow, "homelabctl image")
				if ask < 0 {
					t.Skip("this runtime publishes no image")
				}
				install := strings.Index(a.Workflow, "homelabctl_linux_amd64.tar.gz")
				if install < 0 {
					t.Fatalf("spec=%v: the workflow asks for the image but never installs homelabctl", spec)
				}
				if install > ask {
					t.Errorf("spec=%v: the workflow asks for the image before installing homelabctl", spec)
				}
			}
		})
	}
}

// Projects share a set of Make targets so developers can run the same commands
// across runtimes.
func TestEveryRuntimeShipsAMakefile(t *testing.T) {
	for _, name := range Names() {
		t.Run(name, func(t *testing.T) {
			r, err := Get(name)
			if err != nil {
				t.Fatalf("Get(%q) = %v", name, err)
			}

			var body string
			for _, f := range r.Artifacts(testParams()).Files {
				if f.Path == "Makefile" {
					body = f.Body
				}
			}
			if body == "" {
				t.Fatal("no Makefile: `make test` has to mean the same thing everywhere")
			}

			for _, target := range []string{"build:", "test:", "run:", "regen:", "clean:", "help:"} {
				if !strings.Contains(body, "\n"+target) {
					t.Errorf("no %s target", strings.TrimSuffix(target, ":"))
				}
			}

			// Local recipes in Makefile.local survive init --overwrite
			// Makefile.
			if !strings.Contains(body, "-include Makefile.local") {
				t.Error("does not include Makefile.local, so local additions are lost on regenerate")
			}
		})
	}
}

// These tools have no service config. An unused dependency makes a no-op regen
// recipe fail the test.
func TestToolRegenTidiesModule(t *testing.T) {
	for _, name := range []string{"go-cli", "go-tui", "go-mobile"} {
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			writeFile(t, filepath.Join(dir, "Makefile"), renderedMakefile(t, name))
			writeFile(t, filepath.Join(dir, "main.go"), "package main\nfunc main() {}\n")
			mod := filepath.Join(dir, "go.mod")
			writeFile(t, mod, "module example.org/tool\n\ngo 1.27\n\nrequire example.org/unused v1.0.0\n")
			t.Setenv("GOPROXY", "off")
			t.Setenv("GOWORK", "off")
			runIn(t, dir, "make", "regen")
			b, err := os.ReadFile(mod)
			if err != nil || strings.Contains(string(b), "example.org/unused") {
				t.Fatalf("expected a tidy module, got %q (err %v)", b, err)
			}
		})
	}
}

// Use the same section order across scaffolds and leave a TODO for
// project-specific instructions.
func TestEveryRuntimeShipsAReadme(t *testing.T) {
	for _, name := range Names() {
		t.Run(name, func(t *testing.T) {
			r, err := Get(name)
			if err != nil {
				t.Fatalf("Get(%q) = %v", name, err)
			}

			var body string
			for _, f := range r.Artifacts(testParams()).Files {
				if f.Path == "README.md" {
					body = f.Body
				}
			}
			if body == "" {
				t.Fatal("no README.md")
			}

			at := -1
			for _, want := range []string{"## Usage", "## Build", "## Testing", "## Deploy"} {
				i := strings.Index(body, want)
				if i < 0 {
					t.Errorf("no %q heading", want)
					continue
				}
				if i < at {
					t.Errorf("%q is out of order", want)
				}
				at = i
			}

			if !strings.Contains(body, "TODO") {
				t.Error("Usage should be a TODO: the scaffold cannot know what this is for")
			}
		})
	}
}

// CI and local tests used to diverge. The mobile workflow ran go test without
// the Makefile's race detector.
func TestCIRunsMakeTest(t *testing.T) {
	for _, name := range Names() {
		t.Run(name, func(t *testing.T) {
			r, err := Get(name)
			if err != nil {
				t.Fatalf("Get(%q) = %v", name, err)
			}
			steps := r.Artifacts(testParams()).Workflow

			if !strings.Contains(steps, "run: make test") {
				t.Error("CI does not call `make test`, so the Makefile's claim is false")
			}
			for _, dup := range []string{"run: go test", "run: npm test", "run: go vet"} {
				if strings.Contains(steps, dup) {
					t.Errorf("CI still spells out %q itself", dup)
				}
			}
		})
	}
}

// A go build ./... recipe can succeed without writing an executable. Check
// that the Go Makefiles specify an output path.
func TestMakeBuildProducesABinary(t *testing.T) {
	for _, name := range Names() {
		t.Run(name, func(t *testing.T) {
			r, err := Get(name)
			if err != nil {
				t.Fatalf("Get(%q) = %v", name, err)
			}
			var mk string
			for _, f := range r.Artifacts(testParams()).Files {
				if f.Path == "Makefile" {
					mk = f.Body
				}
			}
			if mk == "" {
				t.Fatal("no Makefile")
			}
			// Node builds a bundle with npm.
			if strings.Contains(mk, "npm run build") {
				return
			}
			// The Makefile may mention go build ./... in a comment.
			if strings.Contains(mk, "\tgo build ./...") {
				t.Error("`go build ./...` discards the binary; name the package and pass -o")
			}
			if !strings.Contains(mk, "go build -o") {
				t.Error("build does not write a binary anywhere")
			}
		})
	}
}

// The first commit has no HEAD~1. A history-based release check skipped
// nvdiff's first release, so the workflows now query GitHub for a release by
// tag.
func TestReleaseGateDoesNotDependOnGitHistory(t *testing.T) {
	for _, name := range []string{"go-cli", "go-tui", "go-mobile"} {
		r, err := Get(name)
		if err != nil {
			t.Fatalf("runtime %q: %v", name, err)
		}
		a := r.Artifacts(testParams())
		if a.Workflow == "" {
			continue
		}
		var live []string
		for _, l := range strings.Split(a.Workflow, "\n") {
			if t := strings.TrimSpace(l); t != "" && !strings.HasPrefix(t, "#") {
				live = append(live, l)
			}
		}
		yaml := strings.Join(live, "\n")
		for _, banned := range []string{"HEAD~1", "git diff", "fetch-depth"} {
			if strings.Contains(yaml, banned) {
				t.Errorf("%s: release gate still reads git history (%q); a first commit has none", name, banned)
			}
		}
		if !strings.Contains(yaml, "gh api") || !strings.Contains(yaml, "releases/tags/") {
			t.Errorf("%s: gate should ask GitHub whether the release exists", name)
		}
	}
}

// A push-only condition can let workflow_dispatch start the workflow but skip
// its release job.
func TestReleaseJobAcceptsManualDispatch(t *testing.T) {
	for _, name := range []string{"go-cli", "go-tui", "go-mobile"} {
		r, err := Get(name)
		if err != nil {
			t.Fatalf("runtime %q: %v", name, err)
		}
		a := r.Artifacts(testParams())
		if a.Workflow == "" || !strings.Contains(a.Workflow, "workflow_dispatch") {
			continue
		}
		if strings.Contains(a.Workflow, "if: github.event_name == 'push' && github.ref") {
			t.Errorf("%s: release job excludes workflow_dispatch, so the declared manual trigger can never release", name)
		}
	}
}

// A missing release and an authentication failure both give gh a nonzero
// status. The workflow looks for GitHub's Not Found message before publishing.
// Treating other errors as a missing release risks overwriting existing
// assets.
func TestReleaseGateFailsClosedOnAnErrorItCannotClassify(t *testing.T) {
	for _, name := range []string{"go-cli", "go-tui", "go-mobile"} {
		r, err := Get(name)
		if err != nil {
			t.Fatalf("runtime %q: %v", name, err)
		}
		a := r.Artifacts(testParams())
		if a.Workflow == "" {
			continue
		}
		var live []string
		for _, l := range strings.Split(a.Workflow, "\n") {
			if t := strings.TrimSpace(l); t != "" && !strings.HasPrefix(t, "#") {
				live = append(live, l)
			}
		}
		yaml := strings.Join(live, "\n")

		if !strings.Contains(yaml, `"message": *"Not Found"`) {
			t.Errorf("%s: gate does not require a definite Not Found to release", name)
		}
		if !strings.Contains(yaml, "exit 1") {
			t.Errorf("%s: gate does not fail the job on an unclassifiable error", name)
		}
		if strings.Contains(yaml, `gh release view "$tag" >/dev/null 2>&1`) {
			t.Errorf("%s: gate still treats any non-zero exit as not-released", name)
		}
	}
}

// A sibling client needs its own build before the service can use dist/. The
// install hook for a file: dependency can run before its TypeScript compiler
// is available.
func TestNodeServiceBuildsASiblingClient(t *testing.T) {
	a := nodeServiceArtifacts(t)
	if a.Dockerfile == "" {
		t.Fatal("node-service has no Dockerfile")
	}
	// Look for the Docker instruction to avoid matching a path in prose.
	run := "RUN " + clientBuildCmd
	if !strings.Contains(a.Dockerfile, run) {
		t.Errorf("the Dockerfile has no %q line; nothing builds a sibling generated client", run)
	}
	install := strings.Index(a.Dockerfile, "RUN npm ci")
	if install < 0 {
		t.Fatal("the Dockerfile does not run npm ci")
	}
	if strings.Index(a.Dockerfile, run) > install {
		t.Error("the client is built after npm ci, which is too late")
	}
}

// The service type check also needs the generated client's dist/ directory.
func TestNodeServiceMakefileBuildsASiblingClient(t *testing.T) {
	makefile := fileBody(t, nodeServiceArtifacts(t), "Makefile")
	// Accept either a visible command or one prefixed with @.
	if !strings.Contains(makefile, "\n\t@"+clientBuildCmd+"\n") && !strings.Contains(makefile, "\n\t"+clientBuildCmd+"\n") {
		t.Errorf("the Makefile has no %q recipe line; nothing builds a sibling generated client", clientBuildCmd)
	}

	// CI may have populated node_modules before make test. Keep client as
	// a prerequisite of deps even then.
	if !strings.Contains(makefile, "deps: client node_modules") {
		t.Error("client is not a prerequisite of deps; a pre-installed " +
			"node_modules will skip it, which is what CI does")
	}
}

// The Dockerfile and Makefile should invoke one client build script. Separate
// recipes once diverged on npm ci versus npm install.
func TestNodeServiceClientBuildRecipeIsWrittenOnce(t *testing.T) {
	a := nodeServiceArtifacts(t)

	script := fileBody(t, a, clientBuildScript)
	// The client has a committed lockfile. npm install can rewrite it.
	commands := stripComments(script)
	if !strings.Contains(commands, "npm ci") || strings.Contains(commands, "npm install") {
		t.Errorf("%s installs the client with something other than npm ci", clientBuildScript)
	}
	if !strings.Contains(script, "npm run build") {
		t.Errorf("%s does not build the client", clientBuildScript)
	}
	// Stop on a failed client build. Check the setting at the start of a
	// line so a comment cannot satisfy the test.
	if !strings.Contains(script, "\nset -e") {
		t.Errorf("%s does not stop on a failed client build", clientBuildScript)
	}

	// Include cd in the pattern to distinguish a client build from the
	// service's own npm ci and npm run build. Match the commands on one
	// line without assuming how the script discovers client paths.
	recipe := regexp.MustCompile(`cd [^\n]*npm ci[^\n]*npm run build`)
	if !recipe.MatchString(commands) {
		t.Fatalf("%s no longer installs a client and builds it; this test needs a new marker", clientBuildScript)
	}
	others := map[string]string{"Dockerfile": a.Dockerfile, "workflow": a.Workflow, "publish workflow": a.PublishWorkflow}
	for _, f := range a.Files {
		if f.Path != clientBuildScript {
			others[f.Path] = f.Body
		}
	}
	for name, body := range others {
		if recipe.MatchString(stripComments(body)) {
			t.Errorf("%s restates the client build recipe instead of running the script", name)
		}
	}
}

// stripComments removes whole-line # comments so prose cannot satisfy a
// command check. It leaves trailing comments in place.
func stripComments(body string) string {
	var code []string
	for _, l := range strings.Split(body, "\n") {
		if !strings.HasPrefix(strings.TrimSpace(l), "#") {
			code = append(code, l)
		}
	}
	return strings.Join(code, "\n")
}

// Init writes files without an execute bit, so both build recipes invoke the
// client script through sh.
const (
	clientBuildScript = "scripts/build-clients.sh"
	clientBuildCmd    = "sh " + clientBuildScript
)

// Node's client dependencies come from package.json, independent of the
// service's own spec setting.
func nodeServiceArtifacts(t *testing.T) Artifacts {
	t.Helper()
	r, err := Get("node-service")
	if err != nil {
		t.Fatal(err)
	}
	return r.Artifacts(testParams())
}

// fileBody returns the rendered file at path or fails the test if it is
// missing.
func fileBody(t *testing.T, a Artifacts, path string) string {
	t.Helper()
	for _, f := range a.Files {
		if f.Path == path {
			return f.Body
		}
	}
	t.Fatalf("no rendered %q", path)
	return ""
}

// clientFiles sets HasSecurity to false. Adding a security scheme to the
// starter spec can change the arguments ogen requires for NewClient.
func TestScaffoldedSpecHasNoSecuritySchemes(t *testing.T) {
	spec, err := templates.ReadFile("templates/go-service/openapi.yml.tmpl")
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(spec), "securitySchemes") {
		t.Error("the scaffolded spec now declares securitySchemes; " +
			"clientFiles must compute HasSecurity from the spec rather than hardcoding false")
	}
}

// The go-tui scaffold once borrowed go-cli's update.go without defining the
// version function it called (issue #9). Look for missing functions across the
// rendered Go files. This syntax check covers calls to plain identifiers
// without resolving types or imports.
func TestEveryRuntimeDefinesWhatItsTemplatesCall(t *testing.T) {
	for _, name := range Names() {
		t.Run(name, func(t *testing.T) {
			r, err := Get(name)
			if err != nil {
				t.Fatal(err)
			}

			fset := token.NewFileSet()
			defined := map[string]bool{}
			var files []*ast.File
			for _, f := range r.Artifacts(testParams()).Files {
				// Skip api/ because go generate supplies the rest of that
				// package after scaffolding.
				if filepath.Ext(f.Path) != ".go" || strings.HasPrefix(f.Path, "api/") {
					continue
				}
				parsed, err := parser.ParseFile(fset, f.Path, f.Body, 0)
				if err != nil {
					t.Fatalf("%s does not parse: %v", f.Path, err)
				}
				files = append(files, parsed)
				for _, d := range parsed.Decls {
					if fn, ok := d.(*ast.FuncDecl); ok && fn.Recv == nil {
						defined[fn.Name.Name] = true
					}
				}
			}
			if len(files) == 0 {
				t.Skip("no Go files")
			}

			for _, f := range files {
				// Approximate local bindings per file to skip calls through
				// variables and parameters.
				local := map[string]bool{}
				ast.Inspect(f, func(n ast.Node) bool {
					switch v := n.(type) {
					case *ast.AssignStmt:
						for _, lhs := range v.Lhs {
							if id, ok := lhs.(*ast.Ident); ok {
								local[id.Name] = true
							}
						}
					case *ast.Field:
						for _, id := range v.Names {
							local[id.Name] = true
						}
					case *ast.ValueSpec:
						for _, id := range v.Names {
							local[id.Name] = true
						}
					}
					return true
				})

				ast.Inspect(f, func(n ast.Node) bool {
					call, ok := n.(*ast.CallExpr)
					if !ok {
						return true
					}
					id, ok := call.Fun.(*ast.Ident)
					if !ok {
						// Skip methods and other calls without a bare identifier.
						return true
					}
					if defined[id.Name] || local[id.Name] || universe[id.Name] {
						return true
					}
					t.Errorf("%s calls %s(), which no file in the scaffold defines",
						fset.Position(id.Pos()), id.Name)
					return true
				})
			}
		})
	}
}

// universe lists built-ins and type names that can appear as calls without a
// declaration in the scaffold.
var universe = map[string]bool{
	"append": true, "cap": true, "clear": true, "close": true,
	"complex": true, "copy": true, "delete": true, "imag": true,
	"len": true, "make": true, "max": true, "min": true, "new": true,
	"panic": true, "print": true, "println": true, "real": true,
	"recover": true,
	// The parser treats type conversions as calls.
	"bool": true, "byte": true, "complex64": true, "complex128": true,
	"error": true, "float32": true, "float64": true, "int": true,
	"int8": true, "int16": true, "int32": true, "int64": true,
	"rune": true, "string": true, "uint": true, "uint8": true,
	"uint16": true, "uint32": true, "uint64": true, "uintptr": true, "any": true,
}

// versionRE checks for three numeric components and an optional prerelease.
// Short versions and build metadata cannot match.
var versionRE = regexp.MustCompile(`^v\d+\.\d+\.\d+(-[0-9A-Za-z.-]+)?$`)

// Compare the scaffold's OapiGenVersion with homelabctl's go.mod requirement.
// A workspace build can report (devel) in build info even when both pins
// match.
func TestTheGeneratorPinAgreesWithGoMod(t *testing.T) {
	b, err := os.ReadFile(filepath.Join("..", "..", "go.mod"))
	if err != nil {
		t.Fatal(err)
	}
	m := regexp.MustCompile(
		`(?m)^\s*` + regexp.QuoteMeta("github.com/ChristopherScot/oapi-gen") + `\s+(\S+)\s*$`,
	).FindStringSubmatch(string(b))
	if m == nil {
		t.Fatal("no require line for oapi-gen in go.mod; this test needs a new way to find it")
	}
	if m[1] != OapiGenVersion {
		t.Errorf("go.mod requires %s, but OapiGenVersion is %q - a pin bump moves both",
			m[1], OapiGenVersion)
	}
}
