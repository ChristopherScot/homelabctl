// Package runtime defines project scaffolds, CI workflows and build commands.
// See registered.go for the templates each runtime uses.
package runtime

import (
	"fmt"
	"sort"
	"strings"

	"github.com/ChristopherScot/oapi-gen/codegen"
)

// InitialSpecVersion sets info.version in the starter OpenAPI document.
// Generated clients use the same version.
const InitialSpecVersion = "0.1.0"

// File holds a scaffold file's contents and its project-relative path.
type File struct {
	Path string
	Body string
}

// Params configures the scaffold and its build commands.
type Params struct {
	Name string
	Team string

	// Spec includes openapi.yml. Only some runtimes generate clients.
	Spec bool

	// SpecVersion supplies the Client-Version header from OpenAPI
	// info.version.
	SpecVersion string
	Module      string
	Owner       string // GitHub owner with its original casing
	Port        int

	Image string

	// PathFilter is the service directory in a monorepo. CI builds in it and
	// watches it for changes. It is empty in a dedicated repository.
	PathFilter string

	BuildSteps string

	// ChangesJob is the workflow job that decides whether the service or a
	// sibling it builds from changed. It is empty in a dedicated repository,
	// where every change belongs to the service.
	ChangesJob string
}

// TestCondition is the if: condition for a monorepo job that tests the
// service. The job runs when the service or a sibling changed. GitHub
// reports success for a job that its condition skips, so a required check
// passes when neither changed. If the changes job fails, the job runs.
// YAML reads a leading ! as a tag, so the condition keeps its ${{ }}.
func (p Params) TestCondition() string {
	return "${{ !cancelled() && needs.changes.outputs.test != 'false' }}"
}

// PublishCondition limits image pushes, tags and releases in a monorepo to
// changes in the service's own files. If the changes job fails, nothing
// publishes, so a sibling change cannot deploy or release the service. Use
// it inside other conditions.
func (p Params) PublishCondition() string {
	return "needs.changes.outputs.publish == 'true'"
}

// HeyAPIVersion keeps @hey-api/openapi-ts in the generated package.json at the
// version oapi-gen uses.
func (p Params) HeyAPIVersion() string { return codegen.HeyAPIVersion }

// OapiGenVersion pins go run to the version in go.mod so upstream releases
// cannot change CI output.
const OapiGenVersion = "v0.1.4"

// OapiGenCommand returns the go run command pinned to [OapiGenVersion].
func (p Params) OapiGenCommand() string {
	return "go run github.com/ChristopherScot/oapi-gen@" + OapiGenVersion
}

// TSClientDir must be relative, without dot segments or a trailing slash.
// [TSClientSpecPath] counts path segments. Check scripts and docs for
// hardcoded clients/ts paths before moving it.
const TSClientDir = "clients/ts"

// TSClientDir gives templates the client directory relative to the service.
func (p Params) TSClientDir() string { return TSClientDir }

// TSClientSpecPath locates openapi.yml relative to the client package.
func TSClientSpecPath() string {
	up := strings.Repeat("../", len(strings.Split(TSClientDir, "/")))
	return up + "openapi.yml"
}

// HeyAPIConfig keeps generated code in a subdirectory so openapi-ts can clear
// it without deleting wrappers.
func (p Params) HeyAPIConfig() string {
	return codegen.HeyAPIConfigAtRoot(TSClientSpecPath())
}

// BinaryName uses the last Go module path component, which can differ from
// the project name. It falls back to that name without a module.
func (p Params) BinaryName() string {
	if i := strings.LastIndex(p.Module, "/"); i >= 0 {
		return p.Module[i+1:]
	}
	if p.Module != "" {
		return p.Module
	}
	return p.Name
}

// AppID maps github.com/chris/pokemon/services/dex to
// com.github.chris.pokemon.services.dex. Changing the ID makes Android
// install a separate app.
func (p Params) AppID() string {
	raw := p.Module
	if raw == "" {
		raw = p.Name
	}
	parts := strings.Split(raw, "/")
	var out []string
	if host := strings.Split(parts[0], "."); len(host) > 1 {
		for i := len(host) - 1; i >= 0; i-- {
			out = append(out, host[i])
		}
		parts = parts[1:]
	}
	out = append(out, parts...)

	for i, seg := range out {
		seg = strings.Map(func(r rune) rune {
			switch {
			case r >= 'a' && r <= 'z', r >= '0' && r <= '9':
				return r
			case r >= 'A' && r <= 'Z':
				return r + ('a' - 'A')
			}
			return '_'
		}, seg)
		if seg == "" || (seg[0] >= '0' && seg[0] <= '9') {
			seg = "a" + seg
		}
		out[i] = seg
	}
	id := strings.Join(out, ".")
	if !strings.Contains(id, ".") {
		// Android application IDs need at least two segments.
		id = "app." + id
	}
	return id
}

// Title converts "pokedex-tui" to "Pokedex Tui".
func (p Params) Title() string {
	words := strings.FieldsFunc(p.Name, func(r rune) bool { return r == '-' || r == '_' })
	for i, w := range words {
		if w != "" {
			words[i] = strings.ToUpper(w[:1]) + w[1:]
		}
	}
	if len(words) == 0 {
		return p.Name
	}
	return strings.Join(words, " ")
}

// Context limits Docker builds to the service directory.
func (p Params) Context() string {
	if p.PathFilter != "" {
		return p.PathFilter
	}
	return "."
}

// RepoName locates releases on the parent GitHub repository in a monorepo. It
// falls back to the project name.
func (p Params) RepoName() string {
	const host = "github.com/"
	m := p.Module
	if i := strings.Index(m, host); i >= 0 {
		m = m[i+len(host):]
	}
	parts := strings.Split(m, "/")
	if len(parts) >= 2 {
		return parts[1]
	}
	return p.Name
}

// RootContext includes sibling packages for Node file: dependencies.
func (p Params) RootContext() string {
	return "."
}

// Dockerfile gives the explicit path needed when building from
// [Params.RootContext].
func (p Params) Dockerfile() string {
	if p.PathFilter != "" {
		return p.PathFilter + "/Dockerfile"
	}
	return "Dockerfile"
}

// ServiceDir supplies the repository-relative path for Actions inputs, which
// ignore defaults.run.working-directory.
func (p Params) ServiceDir() string {
	if p.PathFilter != "" {
		return p.PathFilter
	}
	return "."
}

// RepoURL preserves owner casing to match GitHub's OIDC claim for npm
// provenance.
func (p Params) RepoURL() string {
	return "https://github.com/" + p.Owner + "/" + p.RepoName()
}

// NPMScope lowercases the GitHub owner for npm package names.
func (p Params) NPMScope() string {
	return strings.ToLower(p.Owner)
}

// NPMPackage returns the scoped name of the TypeScript client package.
func (p Params) NPMPackage() string {
	return "@" + p.NPMScope() + "/" + p.Name + "-client"
}

// Artifacts holds the files a runtime contributes to a project.
type Artifacts struct {
	Files []File

	// Dockerfile is empty for projects without a container image.
	Dockerfile string

	Workflow string

	// PublishWorkflow uses the shared publish.yaml name because npm trusted
	// publishing identifies workflows by filename.
	PublishWorkflow string

	// Deployable tells init to render Kubernetes manifests and Argo CD
	// parameters.
	Deployable bool

	// SelfUpdates marks binaries with a built-in updater. Android handles APK
	// installation itself.
	SelfUpdates bool
}

// Runtime describes how to scaffold and build one type of project.
type Runtime interface {
	// Name identifies the runtime in config.yaml and on the command line.
	Name() string

	// GeneratesClients distinguishes code generation from a
	// documentation-only spec.
	GeneratesClients() bool

	// SpecFiles lists templates regen can overwrite. It excludes openapi.yml
	// and code generated from it.
	SpecFiles() []string

	// Artifacts renders the project files and workflows for p.
	Artifacts(p Params) Artifacts

	// SupportsHardened reports whether the image can run as UID 65532 with
	// a read-only root filesystem.
	SupportsHardened() bool

	// Generate lists commands to run in order in the service directory. It
	// returns nil for projects without a spec or generation steps.
	Generate(p Params) [][]string

	// Lock lists dependency commands. A spec can add a separate client
	// lockfile.
	Lock(p Params) [][]string

	// Upgrade runs only at init so regen stays reproducible.
	Upgrade() [][]string
}

var registry = map[string]Runtime{}

// Register adds a runtime by name and panics on a duplicate.
func Register(r Runtime) {
	if _, dup := registry[r.Name()]; dup {
		panic("runtime registered twice: " + r.Name())
	}
	registry[r.Name()] = r
}

// Get returns the named runtime or an error listing the available names.
func Get(name string) (Runtime, error) {
	r, ok := registry[name]
	if !ok {
		return nil, fmt.Errorf("unknown runtime %q; available: %v", name, Names())
	}
	return r, nil
}

// Names returns registered runtime names in sorted order.
func Names() []string {
	out := make([]string, 0, len(registry))
	for n := range registry {
		out = append(out, n)
	}
	sort.Strings(out)
	return out
}
