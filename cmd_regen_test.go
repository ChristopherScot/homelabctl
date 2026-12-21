package main

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/ChristopherScot/homelabctl/internal/runtime"
	"gopkg.in/yaml.v3"
)

func regenFixture(t *testing.T, specVersion, goVersion, pkgVersion string) string {
	t.Helper()
	dir := t.TempDir()
	write := func(name, body string) {
		t.Helper()
		if err := os.MkdirAll(filepath.Dir(filepath.Join(dir, name)), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, name), []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	write("openapi.yml", "openapi: 3.0.3\ninfo:\n  title: t\n  version: "+specVersion+"\npaths: {}\n")
	write("api/client.go", "package api\n\nconst ClientVersion = \""+goVersion+"\"\n")
	// clients/ts/, where the generated client actually lives. The
	// fixture used to write this at the service root, which is why a
	// path that had stopped matching reality still passed.
	write("clients/ts/package.json", "{\n  \"name\": \"@o/t-client\",\n  \"version\": \""+pkgVersion+"\"\n}\n")
	return dir
}

func TestSyncVersionsReportsWhatIsStale(t *testing.T) {
	dir := regenFixture(t, "0.3.0", "0.1.0", "0.2.0")

	stale, err := syncVersions(dir, "0.3.0", true)
	if err != nil {
		t.Fatalf("syncVersions: %v", err)
	}
	if len(stale) != 2 {
		t.Fatalf("stale = %v, want both files", stale)
	}

	// --check must not write.
	b, _ := os.ReadFile(filepath.Join(dir, "api", "client.go"))
	if !strings.Contains(string(b), `"0.1.0"`) {
		t.Error("--check modified api/client.go")
	}
}

func TestSyncVersionsRewritesBoth(t *testing.T) {
	dir := regenFixture(t, "0.3.0", "0.1.0", "0.2.0")

	if _, err := syncVersions(dir, "0.3.0", false); err != nil {
		t.Fatalf("syncVersions: %v", err)
	}
	for _, f := range []string{"api/client.go", "clients/ts/package.json"} {
		b, err := os.ReadFile(filepath.Join(dir, f))
		if err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(string(b), "0.3.0") {
			t.Errorf("%s was not updated to the spec version:\n%s", f, b)
		}
	}
}

func TestSyncVersionsIsQuietWhenCurrent(t *testing.T) {
	dir := regenFixture(t, "1.0.0", "1.0.0", "1.0.0")
	stale, err := syncVersions(dir, "1.0.0", false)
	if err != nil {
		t.Fatalf("syncVersions: %v", err)
	}
	if len(stale) != 0 {
		t.Errorf("reported %v for an up-to-date service", stale)
	}
}

// Rewriting package.json by re-marshalling would reorder keys and
// reformat a file a person maintains.
func TestPackageVersionEditPreservesTheFile(t *testing.T) {
	in := []byte("{\n  \"name\": \"@o/t\",\n  \"version\": \"0.1.0\",\n  \"files\": [\n    \"clients/ts\"\n  ]\n}\n")
	out, changed, err := setPackageVersion(in, "0.4.0")
	if err != nil {
		t.Fatal(err)
	}
	if !changed {
		t.Fatal("reported no change")
	}
	got := string(out)
	if !strings.Contains(got, `"version": "0.4.0"`) {
		t.Errorf("version not set:\n%s", got)
	}
	// Everything else must survive byte for byte.
	for _, want := range []string{`"name": "@o/t"`, "\"files\": [\n    \"clients/ts\"\n  ]"} {
		if !strings.Contains(got, want) {
			t.Errorf("rewriting the version disturbed the rest of the file:\n%s", got)
		}
	}
}

func TestSpecVersionRequiresAString(t *testing.T) {
	dir := t.TempDir()
	for _, tc := range []struct{ field, want string }{
		{"", ""},
		{"version: 1.2", ""},
		{`version: "1.2"`, "1.2"},
		{"version: 1.2.3", "1.2.3"},
	} {
		body := "openapi: 3.0.3\ninfo:\n  title: t\n  " + tc.field + "\npaths: {}\n"
		if err := writeFile(filepath.Join(dir, "openapi.yml"), body); err != nil {
			t.Fatal(err)
		}
		wantErr := tc.want == ""
		if got, err := specVersion(dir); got != tc.want || (err != nil) != wantErr {
			t.Errorf("specVersion for %q = (%q, %v), want %q, wantErr=%v", tc.field, got, err, tc.want, wantErr)
		}
		if problems := problemsFor(t, body); hasProblem(problems, "info.version") != wantErr {
			t.Errorf("checkSpec for %q reported %v", tc.field, problems)
		}
	}
}

func TestRegenAdoptsSpecWithoutReplacingUserFiles(t *testing.T) {
	for _, rt := range []string{"go-service", "node-service"} {
		t.Run(rt, func(t *testing.T) {
			dir := t.TempDir()
			t.Chdir(dir)
			o := initOpts{name: "widget", owner: "acme", runtimeID: rt, noSpec: true, localOnly: true, yes: true, skipTidy: true}
			if err := runInit(o); err != nil {
				t.Fatal(err)
			}
			cfg := filepath.Join(dir, "config.yaml")
			spec := filepath.Join(dir, "openapi.yml")
			// Stub external tools only. The first regen must create all the
			// files they need, including the directory the npm command uses.
			bin := t.TempDir()
			for _, tool := range []string{"go", "npm"} {
				if err := os.WriteFile(filepath.Join(bin, tool), []byte("#!/bin/sh\nexit 0\n"), 0o755); err != nil {
					t.Fatal(err)
				}
			}
			t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
			if err := runRegen(cfg, false); err != nil {
				t.Fatal(err)
			}
			if _, err := os.Stat(spec); !os.IsNotExist(err) {
				t.Fatal("spec: false created openapi.yml")
			}
			original := readFileForTest(t, cfg)
			if err := writeFile(cfg, strings.Replace(original, "spec: false", "spec: true", 1)); err != nil {
				t.Fatal(err)
			}
			if err := runRegen(cfg, true); err == nil || !strings.Contains(err.Error(), "openapi.yml") {
				t.Fatalf("--check should report the missing spec, got %v", err)
			}
			if _, err := os.Stat(spec); !os.IsNotExist(err) {
				t.Fatal("--check created openapi.yml")
			}
			if err := runRegen(cfg, false); err != nil {
				t.Fatal(err)
			}
			var starter struct {
				Info map[string]any
			}
			if err := yaml.Unmarshal([]byte(readFileForTest(t, spec)), &starter); err != nil {
				t.Fatal(err)
			}
			if starter.Info["title"] != o.name || starter.Info["version"] != runtime.InitialSpecVersion {
				t.Fatalf("unexpected starter spec info: %#v", starter.Info)
			}
			// A rerun from a subdirectory must use the service's version.
			custom := "openapi: 3.0.3\ninfo: {title: Mine, version: \"2.3.4\"}\npaths: {}\n"
			if err := writeFile(spec, custom); err != nil {
				t.Fatal(err)
			}
			t.Chdir(filepath.Join(dir, "deploy"))
			if err := runRegen(cfg, false); err != nil {
				t.Fatal(err)
			}
			if got := readFileForTest(t, spec); got != custom {
				t.Fatalf("regen replaced the existing spec with %s", got)
			}
			if rt == "go-service" {
				pkg := readFileForTest(t, filepath.Join(dir, "clients/ts/package.json"))
				if !strings.Contains(pkg, `"version": "2.3.4"`) {
					t.Errorf("client version does not match openapi.yml: %s", pkg)
				}
			}
		})
	}
}

// regen has no --owner: it is given a service directory and nothing
// else. The owner is the npm scope the TypeScript client publishes
// under, so losing it renders "@/name-client", which npm rejects - at
// publish time, long after regen reported success.
func TestOwnerComesFromTheModulePath(t *testing.T) {
	for _, tc := range []struct{ mod, want string }{
		{"module github.com/acme/svc\n", "acme"},
		{"module github.com/acme/mono/services/svc\n\ngo 1.22\n", "acme"},
		{"module svc\n", ""}, // no owner to find
		{"", ""},             // no go.mod at all
	} {
		dir := t.TempDir()
		if tc.mod != "" {
			if err := os.WriteFile(filepath.Join(dir, "go.mod"), []byte(tc.mod), 0o644); err != nil {
				t.Fatal(err)
			}
		}
		if got := ownerFromModule(dir); got != tc.want {
			t.Errorf("ownerFromModule(%q) = %q, want %q", tc.mod, got, tc.want)
		}
	}
}

// The TypeScript client's package.json must carry the SPEC's version,
// not the version a service was created with.
//
// Two separate bugs made it lie, and both were invisible:
//   - syncVersions looked for package.json at the service root, where it
//     used to live. os.ReadFile failed silently after the client moved to
//     clients/ts/, so nothing was ever rewritten.
//   - artifactParams hardcoded InitialSpecVersion, so regen rendered the
//     template with 0.1.0 whatever openapi.yml said.
//
// The result was an npm package advertising 0.1.0 while containing a
// 0.2.0 API - a consumer pinning ^0.1.0 would get battle endpoints it
// had no reason to expect.
func TestSpecVersionReachesTheTypeScriptClient(t *testing.T) {
	dir := regenFixture(t, "0.4.0", "0.1.0", "0.1.0")

	stale, err := syncVersions(dir, "0.4.0", false)
	if err != nil {
		t.Fatal(err)
	}
	var sawPkg bool
	for _, f := range stale {
		if f == filepath.Join("clients", "ts", "package.json") {
			sawPkg = true
		}
	}
	if !sawPkg {
		t.Errorf("stale = %v, does not name the TypeScript client's package.json", stale)
	}

	b, err := os.ReadFile(filepath.Join(dir, "clients", "ts", "package.json"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(b), `"version": "0.4.0"`) {
		t.Errorf("client package.json was not synced to the spec:\n%s", b)
	}
}

func TestInvalidSpecIsNeverReplacedByAStarter(t *testing.T) {
	dir := t.TempDir()
	t.Chdir(dir)
	const invalid = "openapi: [unfinished"
	if err := writeFile("openapi.yml", invalid); err != nil {
		t.Fatal(err)
	}
	if err := writeFile("config.yaml", "name: widget\nteam: platform\nruntime: go-service\nspec: true\n"); err != nil {
		t.Fatal(err)
	}
	o := initOpts{name: "widget", owner: "acme", localOnly: true, yes: true, skipTidy: true}
	check := func(cmd string, err error) {
		t.Helper()
		if err == nil || !strings.Contains(err.Error(), "parsing openapi.yml") {
			t.Fatalf("%s: wanted a spec parse error, got %v", cmd, err)
		}
		if readFileForTest(t, "openapi.yml") != invalid || len(ls(t, dir)) != 2 {
			t.Fatalf("%s: invalid spec was overwritten or used to generate files", cmd)
		}
	}
	check("init", runInit(o))
	check("regen", runRegen("config.yaml", false))
}

// regen must not rebuild the module path from the service name.
//
// A monorepo service lives at github.com/owner/repo/services/<name>, and
// RepoURL is derived from that. Reconstructing it from the name alone
// gives github.com/owner/<name> - a repository that does not exist - and
// npm's --provenance then rejects the publish for a repository.url that
// does not match the OIDC claim.
func TestModuleFromGoMod(t *testing.T) {
	for _, tc := range []struct{ name, gomod, want string }{
		{"monorepo", "module github.com/christopherscot/pokemon/services/pokedex\n\ngo 1.27\n",
			"github.com/christopherscot/pokemon/services/pokedex"},
		{"standalone", "module github.com/o/svc\n", "github.com/o/svc"},
		{"no go.mod", "", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			if tc.gomod != "" {
				if err := os.WriteFile(filepath.Join(dir, "go.mod"), []byte(tc.gomod), 0o644); err != nil {
					t.Fatal(err)
				}
			}
			if got := moduleFromGoMod(dir); got != tc.want {
				t.Errorf("moduleFromGoMod = %q, want %q", got, tc.want)
			}
		})
	}
}

// The owner comes from the git remote, which carries GitHub's canonical
// casing. go.mod is lowercase by convention, and npm compares
// repository.url against the OIDC claim literally - so taking the owner
// from go.mod alone publishes a package that can never verify.
func TestOwnerFromRemoteKeepsGitHubCasing(t *testing.T) {
	dir := t.TempDir()
	for _, args := range [][]string{
		{"init", "-q"},
		{"remote", "add", "origin", "https://github.com/ChristopherScot/pokemon.git"},
	} {
		cmd := exec.Command("git", append([]string{"-C", dir}, args...)...)
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Skipf("git unavailable: %v: %s", err, out)
		}
	}
	if got := ownerFromRemote(dir); got != "ChristopherScot" {
		t.Errorf("ownerFromRemote = %q, want ChristopherScot", got)
	}

	// ssh remotes too, which is what a cloned repo often has.
	exec.Command("git", "-C", dir, "remote", "set-url", "origin",
		"git@github.com:ChristopherScot/pokemon.git").Run()
	if got := ownerFromRemote(dir); got != "ChristopherScot" {
		t.Errorf("ssh remote: ownerFromRemote = %q, want ChristopherScot", got)
	}
}

// `regen --check` reports a file this tool owns that differs from its
// template.
//
// It used to answer from syncVersions alone, which compares two version
// strings, and so called a service up to date while generate_clients.go
// - the file that names the generator the service runs - had drifted.
// The flag says "report what is stale", and CI's own staleness gate is
// a separate `git diff` precisely because this could not be trusted.
func TestRegenCheckSeesATemplateOwnedFileDrift(t *testing.T) {
	dir := regenFixture(t, "0.1.0", "0.1.0", "0.1.0")
	write := func(name, body string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(dir, name), []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	write("go.mod", "module github.com/acme/widget\n\ngo 1.22\n")
	write("config.yaml", "name: widget\nteam: platform\nruntime: go-service\nport: 3000\nspec: true\n")
	// Drifted: whatever the template says, it does not say this.
	write("generate_clients.go", "package main\n\n// not what the template renders\n")

	err := runRegen(filepath.Join(dir, "config.yaml"), true)
	if err == nil {
		t.Fatal("regen --check reported no drift, so a stale generate_clients.go passes it")
	}
	if !strings.Contains(err.Error(), "out of date") {
		t.Errorf("error = %v, want it to name files out of date", err)
	}
}

// A read that fails for any reason other than "not there" is not
// "nothing to sync".
//
// Both files were read with `if b, err := os.ReadFile(x); err == nil`
// and no else, so a permission or I/O failure reported the same
// nothing as a clean file - and --check then told the user everything
// was up to date. The comment two blocks up records the last time a
// silent read failure here shipped a wrong version to npm.
//
// A directory in the file's place rather than chmod 000: root ignores
// the mode, so the chmod version would pass in a container and prove
// nothing.
func TestSyncVersionsRefusesAnUnreadableFile(t *testing.T) {
	for _, c := range []struct{ name, path string }{
		{"goClient", filepath.Join("api", "client.go")},
		{"tsPackage", filepath.Join("clients", "ts", "package.json")},
	} {
		t.Run(c.name, func(t *testing.T) {
			for _, checkOnly := range []bool{false, true} {
				dir := regenFixture(t, "1.2.3", "1.2.3", "1.2.3")
				full := filepath.Join(dir, c.path)
				if err := os.Remove(full); err != nil {
					t.Fatal(err)
				}
				if err := os.Mkdir(full, 0o755); err != nil {
					t.Fatal(err)
				}

				if _, err := syncVersions(dir, "1.2.3", checkOnly); err == nil {
					t.Errorf("checkOnly=%v: an unreadable %s was reported as nothing to sync", checkOnly, c.path)
				}
			}
		})
	}
}

// A file that is genuinely absent is still not an error: a service
// with no spec has no generated client to keep in step.
func TestSyncVersionsIgnoresAMissingFile(t *testing.T) {
	for _, path := range []string{
		filepath.Join("api", "client.go"),
		filepath.Join("clients", "ts", "package.json"),
	} {
		dir := regenFixture(t, "1.2.3", "1.2.3", "1.2.3")
		if err := os.Remove(filepath.Join(dir, path)); err != nil {
			t.Fatal(err)
		}
		if _, err := syncVersions(dir, "1.2.3", true); err != nil {
			t.Errorf("a missing %s was an error: %v", path, err)
		}
	}
}
