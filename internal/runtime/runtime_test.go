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

// isSource is a file a runtime writes as code, whatever language.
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

// Templates live in files and are only exercised at generate time, so a
// typo would otherwise surface as a panic in front of a user creating a
// service. Render every registered runtime here instead.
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
			// A GitHub Actions ${{ }} expression must survive templating.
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

// A hardened runtime's image must run as the uid the manifests expect, or
// the pod cannot exec its binary and fails with no logs.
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

// A CLI ships a self-update command, which is the reason the shape exists;
// without it users have no way to get a new version.
//
// Selected by SelfUpdates, not by !Deployable: go-mobile is not
// deployable either and ships no update command, because Android
// installs apps.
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
				// The REPO, which for a service with its own repo is
				// also its name. TestSelfUpdateNamesTheRepoThatHoldsTheReleases
				// covers the monorepo case, where the two differ.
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
		// The release workflow must name assets the way update looks for
		// them, or self-update fails for everyone.
		if !strings.Contains(a.Workflow, "mytool_${GOOS}_${GOARCH}.tar.gz") {
			t.Errorf("CLI runtime %q: release asset name does not match what update expects", name)
		}
		if !strings.Contains(a.Workflow, "main.Version=") {
			t.Errorf("CLI runtime %q: release does not inject Version, so the binary reports dev and refuses to update", name)
		}
	}
}

// A monorepo service's workflow is path-filtered to its own directory, so
// an unrelated push does not rebuild it.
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

// The same for go-cli, which had NONE of this: a monorepo CLI rebuilt on
// every unrelated push, ran `go test ./...` from the repo root where its
// go.mod is not, and - worst - gated its release on `grep -qx VERSION`
// against a file at services/<name>/VERSION. That match can never
// succeed, so no monorepo CLI could ever publish a release, and a gate
// that stays shut looks exactly like a commit that did not bump the
// version.
func TestMonorepoCLIWorkflowIsScopedToItsDirectory(t *testing.T) {
	r, _ := Get("go-cli")
	p := testParams()
	p.PathFilter = "services/svc"
	a := r.Artifacts(p)

	for _, want := range []string{
		"services/svc/**",                 // path filter
		"working-directory: services/svc", // tests and build run there
		"head -n1 services/svc/VERSION",   // the gate reads the right VERSION
		`tag="svc/$version"`,              // and namespaces the tag to this service
		"go-version-file: services/svc/go.mod",
		"services/svc/checksums.txt", // assets are found where built
	} {
		if !strings.Contains(a.Workflow, want) {
			t.Errorf("monorepo CLI workflow missing %q", want)
		}
	}
}

// A dedicated repo must not gain any of that: the CLI is at the root, and
// a working-directory or a prefixed VERSION path would point at nothing.
func TestSingleRepoCLIWorkflowStaysAtTheRoot(t *testing.T) {
	r, _ := Get("go-cli")
	a := r.Artifacts(testParams()) // no PathFilter

	if !strings.Contains(a.Workflow, "head -n1 VERSION") {
		t.Error("single-repo CLI should read a bare VERSION")
	}
	if !strings.Contains(a.Workflow, `tag="$version"`) {
		t.Error("single-repo CLI tag should not be namespaced")
	}
	// Checked against non-comment lines only: the workflow explains the
	// monorepo case in a comment, and matching that would be testing the
	// prose rather than the YAML.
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

// Go randomizes map iteration order, so ranging over the file map made
// every scaffold list its files in a different order.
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

// Dependency resolution used to be inferred from a "go-"/"node-" prefix on
// the runtime name, in a switch at the call site. A runtime whose name did
// not start with one of those silently got no lockfile - and a Go service
// without go.sum does not build at all. Every runtime that generates a
// manifest of dependencies must declare how to lock it.
func TestRuntimesDeclareDependencyResolution(t *testing.T) {
	// An application must lock its dependencies or it does not build
	// reproducibly.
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
			// go-service's package.json describes the client it
			// publishes, not an application it builds. A published
			// library ships no lockfile: the consumer's lockfile pins
			// what it resolves, and shipping one would pin nothing for
			// anybody.
			if f.Path == "package.json" && name == "go-service" {
				continue
			}
			cmds := r.Lock(Params{Spec: true})
			if len(cmds) == 0 {
				t.Errorf("%s generates %s but declares no Lock command; its scaffold will not build",
					name, f.Path)
				continue
			}
			// A runtime may resolve more than one ecosystem - go-service
			// locks Go modules and generates its TypeScript client - so
			// this asks that the right tool is among the commands, not
			// that every command uses it.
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

// A log line that does not say which service emitted it is worth little
// outside its Loki label context - in a ticket, an alert, or a terminal.
// A deployable runtime must stamp its identity onto the default logger.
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
			continue // a CLI writes to a terminal, not an aggregator
		}

		// Across every source file the runtime ships, not one filename:
		// the property is that the SERVICE does these things, and which
		// file holds them is an implementation detail that has moved
		// once already.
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

// duration_ms has to keep its fraction.
//
// Both templates truncated it first: Go with elapsed.Milliseconds() and
// Node with Math.round(reply.elapsedTime). A handler serving from memory
// finishes well under 1ms, so every request in the deployed pokedex
// logged duration_ms=0 - four hours of traffic, the field present on
// every line and carrying nothing. It was not visible as a bug because
// zero is a plausible-looking latency.
//
// Matching on the truncating calls rather than on the emitted value
// because that is the mistake that recurs: both are the obvious way to
// write it, and neither is wrong-looking in review.
func TestDeployableRuntimesLogFractionalDuration(t *testing.T) {
	// Matched against the value logged for duration_ms, not the whole
	// file: the fix for this leaves a comment behind that names the
	// truncating call, and a substring search over the file body finds
	// the explanation and calls it the bug.
	truncating := []string{
		".Milliseconds()",          // Go: returns int64
		"Math.round(reply.elapsed", // Node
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

// Defaults a deployable service should not have to remember. Each of
// these was written by hand in approvald first; a template that omits
// them makes every new service rediscover the same things.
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

		// Across every source file the runtime ships: the property is
		// that the SERVICE does these things, not that one named file
		// does.
		var entry string
		for _, f := range a.Files {
			if isSource(f.Path) {
				entry += f.Body
			}
		}

		// Requests are logged, and the counter that Alloy scrapes counts
		// them - the annotation is otherwise pointed at runtime metrics
		// that say nothing about the service.
		for _, want := range []string{"request", "http_requests_total", "duration_ms"} {
			if !strings.Contains(entry, want) {
				t.Errorf("%s: no %s in its entrypoint", name, want)
			}
		}

		// The route label and log field must come from a matched route,
		// never the raw URL: a path can carry a token or an id, and this
		// reaches both the log aggregator and a metric label.
		if !strings.Contains(entry, "route") {
			t.Errorf("%s: does not log a route", name)
		}

		// Self-observation: /metrics is scraped every 15s and /healthz
		// probed as often. Logging them buries real traffic.
		if !strings.Contains(entry, "/metrics") || !strings.Contains(entry, "/healthz") {
			t.Errorf("%s: does not exclude its own probe endpoints", name)
		}
	}
}

// A Server with no timeouts lets a slow client hold a connection open
// indefinitely. approvald sets these; the template must too.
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

// A scaffold inherits whatever the template pins, so a stale pin is a
// stale starting point for every service created afterwards. These assert
// the floor, not the ceiling: bump them when the template is bumped.
func TestTemplatesPinSupportedVersions(t *testing.T) {
	// The Node runtime and the Go directive across every artifact a
	// runtime produces, keyed by what must appear.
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

		// Everything the runtime emits, so a version can be asserted
		// wherever it lives - go.mod, Dockerfile or CI.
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

// Both Go runtimes must agree on the toolchain: CI reads go-version-file,
// so a split means two services built by different compilers.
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

// A runtime whose test command finds no test files exits 0, so CI reports
// green on a service with no coverage and no signal that any is missing.
// node-service shipped exactly that: a "test" script and no test file.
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

// go-service is spec-first: the API is described once, in openapi.yml,
// and the compiler refuses to build until the handlers match. Losing any
// piece of this turns the spec back into documentation that drifts.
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

	// The spec itself, and the directive that turns it into code.
	if _, ok := files["openapi.yml"]; !ok {
		t.Error("no openapi.yml: the service has no API contract to generate from")
	}
	gen, ok := files["generate_clients.go"]
	if !ok {
		t.Fatal("no generate_clients.go: nothing regenerates the API")
	}
	// The directive, not a word that happens to appear in the file.
	// Matching "ogen" passed on the prose around it while the command
	// it was meant to find - oapi-gen - does not contain that
	// substring at all.
	if !strings.Contains(gen, "//go:generate "+testParams().OapiGenCommand()+" generate self") {
		t.Errorf("generate_clients.go does not invoke the generator:\n%s", gen)
	}

	// init runs Generate before Lock, and must: api/ does not exist until
	// ogen has run, so resolving imports would fail.
	if len(r.Generate(testParams())) == 0 {
		t.Error("go-service generates nothing, so the spec derives no code")
	}
	if len(r.Lock(Params{Spec: true})) == 0 {
		t.Error("go-service locks nothing, so a scaffold has no go.sum")
	}

	// regen runs Generate and Lock and CI diffs the result, so neither
	// may depend on what the world published today. Only Upgrade may.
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

	// CI must reject a spec that was changed without regenerating.
	if !strings.Contains(a.Workflow, "git diff --exit-code") {
		t.Error("CI does not check that generated code is current")
	}
}

// The generated client supplies what ogen deliberately does not: a
// timeout, a bounded retry, a circuit breaker, and the version header a
// server uses to see who is still calling it.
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
		"Client-Version",            // who is calling
		"SingleRetry",               // one retry, not five
		"ExponentialRetry",          // the escape hatch
		"NoRetry",                   // fail fast
		"ErrCircuitOpen",            // stop calling something that is failing
		"ht.Client = (*HTTPClient)", // compile-time proof it plugs into ogen
	} {
		if !strings.Contains(client, want) {
			t.Errorf("client.go has no %s", want)
		}
	}

	// Paging: a cursor loop written by hand is easy to get wrong, and a
	// forgotten cursor update is an infinite loop against a real service.
	var paging string
	for _, f := range a.Files {
		if f.Path == "api/paging.go" {
			paging = f.Body
		}
	}
	if !strings.Contains(paging, "iter.Seq2") {
		t.Error("paging.go does not return a range-able sequence")
	}

	// The version the client reports must be the spec's, not a second
	// number that drifts.
	if !strings.Contains(client, `ClientVersion = "`+InitialSpecVersion+`"`) {
		t.Error("client.go does not report the spec version")
	}
}

// Consuming a service from Go is `go get` on the service repo - api/ is
// committed and self-contained, so there is no publish step. The client
// defaults have to live in that package too: a consumer importing only
// the generated code would get a protocol client with no timeout, no
// retry and no breaker, which is the opposite of the point.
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
		// Anything in package main is unreachable from another module.
		if strings.HasPrefix(strings.TrimSpace(body), "package main") {
			t.Errorf("%s is in package main; a consumer importing api/ cannot use it", want)
		}
	}

	// Nothing in api/ may depend on the service's own main package, or
	// importing it would drag the server in.
	for path, body := range paths {
		if !strings.HasPrefix(path, "api/") {
			continue
		}
		if strings.Contains(body, `"example.com/svc"`) {
			t.Errorf("%s imports the service's main package", path)
		}
	}
}

// A Node service calling a Go service should get the same behaviour a Go
// caller does. Both clients come from the same spec and carry the same
// defaults, so a slow dependency fails the same way in either language.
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

	// The manifest sits WITH the client, not at the service root. It was
	// at the root so `npm install github:owner/repo` could find it, but
	// npm's git installer reads package.json from the REPOSITORY root -
	// which a monorepo service is not - so that never worked for both
	// layouts. The client is published to npmjs instead.
	//
	// Beside index.js is also where it has to be for the client to read
	// its own version at runtime: index.js imports ./package.json.
	pkg, ok := files["clients/ts/package.json"]
	if !ok {
		t.Fatal("no clients/ts/package.json; there is nothing to publish")
	}
	if !strings.Contains(pkg, `"version": "`+InitialSpecVersion+`"`) {
		t.Error("package.json version does not track the spec version")
	}
	// Publishing a scoped package defaults to private, which fails for an
	// account without a paid plan - and fails at publish time, after the
	// Go tag for the same spec version has already been pushed.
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
	// The version is read from package.json, never copied here - the
	// header cannot then disagree with the version a consumer installed.
	if !strings.Contains(js, "pkg.version") {
		t.Error("the TypeScript client hardcodes its version instead of reading package.json")
	}
	// Relative to resilience.ts, which is the same directory. It used to be
	// '../../package.json' because the manifest was at the service root;
	// with the manifest moved, that path points outside the published
	// tarball and the client fails to load for every consumer.
	if !strings.Contains(js, "from './package.json'") {
		t.Error("the client's package.json import does not point beside it")
	}

	// fetch rejects for a transport failure and resolves for an HTTP
	// error status; the generated client returns { error } for both.
	// Without the interceptor that puts the split back, an unreachable
	// server reads to a caller exactly like a 404 - and a service whose
	// "API unavailable" handler catches a throw stops working.
	if !strings.Contains(js, "interceptors.error.use") {
		t.Error("a transport failure is not re-thrown; it reaches callers looking like an answer")
	}

	// The export sites, not the bare names: "Breaker" also appears in
	// prose and in a field type, so renaming the class alone would
	// leave the substring behind and pass. Each of these is a name a
	// consumer imports, so a rename is a breaking change and fails.
	//
	// They come from oapi-gen's template, so a failure here is a
	// contract change to read, not a list to update.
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

	// The package is PUBLISHED, so it ships compiled JS and generated
	// declarations from dist/ - Node refuses to strip types under
	// node_modules, so a consumer of a TypeScript-source package fails
	// at run time rather than at install.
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

	// The package entry re-exports the generated operations beside the
	// transport, so a consumer imports one thing. Without it they would
	// have to know that operations live under generated/.
	index, ok := files["clients/ts/index.ts"]
	if !ok {
		t.Fatal("no clients/ts/index.ts")
	}
	for _, want := range []string{"./generated/sdk.gen.ts", "./resilience.ts"} {
		if !strings.Contains(index, want) {
			t.Errorf("the package entry does not re-export %s", want)
		}
	}

	// hey-api CLEARS its output directory on every run, so it must not
	// be the directory holding the hand-written files.
	cfg, ok := files["clients/ts/openapi-ts.config.ts"]
	if !ok {
		t.Fatal("no clients/ts/openapi-ts.config.ts")
	}
	if !strings.Contains(cfg, `"./generated"`) {
		t.Error("the generator writes beside the hand-written client files; it clears that directory on every run")
	}

	// The types come from the spec, so CI has to catch a stale client
	// the same way it catches stale Go - and via the same command a
	// developer runs, or the two can check different things.
	if !strings.Contains(a.Workflow, "homelabctl regen") {
		t.Error("CI does not regenerate from the spec before diffing")
	}
	// regen covers both clients, so CI diffing its output covers the
	// TypeScript one without naming it.
	if !strings.Contains(a.Workflow, "git diff --exit-code") {
		t.Error("CI regenerates but never diffs, so nothing fails on stale output")
	}
}

// A teammate cloning a scaffolded service lands on a Go repo containing
// openapi.yml, generate.go, api/, clients/ts/ and a package.json. The
// per-file comments explain each one once opened; the README is what
// orients someone before they open anything.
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

	// Templated, not generic.
	for _, want := range []string{"# svc", "platform", "acme"} {
		if !strings.Contains(readme, want) {
			t.Errorf("README does not mention %q, so it is not about this service", want)
		}
	}

	// Every path it points at has to exist, or it sends people to files
	// that are not there. config.yaml and deploy/ are excluded: init
	// writes those, not the runtime.
	for _, path := range []string{"openapi.yml", "main.go", "api/client.go", "api/paging.go"} {
		if !strings.Contains(readme, path) {
			continue // not described; nothing to verify
		}
		if _, ok := files[path]; !ok {
			t.Errorf("README describes %s, which the runtime does not generate", path)
		}
	}

	// The instruction that matters most: the spec is the source of truth.
	if !strings.Contains(readme, "homelabctl regen") {
		t.Error("README does not say how to regenerate after a spec change")
	}
}

// Generation goes through oapi-gen, which is what keeps ogen's
// OpenTelemetry instrumentation off. Nothing here collects traces - no
// tracer is configured and the cluster runs no backend - so it cost a
// consumer 13 modules and ~1.5MB of binary to produce spans that went
// nowhere.
//
// The config that disables it belongs to oapi-gen and is written
// to a temp file per run, so a scaffolded service has none to inspect.
// What this can still hold is that nothing generates around the tool:
// a bare `go run ogen` here would take every default and bring otel
// back.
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
	// Spelled out rather than built from OapiGenCommand, which would
	// agree with itself however that changed. `go run` is the whole
	// no-install property: `go install` renders a directive that reads
	// fine and needs a binary on PATH that nothing puts there.
	if !strings.Contains(gen, "//go:generate go run github.com/") {
		t.Error("generate_clients.go does not run the generator with `go run`, so a checkout needs it installed")
	}
	if strings.Contains(gen, "go run github.com/ogen-go/ogen") {
		t.Error("generate_clients.go runs ogen directly, which takes every default and instruments with otel")
	}
}

// `go build` with no -o names the binary after the last element of the
// module path, not the service. go-shlink-redirector is the repo that
// proves the difference: a .gitignore keyed on the service name would
// leave a multi-megabyte binary to be committed by the first `git add -A`.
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

// The workflow does not go through renderFiles - Artifacts carries it
// separately - so it once missed the specless swap entirely and a
// service scaffolded with --no-spec got CI that ran `homelabctl regen`
// and diffed against an openapi.yml it does not have. It failed on the
// first push, which is the worst place to find out.
func TestSpeclessServiceGetsSpeclessCI(t *testing.T) {
	r, err := Get("go-service")
	if err != nil {
		t.Fatal(err)
	}
	p := testParams()
	p.Spec = false

	// Checked against the RUNNABLE lines only: the header comment names
	// openapi.yml to explain why the spec-first jobs are absent, and
	// that explanation is the point rather than a leak.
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
	// It must still build and check the manifests.
	for _, required := range []string{"docker/build-push-action", "check deploy"} {
		if !strings.Contains(wf, required) {
			t.Errorf("specless CI lost %q", required)
		}
	}
}

// And the spec-first default keeps its regen check.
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

// cache-from/cache-to type=gha require the buildx driver. Without
// setup-buildx-action the default docker driver cannot export a cache
// and the build fails with "Cache export is not supported for the docker
// driver" - on the first push of every service scaffolded this way,
// after everything else has already passed.
// EVERY runtime, not just go-service. This asserted go-service alone and
// so missed node-service shipping a gha cache with no buildx for as long
// as that runtime has existed: every node image build failed with "Cache
// export is not supported for the docker driver", after the tests had
// passed.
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
					return // no cache, no buildx needed
				}
				if !strings.Contains(wf, "docker/setup-buildx-action") {
					t.Errorf("uses a gha cache without setting up buildx; the build fails on the docker driver:\n%s", wf)
				}
			})
		}
	}
}

// regen passed a bare `false` to Generate, meaning "spec not disabled" -
// but the parameter meant "spec enabled", so it generated nothing and
// still reported success. Every `homelabctl regen` was a no-op, and CI's
// --check could not have caught a stale api/ because nothing regenerated
// it to compare against.
//
// Generate takes Params now, so there is one way to spell it and it
// cannot be inverted at a call site. This asserts the behaviour rather
// than the signature.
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

// main.go tells the reader it is theirs and lists what is not. That
// claim has to stay true, and it differs by variant: a specless service
// has no api/ or clients/ to lose, so naming them would send someone
// looking for a directory that does not exist.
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

// A CLI's main.go documents that the whole repo is the author's, and
// names the two couplings that outlive that: VERSION driving releases,
// and the release asset name update.go downloads.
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
	// It must not claim the service-only machinery applies.
	if strings.Contains(mainGo, "deploy/*.yaml") {
		t.Error("go-cli main.go names deploy/, which a CLI does not have")
	}

	// The documented asset name has to be the one both sides use: rename
	// either and self-update fails against a release that looks fine.
	asset := testParams().Name + "_%s_%s.tar.gz"
	if !strings.Contains(updateGo, asset) {
		t.Errorf("update.go does not download %q", asset)
	}
	if !strings.Contains(a.Workflow, testParams().Name+"_${GOOS}_${GOARCH}.tar.gz") {
		t.Error("CI does not build the asset name update.go downloads")
	}
}

// The three parallel maps this replaced - files, specFiles, specSwaps -
// were keyed on the same template names and aligned by hand. A typo in
// one was silent: a name absent from files resolved to "", so a
// spec-only file was written to an empty destination.
//
// Artifacts consults specOnly to decide what a specless service skips,
// so the pairing has to hold for every spec-only entry. One map per
// template cannot disagree with itself; this asserts the property.
func TestEverySpecOnlyTemplateHasADestination(t *testing.T) {
	for _, name := range Names() {
		r, err := Get(name)
		if err != nil {
			t.Fatal(err)
		}
		e, ok := r.(embedded)
		if !ok {
			continue // a runtime that is not template-backed has no map
		}
		for src, tm := range e.files {
			if tm.specOnly && tm.dst == "" {
				t.Errorf("%s: spec-only template %q has no destination", name, src)
			}
		}
	}
}

// Every declared template has to exist, or it panics at render time in
// front of someone creating a service. A dst of "" is the one legal
// exception: the workflow, which Artifacts carries separately.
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

// The manifests are derived from config.yaml, so a config change nobody
// re-rendered leaves them describing the old service - and `check
// deploy` does not notice, because it validates what is there rather
// than comparing it to what the config says.
//
// CI renders and diffs, the same guard it already runs for generated
// code. render takes no image ref and preflight degrades to a notice
// without a cluster, so the output is deterministic there.
//
// Every runtime that renders deploy manifests, not just the first one
// that learned to check them.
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

// Action inputs that name a file resolve from the REPOSITORY ROOT. They
// are not shell commands, so defaults.run.working-directory does not
// apply to them - and every runtime got this wrong at once, so a
// monorepo service failed in CI before running a single test:
//
//	go-service    "the specified go version file at: go.mod does not exist"
//	go-cli        the same
//	node-service  "Dependencies lock file is not found in .../<repo>"
//
// Each failure is at setup time, which is why none of them was caught by
// the workflow being otherwise correct.
func TestSetupActionsGetRepoRootPathsInAMonorepo(t *testing.T) {
	for _, tc := range []struct {
		runtime string
		inputs  []string
	}{
		// The tag job reads and diffs openapi.yml, which is not at the
		// repo root in a monorepo. It failed with "openapi.yml has no
		// info.version" against a spec that has one.
		{"go-service", []string{
			"go-version-file: services/svc/go.mod",
			"cache-dependency-path: services/svc/go.sum",
			"spec=services/svc/openapi.yml",
		}},
		{"go-cli", []string{"go-version-file: services/svc/go.mod", "cache-dependency-path: services/svc/go.sum"}},
		// node-service names its own directory. cache-dependency-path is
		// an action input, so it resolves from the repo root even though
		// `npm ci` runs in the service directory - the one path here
		// that is not relative to the working directory.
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

// The quoted version must win over a merged default. Stop at git tag
// so the test never pushes anything.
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

// The TypeScript client publishes by OIDC trusted publishing, not with a
// stored token.
//
// npm is retiring 2FA-bypass automation tokens: blocked from account
// operations in August 2026, and from publishing entirely around January
// 2027. A workflow built on NPM_TOKEN would stop working on a date
// nobody here would be watching for.
//
// id-token: write is what lets the job request the OIDC token. Without
// it npm publish fails to authenticate, and the failure reads like a
// registry problem rather than a missing permission.
func TestTypeScriptClientPublishesByOIDC(t *testing.T) {
	r, err := Get("go-service")
	if err != nil {
		t.Fatal(err)
	}
	p := testParams()
	p.Spec = true
	a := r.Artifacts(p)

	// The PUBLISH workflow, not the service's. Publishing moved to its
	// own fixed-name file because npm trusted publishing takes the
	// workflow filename at setup and cannot change it afterwards.
	wf := a.PublishWorkflow
	if wf == "" {
		t.Fatal("no publish workflow")
	}

	for _, want := range []string{"id-token: write", "npm publish --provenance"} {
		if !strings.Contains(wf, want) {
			t.Errorf("publish workflow missing %q", want)
		}
	}

	// And the service workflow must NOT publish, or a package would need
	// a second trusted-publisher configuration naming it.
	if strings.Contains(a.Workflow, "npm publish") {
		t.Error("the service workflow still publishes; that is publish.yaml's job")
	}
	// A token would still work today, which is exactly why this asserts
	// its absence: the thing that breaks in 2027 looks fine now.
	for _, unwanted := range []string{"NPM_TOKEN", "NODE_AUTH_TOKEN"} {
		if strings.Contains(wf, unwanted) {
			t.Errorf("workflow uses %s; trusted publishing needs no stored credential", unwanted)
		}
	}
}

// regen rewrites generated files and NOTHING the author owns.
//
// This is not a style preference. specOnly means "exists only for a
// spec-first service", which covers openapi.yml - the spec is the
// author's source of truth, and rewriting it from the template
// replaced a five-endpoint API with the two-endpoint scaffold. The
// files regen may touch are the generated ones, which carry a "do not
// edit" header precisely because they are overwritten.
//
// generate_clients.go is on the generated side: it names the command
// that generates from the spec, and that command is this tool's to
// change - a service whose directive regen cannot reach keeps
// generating the old way forever. generate.go is the author's, and is
// a separate file for exactly that reason: the template invites them
// to add generators to it, and regen would otherwise delete what they
// added.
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

	// Authored: destroying any of these loses work that cannot be
	// recovered from the template.
	for _, authored := range []string{"openapi.yml", "server.go", "config.yaml", "main.go", "generate.go"} {
		if set[authored] {
			t.Errorf("regen would overwrite %s, which the author owns", authored)
		}
	}
	// Generated: a fix to one of these templates has to reach services
	// that already exist, or regen is only useful on the day a service
	// is created.
	for _, generated := range []string{"generate_clients.go", "clients/ts/package.json"} {
		if !set[generated] {
			t.Errorf("regen does not rewrite %s; a template fix would never reach existing services", generated)
		}
	}

	// The generated client is NOT here, and must not be. A fix to
	// those reaches an existing service through the generator, which
	// regen's generate step runs - `oapi-gen generate self`
	// derives which operations page and whether the spec declares a
	// security scheme, neither of which this package can see.
	//
	// Listing them asked regen to render them a second time from a
	// hand-built Params that omits those fields. The generate step
	// runs afterwards and wins, so the tree stayed correct and only
	// --check saw the bad rendering - reporting clients/ts/index.ts
	// stale forever on a paged service. Issue #66.
	for _, generated := range []string{"api/client.go", "clients/ts/index.ts", "clients/ts/resilience.ts"} {
		if set[generated] {
			t.Errorf("regen renders %s, which the generator owns and derives from the spec", generated)
		}
	}
}

// Everything that names the TypeScript client's directory agrees.
//
// Four things have to: the directive's --ts-out, the paths the client's
// own sources are rendered to, the paths its manifests are rendered to,
// and the number of ".." in the spec path inside openapi-ts.config.ts.
// They were four literals with nothing comparing them, so changing
// --ts-out alone left the config naming a spec that is not there and
// generation failed with "open clients/typescript/openapi-ts.config.ts:
// no such file".
//
// Checks every rendered client file rather than the three this test's
// first version happened to name: moving TSClientDir once left the
// sources in clients/ts and the manifests in the new directory, and a
// test that only looked at the manifests passed.
func TestEverythingAgreesOnTheClientDirectory(t *testing.T) {
	r, err := Get("go-service")
	if err != nil {
		t.Fatal(err)
	}
	files := map[string]string{}
	for _, f := range r.Artifacts(testParams()).Files {
		files[f.Path] = f.Body
	}

	// The client is made of these, wherever it lives. Named rather
	// than discovered, so losing one is a failure and not a silently
	// shorter loop.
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
	// Resolved, not recomputed: repeating TSClientSpecPath's own
	// expression here would move with it and never catch a wrong
	// count. What matters is where the path lands from inside the
	// directory the config sits in.
	spec := specPathFrom(t, cfg)
	if got := resolveFrom(TSClientDir, spec); got != "openapi.yml" {
		t.Errorf("the config's spec path %q resolves to %q from %s, want the service's openapi.yml",
			spec, got, TSClientDir)
	}
}

// Either quoting the generator might emit. Package-level because
// regexp.MustCompile belongs at initialisation, not in a call.
var (
	specDoubleQuoted = regexp.MustCompile(`input:\s*"([^"]*)"`)
	specSingleQuoted = regexp.MustCompile(`input:\s*'([^']*)'`)
)

// specPathFrom returns the input path openapi-ts.config.ts names.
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

// resolveFrom walks rel out of dir, the way a tool reading a config in
// dir would. Forward slashes throughout: the result is a path inside a
// committed TypeScript config, not a path on this machine.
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

// The generator a scaffolded service runs is pinned to a version.
//
// `latest` would mean two machines generate different bytes from the
// same spec, and CI's staleness gate - which is a plain `git diff
// --exit-code` - turns that into a red build in a file nobody touched.
// The gate only means something if generation is deterministic.
func TestTheScaffoldedGeneratorIsPinned(t *testing.T) {
	// A full release tag, spelled out here rather than composed from
	// x/mod, so this can disagree with any predicate the production
	// code might grow. semver.IsValid alone is not enough: it accepts
	// "v0.1", which `go run` resolves to whatever v0.1.x is latest -
	// a moving target, which is what this test exists to prevent.
	if !versionRE.MatchString(OapiGenVersion) {
		t.Errorf("OapiGenVersion is %q, want a full release tag like v0.1.2", OapiGenVersion)
	}
}

// The pinned generator can run the directive the template emits.
//
// TestTheScaffoldedGeneratorIsPinned holds that the version is a tag
// rather than a moving target; this holds that it is the RIGHT tag.
// Setting it to a release without `generate self` - v0.0.6, say -
// leaves every scaffolded service with a directive that fails on the
// subcommand, which is the bug this pin was introduced to fix, and
// nothing else here notices.
//
// Asks the generator for the flags the template passes rather than
// running a generation: that is the part a wrong version gets wrong,
// and it needs no spec and writes nothing.
func TestThePinnedGeneratorAcceptsTheDirective(t *testing.T) {
	if testing.Short() {
		t.Skip("downloads the pinned generator")
	}
	argv := append(strings.Fields(testParams().OapiGenCommand()), "generate", "self", "--help")
	out, err := exec.Command(argv[0], argv[1:]...).CombinedOutput()
	if err != nil {
		t.Fatalf("%s: %v\n%s", strings.Join(argv, " "), err, out)
	}
	// Cobra treats an unknown subcommand as an argument, so `generate
	// self` on a version without it prints `generate`'s own help and
	// exits 0. The flags are what tell the two apart.
	for _, flag := range []string{"--ts-out", "--npm-package"} {
		if !strings.Contains(string(out), flag) {
			t.Errorf("oapi-gen %s has no %s: the scaffolded directive would fail",
				OapiGenVersion, flag)
		}
	}
}

// A node service builds from the REPOSITORY root.
//
// That is what lets it depend on a generated client in a sibling
// directory - `file:../<api>/clients/ts` - which is what makes extending
// an API and using the extension one commit rather than two PRs with a
// publish in between. A context of the service's own directory cannot
// see the sibling at all.
//
// It is also why the image is a bundle: Vite inlines the dependencies,
// so the runtime stage needs no node_modules and the sibling's symlink
// never has to survive into the container. That is the thing that broke
// when this used an npm workspace.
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

		// A root context with an explicit file:, since Docker resolves
		// file: against the context and a monorepo has no ./Dockerfile.
		if !strings.Contains(a.Workflow, "context: .") {
			t.Errorf("PathFilter %q: build context is not the repo root", tc.pathFilter)
		}
		if !strings.Contains(a.Workflow, tc.wantFile) {
			t.Errorf("PathFilter %q: workflow missing %q", tc.pathFilter, tc.wantFile)
		}

		// Docker reads a plain .dockerignore only from the context root,
		// so a per-service one has to use the Dockerfile-specific name
		// to be read at all.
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

// A TUI is a CLI that draws: same release shape, one extra file, and a
// root command that starts the interface instead of printing help.
func TestGoTUIIsACLIThatDraws(t *testing.T) {
	r, err := Get("go-tui")
	if err != nil {
		t.Fatal(err)
	}
	p := testParams()
	a := r.Artifacts(p)

	// Not deployed: no Dockerfile, no manifests, no Argo app.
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

	// model.go is the file a TUI has and a CLI does not - it is where the
	// interface lives and the one people edit.
	if _, ok := files["model.go"]; !ok {
		t.Error("no model.go")
	}
	// The same self-update machinery as go-cli, so `<name> update` works.
	for _, want := range []string{"update.go", "completion.go", "VERSION"} {
		if _, ok := files[want]; !ok {
			t.Errorf("missing %s", want)
		}
	}

	// v2, not v1. The APIs are incompatible and v1 is what nearly every
	// example online uses, so pinning the import path is what keeps a
	// generated repo from being pasted full of code that cannot compile.
	if !strings.Contains(files["go.mod"], "charm.land/bubbletea/v2") {
		t.Error("go.mod does not require bubbletea v2 at its charm.land path")
	}

	// The root command runs the program. Without this a bare invocation
	// prints help, which is right for a CLI and useless for a TUI.
	if !strings.Contains(files["main.go"], "RunE:") {
		t.Error("root command has no RunE, so the bare command cannot start the TUI")
	}
}

// Self-update asks GitHub for the latest release of owner/repo, and a
// release belongs to a REPOSITORY. In a monorepo that is the parent, not
// the service: pokedex-tui lives in ChristopherScot/pokemon, so asking
// for ChristopherScot/pokedex-tui 404s against a release that exists.
//
// Nothing catches this at build time - the constant is a plausible
// string either way, and the failure only appears when a user runs
// `<name> update` against a release that is sitting right there.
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

	// And it reaches the generated file, for both runtimes that ship one.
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

// The npm publish workflow is byte-identical in every repo.
//
// That is what makes it work for both layouts and survive a new
// service: it carries no service name and no template variables, and
// finds clients by looking for clients/ts/package.json rather than
// naming paths. A path list would go stale the first time someone adds
// a service and does not think about this file.
//
// It also has to be one FIXED filename, because npm trusted publishing
// takes the workflow filename at setup and will not let it change
// afterwards - a per-service name would mean a different configuration
// to fill in for every package.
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

	// No service name anywhere in it, or adding a service would mean
	// editing it.
	for _, name := range []string{"svc", "other", "services/svc"} {
		if strings.Contains(standalone, name) {
			t.Errorf("publish workflow mentions %q; it must be service-agnostic", name)
		}
	}
	// It discovers clients rather than listing them.
	if !strings.Contains(standalone, "clients/ts/package.json") {
		t.Error("publish workflow does not search for generated clients")
	}
}

// A runtime that generates nothing publishable ships no publish
// workflow, or a CLI repo gets CI that can only ever find nothing.
func TestOnlySpecFirstServicesShipAPublishWorkflow(t *testing.T) {
	for _, name := range Names() {
		r, err := Get(name)
		if err != nil {
			t.Fatal(err)
		}
		p := testParams()
		got := r.Artifacts(p).PublishWorkflow

		// go-service with a spec is the only runtime generating a
		// TypeScript client today.
		want := name == "go-service"
		if (got != "") != want {
			t.Errorf("%s: publish workflow present = %v, want %v", name, got != "", want)
		}
	}

	// And not even go-service without a spec: no spec, no client.
	r, _ := Get("go-service")
	p := testParams()
	p.Spec = false
	if r.Artifacts(p).PublishWorkflow != "" {
		t.Error("a specless service ships a publish workflow with nothing to publish")
	}
}

// npm rejects an uppercase scope. GitHub owners keep their casing and
// the module path uses it, so this cannot be fixed by lowercasing Owner
// everywhere - the package name needs its own accessor.
func TestNPMScopeIsLowercased(t *testing.T) {
	p := testParams()
	p.Owner = "ChristopherScot"
	if got := p.NPMScope(); got != "christopherscot" {
		t.Errorf("NPMScope() = %q, want christopherscot", got)
	}
	// The module path keeps the real casing.
	if strings.Contains(p.Module, "christopherscot") && !strings.Contains(p.Module, "ChristopherScot") {
		t.Error("lowercasing leaked into the module path")
	}
}

// npm's --provenance compares package.json's repository.url against the
// repository in the OIDC claim and rejects a mismatch, so a generated
// client without it cannot be published at all:
//
//	422 ... "repository.url" is "", expected to match
//	         "https://github.com/ChristopherScot/pokemon" from provenance
//
// It also has to keep GitHub's casing, for the same reason the trusted
// publisher does - the claim carries the canonical spelling.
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
			// And the scope stays lowercase, which npm requires.
			if !strings.Contains(pkg, `"@christopherscot/`) {
				t.Errorf("npm scope is not lowercased:\n%s", pkg)
			}
		})
	}
}

// node-service is TypeScript, run directly.
//
// Node strips types at load time, so there is no build step, no bundler
// and no dist/ - the container runs `node server.ts` and the distroless
// image needs nothing extra. That property is easy to lose: adding a
// build stage, or emitting JavaScript, would mean the image runs an
// artifact that can drift from the source it was generated from.
//
// Stripping is not checking, so the typecheck script is what actually
// verifies the types, and CI runs it.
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

	// Run directly, not compiled: nothing emitted, and the container
	// starts the TypeScript source.
	if !strings.Contains(files["tsconfig.json"], `"noEmit": true`) {
		t.Error("tsconfig emits output; the point is that Node runs the source")
	}
	// Locally the service runs the TypeScript directly - no build step
	// in the edit-run loop.
	if !strings.Contains(files["package.json"], `"start": "node server.ts"`) {
		t.Error("start does not run the TypeScript source")
	}
	// Two dev loops, deliberately. `dev` runs the same Vite pipeline
	// the image is built from, so a bundling problem surfaces while you
	// are editing rather than in CI; `dev:fast` skips the bundler for a
	// tighter loop when that does not matter.
	for _, want := range []string{`"dev":`, `"dev:fast": "node --watch server.ts"`} {
		if !strings.Contains(files["package.json"], want) {
			t.Errorf("package.json missing %s", want)
		}
	}
	if !strings.Contains(files["package.json"], "vite build --watch") {
		t.Error("the default dev loop does not go through Vite, so it does not match what ships")
	}
	// concurrently, not `&`: a backgrounded process survives Ctrl-C and
	// leaves an orphaned watcher holding the output directory.
	if !strings.Contains(files["package.json"], "concurrently") {
		t.Error("dev backgrounds a process without a supervisor to kill it")
	}

	// The IMAGE runs a bundle, which is what lets it carry no
	// node_modules and therefore depend on a sibling by path.
	if !strings.Contains(a.Dockerfile, `CMD ["server.js"]`) {
		t.Error("the image does not start the bundle")
	}
	if strings.Contains(a.Dockerfile, "node_modules ./node_modules") {
		t.Error("the image still copies node_modules; the bundle should make that unnecessary")
	}

	// Type stripping erases rather than compiles, so syntax needing code
	// generation cannot run. tsc has to reject it here instead.
	if !strings.Contains(files["tsconfig.json"], `"erasableSyntaxOnly": true`) {
		t.Error("tsconfig allows syntax Node's type stripping cannot execute")
	}

	// And the check itself, or the types are decoration.
	if !strings.Contains(files["package.json"], `"typecheck"`) {
		t.Error("no typecheck script; stripping types is not checking them")
	}
	// CI reaches it through `make test` rather than naming it itself,
	// so follow the chain: the workflow calls make, and make typechecks
	// before it tests.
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

// The startup guard has to match BOTH entrypoints.
//
// A service runs as server.ts locally and as the bundled server.js in
// the image, and the guard that stops a test import from starting a
// listener keys on argv[1]. Checking only the source extension makes
// the bundle start nothing, exit 0 and log nothing at all - a container
// that looks like it ran and stopped rather than a guard that did not
// match. It cost a debugging session the first time.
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

// Every npm scope a generated file mentions has to be lowercase.
//
// npm rejects an uppercase scope, and GitHub owners are commonly mixed
// case - ChristopherScot among them. NPMScope() exists for this and
// clients/ts/package.json used it, so the PUBLISHED name was always
// right; the install hint in clients/ts/resilience.ts used .Owner instead
// and told anyone reading it to install @ChristopherScot/<name>-client,
// which npm refuses.
//
// Nothing caught it for the obvious reason: the hint is a // comment,
// so no build resolves it, and every test here used the owner "o",
// which is already lowercase. This one does not.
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

// scopeMentions pulls every @scope out of a line.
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

// The clients send what the servers read, and no X- prefix survives.
//
// Four files have to agree on two strings: the Go client sets them, the
// TypeScript client sets them, and both server templates read them.
// Nothing links those at compile time - the server deliberately does
// not import the client package - so a rename in one is a field that
// silently logs empty in the other.
//
// RFC 6648 deprecated the X- prefix in 2012. X-Client-Version was
// renamed while nothing read it, which was the only free moment; this
// keeps it from creeping back.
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

	// Every file that mentions a client header must use these exact
	// names, and no X- form may appear anywhere.
	for path, body := range bodies {
		if strings.Contains(body, "X-Client-") {
			t.Errorf("%s uses an X- prefixed header; RFC 6648 deprecated it", path)
		}
	}

	// The two the server reads must be set by both clients.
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

// The image name must not be baked into the workflow.
//
// It used to be, written once by `init` from the same field config.yaml
// holds - and only config.yaml is regenerated. Renaming the image moved
// the manifests and left CI pushing the old name, with a green build, a
// clean render and a Synced Argo to say otherwise. The only symptom was
// ImagePullBackOff, and on a first deploy the service never started.
//
// So the workflow asks instead of remembering, and this is the test that
// keeps it that way: a literal here is the bug coming back.
func TestWorkflowAsksForTheImageRatherThanBakingItIn(t *testing.T) {
	for _, id := range Names() {
		t.Run(id, func(t *testing.T) {
			r, err := Get(id)
			if err != nil {
				t.Fatal(err)
			}
			// Both variants: go-service renders workflow.yaml with a
			// spec and workflow_plain.yaml without, and a literal left
			// in either one is the bug coming back.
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
				// The metadata-action has to consume the step's output.
				if !strings.Contains(a.Workflow, "steps.image.outputs.ref") {
					t.Errorf("spec=%v: metadata-action does not read the resolved image", spec)
				}
			}
		})
	}
}

// Every image-publishing workflow has to have the binary in hand before
// it asks. Ordering is the whole correctness argument for reading the
// name at CI time, and it is invisible from the step itself.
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

// Every runtime ships a Makefile, and every Makefile answers the same
// verbs. The point is that someone landing in any service in any
// repo can run `make test` without first reading how that particular
// one is built - so a runtime that quietly stops shipping one, or
// invents its own vocabulary, defeats it.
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

			// Service-specific setup goes in Makefile.local, which is
			// not generated and so survives a regenerate. Without the
			// include, the only place to put it is this file, and the
			// next `homelabctl init --overwrite Makefile` eats it.
			if !strings.Contains(body, "-include Makefile.local") {
				t.Error("does not include Makefile.local, so local additions are lost on regenerate")
			}
		})
	}
}

func TestGoMobileRejectsMissingAndroidSDK(t *testing.T) {
	dir := t.TempDir()
	writeFile(t, filepath.Join(dir, "Makefile"), renderedMakefile(t, "go-mobile"))
	cmd := exec.Command("make", "apk-check", "ANDROID_HOME=")
	cmd.Dir = dir
	out, err := cmd.CombinedOutput()
	if err == nil || !strings.Contains(string(out), "ANDROID_HOME") {
		t.Fatalf("make apk-check should fail and explain the missing Android SDK, got %v\n%s", err, out)
	}
}

// These tools have a Go module but no service config. Exercise the recipe
// with an unused dependency so a successful no-op also fails the test.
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

// Every runtime ships a README with the same four headings, in the same
// order, so a reader landing in an unfamiliar service knows where to
// look. Usage comes first and is a TODO on purpose: the scaffold cannot
// know what the thing is for, and an empty heading is a visible prompt
// to say so, where a missing one is not.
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

// CI runs `make test`, not its own copy of the commands.
//
// The generated Makefile tells the reader `make test` is "what CI
// runs". That is a promise, and it only holds while CI actually calls
// it - two copies of the same command drift, and the one that drifts is
// whichever nobody is looking at. go-mobile had already drifted: its CI
// ran `go test ./...` while its Makefile ran `-race`.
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
			// The commands themselves belong in one place.
			for _, dup := range []string{"run: go test", "run: npm test", "run: go vet"} {
				if strings.Contains(steps, dup) {
					t.Errorf("CI still spells out %q itself", dup)
				}
			}
		})
	}
}

// `make build` has to leave something behind.
//
// `go build ./...` compiles every package and discards the result, so
// the target printed a command, exited 0, and produced no binary -
// `./name` was "no such file or directory" straight after a successful
// build. Naming the package and passing -o is what writes it, and it
// has to be the same path `make clean` removes.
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
			// node-service builds a bundle with its own tooling.
			if strings.Contains(mk, "npm run build") {
				return
			}
			// The recipe line, not the comment that explains it - the
			// comment says `go build ./...` on purpose.
			if strings.Contains(mk, "\tgo build ./...") {
				t.Error("`go build ./...` discards the binary; name the package and pass -o")
			}
			if !strings.Contains(mk, "go build -o") {
				t.Error("build does not write a binary anywhere")
			}
		})
	}
}

// A scaffolded repo must be able to release from its first commit, and
// the gate must not depend on git history to decide that.
//
// It used to: `git diff --name-only HEAD~1 HEAD | grep -qx VERSION`, which
// on a parentless commit cannot resolve HEAD~1, fails, matches nothing and
// reports "VERSION did not change" - about the one commit that introduces
// VERSION. Reported from ChristopherScot/nvdiff, whose first push carried
// VERSION=v0.1.0 and a green CI run that published nothing.
//
// The fix was not a fourth special case. The gate now asks GitHub whether
// the tag exists, so there is no history to walk and nothing to get wrong
// about its shape.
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

// workflow_dispatch is declared as a trigger, so it has to actually be
// able to cut a release. The job-level condition pinned the release to
// github.event_name == 'push', which left the manual trigger able to run
// the workflow but never to publish anything.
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

// The gate must open only on a definite "not released yet", never on any
// other failure.
//
// `gh release view` exits non-zero for a missing release AND for an auth
// failure, a network blip, or any API error - all indistinguishable by
// exit code alone. Treating them alike re-releases a version that already
// exists, and because softprops/action-gh-release UPDATES an existing
// release rather than failing, that silently overwrites assets under a
// tag people have already installed. A transient 401 would become a bad
// release that nothing reports.
//
// Reported by the infra-95 session against 7bbfd05. Verified against the
// real gh: a missing release returns {"message": "Not Found"}, bad
// credentials returns {"message": "Bad credentials"}, and both exit 1.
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

		// Opening the gate requires matching the 404 body explicitly...
		if !strings.Contains(yaml, `"message": *"Not Found"`) {
			t.Errorf("%s: gate does not require a definite Not Found to release", name)
		}
		// ...and anything unclassified has to stop the job.
		if !strings.Contains(yaml, "exit 1") {
			t.Errorf("%s: gate does not fail the job on an unclassifiable error", name)
		}
		// The bare form is what makes an auth error look like not-found.
		if strings.Contains(yaml, `gh release view "$tag" >/dev/null 2>&1`) {
			t.Errorf("%s: gate still treats any non-zero exit as not-released", name)
		}
	}
}

// A node service that depends on a generated client in a sibling
// directory has to build it before installing. npm's install hooks
// cannot be relied on for this: prepack is skipped for a `file:`
// dependency, and whether prepare gets that dependency's
// devDependencies installed changed between npm 11.19.0 and 11.19.1 -
// the first built it, the second failed with "tsc: not found".
func TestNodeServiceBuildsASiblingClient(t *testing.T) {
	a := nodeServiceArtifacts(t)
	if a.Dockerfile == "" {
		t.Fatal("node-service has no Dockerfile")
	}
	// The RUN line, not the bare path: the path still appears if the
	// step is commented out.
	run := "RUN " + clientBuildCmd
	if !strings.Contains(a.Dockerfile, run) {
		t.Errorf("the Dockerfile has no %q line; nothing builds a sibling generated client", run)
	}
	// Before `npm ci`, or the install resolves main into an empty dist.
	install := strings.Index(a.Dockerfile, "RUN npm ci")
	if install < 0 {
		t.Fatal("the Dockerfile does not run npm ci")
	}
	if strings.Index(a.Dockerfile, run) > install {
		t.Error("the client is built after npm ci, which is too late")
	}
}

// The Dockerfile is not the only thing that compiles against the
// client: `make test` runs tsc, and without dist/ it reports the
// package as missing entirely rather than unbuilt.
func TestNodeServiceMakefileBuildsASiblingClient(t *testing.T) {
	makefile := fileBody(t, nodeServiceArtifacts(t), "Makefile")
	// A recipe line, with or without make's @ silencer.
	if !strings.Contains(makefile, "\n\t@"+clientBuildCmd+"\n") && !strings.Contains(makefile, "\n\t"+clientBuildCmd+"\n") {
		t.Errorf("the Makefile has no %q recipe line; nothing builds a sibling generated client", clientBuildCmd)
	}

	// A prerequisite of deps, not of node_modules. CI runs `npm ci`
	// itself before `make test`, so the node_modules file target is
	// already satisfied and anything hanging off it never runs - which
	// is how this shipped broken once.
	if !strings.Contains(makefile, "deps: client node_modules") {
		t.Error("client is not a prerequisite of deps; a pre-installed " +
			"node_modules will skip it, which is what CI does")
	}
}

// How a generated client is built is written once, in a script the
// Dockerfile and the Makefile both run. It used to be written in each,
// and the Makefile copy said `npm install` within one commit of being
// copied from the Dockerfile's `npm ci` - which rewrites the client's
// committed lockfile. Two copies of one fact drift; this holds it to one.
func TestNodeServiceClientBuildRecipeIsWrittenOnce(t *testing.T) {
	a := nodeServiceArtifacts(t)

	script := fileBody(t, a, clientBuildScript)
	// The one pin on the recipe itself: npm ci, since `npm install` is
	// the drift that happened and rewrites the client's lockfile. Comment
	// lines are skipped: the script is allowed to say what it avoids.
	commands := stripComments(script)
	if !strings.Contains(commands, "npm ci") || strings.Contains(commands, "npm install") {
		t.Errorf("%s installs the client with something other than npm ci", clientBuildScript)
	}
	if !strings.Contains(script, "npm run build") {
		t.Errorf("%s does not build the client", clientBuildScript)
	}
	// `set -e` is what stops the loop at a failed client; the script
	// says why. Anchored to a line start: a comment in the script names
	// the flag too.
	if !strings.Contains(script, "\nset -e") {
		t.Errorf("%s does not stop on a failed client build", clientBuildScript)
	}

	// The recipe's SHAPE, not one spelling of it: installing a client
	// and then building it, in that order, in one place.
	//
	// This used to key on a loop over a path ending in clients/ts,
	// which stopped matching when the script began taking its list
	// from package.json's file: entries rather than a glob. The paths
	// were never the recipe - npm ci followed by npm run build is, and
	// that is what a second copy would have to restate. The Dockerfile
	// names clients/ts in a comment and runs npm run build for the
	// service itself; neither installs a client first, so neither
	// matches.
	// The recipe is: change into a client, install it, build it. The
	// cd is what separates it from the service installing and building
	// ITSELF, which the Dockerfile legitimately does with `RUN npm ci`
	// and `RUN npm run build` five lines apart - a marker keyed on the
	// two npm commands alone called that a restatement.
	//
	// Matched against the comment-stripped body. An earlier version of
	// this marker ran against the raw script and matched the prose
	// above the recipe, so a comment satisfied the invariant and the
	// fatal below could not fire.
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

// stripComments drops whole-line # comments, so an assertion about what
// a file DOES is not satisfied by a file saying what it avoids. Both
// halves of the recipe check need it: the script explains npm ci and
// npm run build in prose directly above running them.
//
// Not a shell parser - a trailing comment after a command stays, which
// is what we want, since the command is still there.
func stripComments(body string) string {
	var code []string
	for _, l := range strings.Split(body, "\n") {
		if !strings.HasPrefix(strings.TrimSpace(l), "#") {
			code = append(code, l)
		}
	}
	return strings.Join(code, "\n")
}

// clientBuildScript is where a node service keeps the one copy of how a
// generated client is built, and clientBuildCmd is how its Dockerfile
// and Makefile run it: via sh, since there is no exec bit (see writeFile
// in cmd_init.go).
const (
	clientBuildScript = "scripts/build-clients.sh"
	clientBuildCmd    = "sh " + clientBuildScript
)

// The Node service builds clients declared in package.json. Its own
// spec setting has no bearing on those dependencies.
func nodeServiceArtifacts(t *testing.T) Artifacts {
	t.Helper()
	r, err := Get("node-service")
	if err != nil {
		t.Fatal(err)
	}
	return r.Artifacts(testParams())
}

// fileBody is the rendered file at path, or a fatal: a missing file is
// never what a test about its contents means to check.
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

// clientFiles hardcodes HasSecurity: false, which is only correct
// while the scaffolded spec declares no securitySchemes. ogen keys
// its constructor signature off exactly that, so the day this
// template gains one, the generated client stops compiling - and the
// cause is a bool in another package. Fail here instead.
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

// A borrowed template brings its expectations with it.
//
// go-tui renders go-cli's update.go rather than keeping a copy of it
// (issue #9), and that template calls version(). go-tui's main.go did
// not define one, so the scaffolded TUI did not compile - `undefined:
// version` - while every test here stayed green, because nothing
// rendered a runtime's Go files and looked at them together.
//
// This parses them as one package and checks that every function the
// scaffold calls is defined somewhere in it. Parsing is not type
// checking: it cannot see into the dependencies, so it only judges
// calls to plain identifiers, which is exactly where a borrowed
// template's assumptions land.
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
				// api/ holds a generated client whose other half -
				// the ogen output its own go:generate writes - is not
				// rendered here, so its calls resolve to files this
				// test never sees.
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
				// Locals and parameters shadow package functions, so
				// collect the names this file binds and skip those.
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
						// A selector: pkg.Fn or x.Method. Out of reach.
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

// universe is the predeclared functions, which no scaffold defines.
var universe = map[string]bool{
	"append": true, "cap": true, "clear": true, "close": true,
	"complex": true, "copy": true, "delete": true, "imag": true,
	"len": true, "make": true, "max": true, "min": true, "new": true,
	"panic": true, "print": true, "println": true, "real": true,
	"recover": true,
	// Conversions to predeclared types parse as calls.
	"bool": true, "byte": true, "complex64": true, "complex128": true,
	"error": true, "float32": true, "float64": true, "int": true,
	"int8": true, "int16": true, "int32": true, "int64": true,
	"rune": true, "string": true, "uint": true, "uint8": true,
	"uint16": true, "uint32": true, "uint64": true, "uintptr": true, "any": true,
}

// versionRE is a full release tag and nothing else: three numeric
// components, an optional prerelease, no build metadata and no short
// form. Written out rather than composed from x/mod so this test can
// disagree with the production predicate.
var versionRE = regexp.MustCompile(`^v\d+\.\d+\.\d+(-[0-9A-Za-z.-]+)?$`)

// OapiGenVersion and go.mod's require line name the same version,
// always. A bump moves both or it is not finished.
//
// They answer different questions - go.mod says what this tool
// compiles against, the const says what a scaffolded service should
// `go run` - but the answers are not allowed to differ, so this
// asserts equality rather than some weaker relation. A `replace`
// changes what is on disk and leaves the require line alone, so it
// does not make these two disagree.
//
// Nothing else relates them: miss go.mod and this tool builds against
// an older library than it tells services to use; miss the const and
// every scaffolded service generates with the PREVIOUS generator
// while this repo's tests stay green, because
// TestThePinnedGeneratorAcceptsTheDirective shells out to whatever
// the const says. That second one surfaces in a consumer's repo,
// pointing nowhere.
//
// Reading go.mod rather than build info: build info reports what the
// linker included, a different question whose answer varies by build
// mode - a go.work workspace reports "(devel)". The require line is
// the fact being checked, so it is the thing read.
func TestTheGeneratorPinAgreesWithGoMod(t *testing.T) {
	// ../.. from internal/runtime, where `go test` runs.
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
