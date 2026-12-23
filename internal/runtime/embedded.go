package runtime

import (
	"bytes"
	"embed"
	"fmt"
	"github.com/ChristopherScot/oapi-gen/apiclient"
	"path"
	"sort"
	"strings"
	"text/template"
)

// templates holds the source files for the built-in runtimes.
//
//go:embed templates
var templates embed.FS

// tmpl describes how to include one file in a scaffold.
type tmpl struct {
	// dst is the path in the generated project. For files with a
	// destination, renderFiles expands .tmpl sources with Params and
	// copies other files unchanged.
	dst string

	// specOnly omits the file from projects without a spec.
	specOnly bool

	// regen lets homelabctl regen replace this file from its template.
	// Keep this separate from specOnly. The author owns openapi.yml, and
	// rewriting an existing spec would erase their endpoints.
	regen bool

	// plain selects an alternate template for projects without a spec.
	plain string
}

// embedded implements [Runtime] using a directory under templates/.
type embedded struct {
	name string
	dir  string
	// deployable enables Dockerfile and manifest generation.
	deployable bool
	hardened   bool

	// selfUpdates marks binaries that ship an update command.
	selfUpdates bool

	// generateClients lists commands to generate server and client code.
	generateClients [][]string

	// lock lists dependency commands shared by projects with and without a
	// spec.
	lock [][]string
	// specLock adds dependency commands for generated clients.
	specLock [][]string

	// upgrade lists the dependency upgrades that init can run.
	upgrade [][]string

	// files keeps each template's destination and variants together. A
	// misspelt key in a separate variants map once produced an empty
	// output path.
	files map[string]tmpl
}

func (e embedded) Name() string           { return e.name }
func (e embedded) SupportsHardened() bool { return e.hardened }
func (e embedded) GeneratesClients() bool { return len(e.generateClients) > 0 }

// Generate returns the commands that require openapi.yml, or nil without a
// spec.
func (e embedded) Generate(p Params) [][]string {
	if !p.Spec {
		return nil
	}
	return e.generateClients
}

// SpecFiles returns the sorted paths regen refreshes from templates.
func (e embedded) SpecFiles() []string {
	var out []string
	for _, t := range e.files {
		if t.regen && t.dst != "" {
			out = append(out, t.dst)
		}
	}
	// Leave client code to oapi-gen generate self. It reads pagination and
	// security settings from the spec that Params lacks. Comparing
	// clients/ts/index.ts with the starter template gave false stale-file
	// reports for paginated APIs (issue #66).
	sort.Strings(out)
	return out
}

func (e embedded) Lock(p Params) [][]string {
	cmds := append([][]string(nil), e.lock...)
	if p.Spec {
		cmds = append(cmds, e.specLock...)
	}
	return cmds
}
func (e embedded) Upgrade() [][]string { return e.upgrade }

// swap selects the plain template if the project lacks a spec and an alternate
// exists.
func (e embedded) swap(src string, p Params) string {
	if !p.Spec {
		if alt := e.files[src].plain; alt != "" {
			return alt
		}
	}
	return src
}

// templatePath resolves a name under the runtime's template directory. A
// qualified name like go-cli/update.go.tmpl selects a different runtime's
// file. The go-tui scaffold supplies the version function that go-cli's
// updater calls.
func (e embedded) templatePath(name string) string {
	dir := e.dir
	if i := strings.Index(name, "/"); i >= 0 {
		dir, name = name[:i], name[i+1:]
	}
	return path.Join("templates", dir, name)
}

func (e embedded) read(name string) string {
	b, err := templates.ReadFile(e.templatePath(name))
	if err != nil {
		// A missing required template means the binary has an
		// incomplete scaffold.
		panic(fmt.Sprintf("runtime %q: missing template %s: %v", e.name, name, err))
	}
	return string(b)
}

// readIfPresent returns the contents of an optional template or an empty
// string if it cannot read the file.
func (e embedded) readIfPresent(name string) string {
	b, err := templates.ReadFile(e.templatePath(name))
	if err != nil {
		return ""
	}
	return string(b)
}

func (e embedded) render(name string, p Params) string {
	t, err := template.New(name).Parse(e.read(name))
	if err != nil {
		panic(fmt.Sprintf("runtime %q: template %s: %v", e.name, name, err))
	}
	var buf bytes.Buffer
	if err := t.Execute(&buf, p); err != nil {
		panic(fmt.Sprintf("runtime %q: template %s: %v", e.name, name, err))
	}
	return buf.String()
}

// Artifacts renders the starter files, workflows and optional Dockerfile.
func (e embedded) Artifacts(p Params) Artifacts {
	a := Artifacts{Files: e.renderFiles(p), Deployable: e.deployable, SelfUpdates: e.selfUpdates}
	a.Files = append(a.Files, e.clientFiles(p)...)
	if e.deployable {
		a.Dockerfile = e.render("Dockerfile", p)
	}
	p.BuildSteps = e.buildSteps(p)
	// The workflow bypasses renderFiles, so select its plain variant here
	// too.
	a.Workflow = e.render(e.swap("workflow.yaml", p), p)
	if p.Spec {
		if body := e.readIfPresent("publish.yaml"); body != "" {
			a.PublishWorkflow = body
		}
	}
	return a
}

// buildSteps renders the GitHub Actions steps with one trailing newline.
func (e embedded) buildSteps(p Params) string {
	return strings.TrimRight(e.render("steps.yaml", p), "\n") + "\n"
}

func (e embedded) renderFiles(p Params) []File {
	// Sort by source path so repeated init runs list files in the same
	// order.
	srcs := make([]string, 0, len(e.files))
	for src, t := range e.files {
		// The caller chooses the workflow destination, which can sit
		// outside the service directory in a monorepo.
		if t.dst == "" {
			continue
		}
		if !p.Spec && e.files[src].specOnly {
			continue
		}
		srcs = append(srcs, src)
	}
	sort.Strings(srcs)

	out := make([]File, 0, len(e.files))
	for _, src := range srcs {
		dst := e.files[src].dst
		src = e.swap(src, p)
		body := e.read(src)
		if strings.HasSuffix(src, ".tmpl") {
			body = e.render(src, p)
		}
		out = append(out, File{Path: dst, Body: body})
	}
	return out
}

// clientFiles adds Go and TypeScript wrappers from oapi-gen to services that
// generate clients. Runtimes that use the spec for documentation have no
// transport to wrap.
func (e embedded) clientFiles(p Params) []File {
	if !p.Spec || !e.GeneratesClients() {
		return nil
	}
	cp := apiclient.Params{
		Name:    p.Name,
		Version: p.SpecVersion,
		Package: "api",
		// The published TypeScript client uses the owner's npm scope.
		ImportPath: p.NPMPackage(),
		Published:  true,
		// The starter spec has no security schemes, so ogen's
		// NewClient needs no SecuritySource. Revisit this if
		// TestScaffoldedSpecHasNoSecuritySchemes fails.
		HasSecurity: false,
	}

	var out []File
	goFiles, err := apiclient.Go(cp)
	if err != nil {
		panic(err)
	}
	for _, f := range goFiles {
		out = append(out, File{Path: "api/" + f.Path, Body: f.Body})
	}
	tsFiles, err := apiclient.TypeScript(cp)
	if err != nil {
		panic(err)
	}
	for _, f := range tsFiles {
		out = append(out, File{Path: TSClientDir + "/" + f.Path, Body: f.Body})
	}
	return out
}
