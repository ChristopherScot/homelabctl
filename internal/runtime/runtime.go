// Package runtime supplies project scaffolds, CI workflows and build commands.
// The render package handles Kubernetes resources for deployable services.
//
// The built-in runtimes pair a directory under templates/ with an embedded
// value in registered.go. A runtime that needs custom build logic can
// implement [Runtime] and register it here.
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

// File holds a scaffold's relative path and contents.
type File struct {
	Path string
	Body string
}

// Params supplies template inputs and selects the runtime's generation and
// dependency commands.
type Params struct {
	Name string
	Team string // owning team

	// Spec includes openapi.yml in service scaffolds. Some runtimes also
	// generate clients.
	Spec bool

	// SpecVersion comes from OpenAPI info.version. The generated clients
	// report it in the Client-Version header.
	SpecVersion string
	Module      string // Go module path
	Owner       string // GitHub owner with its original casing
	Port        int

	// Image is the registry path CI publishes to.
	Image string

	// PathFilter is the service directory for monorepo CI path filters and
	// build paths. It is empty in a dedicated repository.
	PathFilter string

	// BuildSteps holds the rendered steps.yaml that the workflow embeds.
	BuildSteps string
}

// HeyAPIVersion keeps @hey-api/openapi-ts in the generated package.json at the
// version oapi-gen uses.
func (p Params) HeyAPIVersion() string { return codegen.HeyAPIVersion }

// OapiGenVersion pins the generator used by go run. Keep it in sync with
// go.mod so the scaffold uses the same version as homelabctl. An unpinned
// generator could change CI output on an unrelated upstream release.
const OapiGenVersion = "v0.1.4"

// OapiGenCommand returns the pinned go run command for service generators.
func (p Params) OapiGenCommand() string {
	return "go run github.com/ChristopherScot/oapi-gen@" + OapiGenVersion
}

// TSClientDir is the TypeScript client directory relative to the service. It
// determines the --ts-out argument, template destinations and the path back to
// openapi.yml. Use a plain relative path without a trailing slash or dot
// segments because [TSClientSpecPath] counts each segment.
//
// If you move it, check the CLI, shell scripts and docs for literal clients/ts
// paths too.
const TSClientDir = "clients/ts"

// TSClientDir exposes the package constant to templates.
func (p Params) TSClientDir() string { return TSClientDir }

// TSClientSpecPath returns the path from the TypeScript client directory to
// openapi.yml. A relative path keeps the generated config valid in another
// checkout.
func TSClientSpecPath() string {
	up := strings.Repeat("../", len(strings.Split(TSClientDir, "/")))
	return up + "openapi.yml"
}

// HeyAPIConfig configures openapi-ts at the client package root. The generator
// writes into generated/ so it can clear its output without deleting the
// wrappers.
func (p Params) HeyAPIConfig() string {
	return codegen.HeyAPIConfigAtRoot(TSClientSpecPath())
}

// BinaryName returns the last component of the module path, falling back to
// the project name. A service named shlink-redirector can build a binary named
// go-shlink-redirector that .gitignore needs to match.
func (p Params) BinaryName() string {
	if i := strings.LastIndex(p.Module, "/"); i >= 0 {
		return p.Module[i+1:]
	}
	if p.Module != "" {
		return p.Module
	}
	return p.Name
}

// AppID derives the Android application ID from the module path or project
// name. For example, github.com/chris/pokemon/services/dex becomes
// com.github.chris.pokemon.services.dex. Changing the ID makes Android treat
// the build as a different app.
func (p Params) AppID() string {
	raw := p.Module
	if raw == "" {
		raw = p.Name
	}
	// Reverse the domain labels and keep the remaining path in order.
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
			// Replace punctuation such as hyphens with underscores.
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

// Title converts a project name such as "pokedex-tui" to the display name
// "Pokedex Tui".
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

// Context returns the service directory for Docker builds that need files from
// that service alone.
func (p Params) Context() string {
	if p.PathFilter != "" {
		return p.PathFilter
	}
	return "."
}

// RepoName extracts the GitHub repository name from the module path. CLI
// updates look up releases on the parent repository in a monorepo. Fall back
// to the project name if the path lacks a repository component.
func (p Params) RepoName() string {
	const host = "github.com/"
	m := p.Module
	if i := strings.Index(m, host); i >= 0 {
		m = m[i+len(host):]
	}
	// Expect owner/repo with optional subdirectories.
	parts := strings.Split(m, "/")
	if len(parts) >= 2 {
		return parts[1]
	}
	return p.Name
}

// RootContext keeps the entire repository in the Docker build context. A Node
// service can depend on a sibling's generated client through a file:
// dependency.
func (p Params) RootContext() string {
	return "."
}

// Dockerfile returns the service's Dockerfile path relative to the repository
// root. A monorepo build using [Params.RootContext] must name it explicitly.
func (p Params) Dockerfile() string {
	if p.PathFilter != "" {
		return p.PathFilter + "/Dockerfile"
	}
	return "Dockerfile"
}

// ServiceDir locates the service from the repository root. Action inputs such
// as cache-dependency-path ignore defaults.run.working-directory.
func (p Params) ServiceDir() string {
	if p.PathFilter != "" {
		return p.PathFilter
	}
	return "."
}

// RepoURL returns the repository's HTTPS URL. Keep the GitHub owner's casing
// so package.json matches the repository in the OIDC claim for npm provenance.
func (p Params) RepoURL() string {
	return "https://github.com/" + p.Owner + "/" + p.RepoName()
}

// NPMScope lowercases the GitHub owner for npm package names.
func (p Params) NPMScope() string {
	return strings.ToLower(p.Owner)
}

// NPMPackage returns the scoped package name for the TypeScript client.
func (p Params) NPMPackage() string {
	return "@" + p.NPMScope() + "/" + p.Name + "-client"
}

// Artifacts contains the files and workflows a runtime contributes to a
// project. Callers use these fields to decide what to write.
type Artifacts struct {
	Files []File

	// Dockerfile is empty for projects without a container image.
	Dockerfile string

	// Workflow builds and tests the project in GitHub Actions.
	Workflow string

	// PublishWorkflow holds the optional npm publishing workflow. Trusted
	// publishing identifies a workflow by filename, so projects share the
	// name publish.yaml.
	PublishWorkflow string

	// Deployable tells init to render Kubernetes manifests and Argo CD
	// parameters.
	Deployable bool

	// SelfUpdates reports whether the binary can replace itself through
	// its update command. Android apps ship release assets too, but
	// Android installs the APK.
	SelfUpdates bool
}

// Runtime describes how to scaffold and build one type of project.
type Runtime interface {
	// Name identifies the runtime in the CLI and service config.
	Name() string

	// GeneratesClients reports whether the runtime builds clients from
	// openapi.yml. A Node service can document its API without generating
	// clients.
	GeneratesClients() bool

	// SpecFiles lists the templates' output paths that regen may rewrite.
	// Exclude the service's openapi.yml and files that the code generator
	// derives from it.
	SpecFiles() []string

	// Artifacts renders the project files and workflows for p.
	Artifacts(p Params) Artifacts

	// SupportsHardened reports whether the image can run as UID 65532 with
	// a read-only root filesystem.
	SupportsHardened() bool

	// Generate lists commands to run in order in the service directory. It
	// returns nil for projects without a spec or generation steps.
	Generate(p Params) [][]string

	// Lock lists the dependency commands for this scaffold, such as go mod
	// tidy or npm install --package-lock-only. The spec can add a client
	// lockfile.
	Lock(p Params) [][]string

	// Upgrade lists dependency upgrades for init. Keep upgrades out of
	// regen so a new release cannot change its output in CI.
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
