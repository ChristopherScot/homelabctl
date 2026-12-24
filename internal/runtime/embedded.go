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

//go:embed templates
var templates embed.FS

type tmpl struct {
	// dst is the project path. Only .tmpl sources expand Params.
	dst string

	specOnly bool

	// Keep regen independent of specOnly. Regenerating openapi.yml would
	// erase the author's endpoints.
	regen bool

	// plain selects an alternate template for projects without a spec.
	plain string
}

type embedded struct {
	name       string
	dir        string
	deployable bool
	hardened   bool

	selfUpdates bool

	generateClients [][]string

	lock     [][]string
	specLock [][]string

	upgrade [][]string

	files map[string]tmpl
}

func (e embedded) Name() string           { return e.name }
func (e embedded) SupportsHardened() bool { return e.hardened }
func (e embedded) GeneratesClients() bool { return len(e.generateClients) > 0 }

// Generate returns the client generation commands, or nil without a spec.
func (e embedded) Generate(p Params) [][]string {
	if !p.Spec {
		return nil
	}
	return e.generateClients
}

// SpecFiles returns the sorted paths regen may replace from templates.
func (e embedded) SpecFiles() []string {
	var out []string
	for _, t := range e.files {
		if t.regen && t.dst != "" {
			out = append(out, t.dst)
		}
	}
	// Only oapi-gen sees pagination and security settings. Comparing clients
	// to a starter template falsely flagged paginated APIs as stale (#66).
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

func (e embedded) swap(src string, p Params) string {
	if !p.Spec {
		if alt := e.files[src].plain; alt != "" {
			return alt
		}
	}
	return src
}

// Qualified paths let go-tui borrow go-cli/update.go.tmpl. The TUI must
// supply the version function it calls.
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
		panic(fmt.Sprintf("runtime %q: missing template %s: %v", e.name, name, err))
	}
	return string(b)
}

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
	p.ChangesJob = e.changesJob(p)
	// The workflow bypasses renderFiles, so it needs its own variant
	// selection.
	a.Workflow = e.render(e.swap("workflow.yaml", p), p)
	if p.Spec {
		if body := e.readIfPresent("publish.yaml"); body != "" {
			a.PublishWorkflow = body
		}
	}
	return a
}

func (e embedded) buildSteps(p Params) string {
	return strings.TrimRight(e.render("steps.yaml", p), "\n") + "\n"
}

// changesJob starts with a newline so workflows can place it right after
// "jobs:" and render nothing in a dedicated repository.
func (e embedded) changesJob(p Params) string {
	if p.PathFilter == "" {
		return ""
	}
	return "\n" + strings.TrimRight(e.render("shared/changes_job.yaml", p), "\n") + "\n"
}

func (e embedded) renderFiles(p Params) []File {
	srcs := make([]string, 0, len(e.files))
	for src, t := range e.files {
		// In a monorepo the workflow lives outside the service directory.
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

// A service can use openapi.yml for documentation alone, with no generated
// transport to wrap.
func (e embedded) clientFiles(p Params) []File {
	if !p.Spec || !e.GeneratesClients() {
		return nil
	}
	cp := apiclient.Params{
		Name:       p.Name,
		Version:    p.SpecVersion,
		Package:    "api",
		ImportPath: p.NPMPackage(),
		Published:  true,
		// Adding a security scheme to the starter spec can make ogen require
		// a SecuritySource in NewClient.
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
