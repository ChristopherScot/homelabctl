<p align="center">
  <img src="assets/logo.png" alt="Platy the Platypus" width="200">
</p>

<h1 align="center">homelabctl</h1>

<p align="center">Create a Go or TypeScript project and deploy a service to the homelab.</p>

`homelabctl init` writes starter code, a Makefile and GitHub Actions
workflows. For a web service it also writes a Dockerfile and the
Kubernetes manifests that Argo CD reads. Edit `config.yaml` and run
`homelabctl render` to change how the service runs.

## Contents

- [Runtimes](#runtimes)
- [Install](#install)
- [Quickstart](#quickstart-your-first-service)
- [How deployment works](#how-deployment-works)
- [Changing your service](#changing-your-service)
- [Adding secrets](#adding-secrets)
- [Putting it on the internet](#putting-it-on-the-internet)
- [Scaling to zero](#scaling-to-zero)
- [Scheduled jobs](#scheduled-jobs)
- [Adding a database](#adding-a-database)
- [Refreshing project files](#refreshing-project-files)
- [Command reference](#command-reference)
- [When something goes wrong](#when-something-goes-wrong)

## Runtimes

Choose a runtime with `homelabctl init <name> --runtime <runtime>`.
Each guide includes a working example and instructions for releasing it.

| Runtime | Project | First command after setup |
| --- | --- | --- |
| [go-service](docs/runtimes/go-service.md) | Go HTTP service with an OpenAPI spec and clients in Go and TypeScript | `go run .` |
| [node-service](docs/runtimes/node-service.md) | Fastify service with handwritten TypeScript routes | `make run` |
| [go-cli](docs/runtimes/go-cli.md) | Cobra command-line tool for macOS and Linux | `go run . --help` |
| [go-tui](docs/runtimes/go-tui.md) | Full-screen Bubble Tea app for macOS and Linux | `go run .` |
| [go-mobile](docs/runtimes/go-mobile.md) | Gio app with a desktop development window and Android APK releases | `go run .` |

`go-service` is the default. For example, `homelabctl init hello`
creates a Go service. Add `--no-spec` to a Go or Node service to skip
`openapi.yml`. To add the contract later, set `spec: true` in `config.yaml`
and run `make regen`. Review the starter spec against your actual routes.
Existing handlers and workflows stay in place.

For a typed client from someone else's OpenAPI spec, see
[oapi-gen](https://github.com/ChristopherScot/oapi-gen), the generator
that `homelabctl` runs for Go services.

## Install

Choose the archive for your platform from the
[latest release](https://github.com/ChristopherScot/homelabctl/releases/latest).

| Platform | Archive |
| --- | --- |
| Apple Silicon Mac | `homelabctl_darwin_arm64.tar.gz` |
| Intel Mac | `homelabctl_darwin_amd64.tar.gz` |
| Linux x86-64 | `homelabctl_linux_amd64.tar.gz` |
| Linux ARM64 | `homelabctl_linux_arm64.tar.gz` |

This example installs the Apple Silicon build in `~/bin`. For another
platform, change `archive`. The release includes `checksums.txt` so you
can compare the archive's SHA-256 digest before unpacking it.

```sh
archive=homelabctl_darwin_arm64.tar.gz
curl -fLO "https://github.com/ChristopherScot/homelabctl/releases/latest/download/$archive"
mkdir -p "$HOME/bin"
tar -xzf "$archive" -C "$HOME/bin" homelabctl
export PATH="$HOME/bin:$PATH"
homelabctl version
```

If a new terminal reports `command not found`, add the `export PATH`
line to your shell startup file, such as `~/.zshrc`. If macOS blocks
the download, check the source and follow
[Apple's instructions for opening a trusted app](https://support.apple.com/en-us/102445).

To enable tab completion in Zsh, run the command below. For Bash,
replace `zsh` with `bash`. Pass `--file` for a custom startup file.

```sh
homelabctl completion install zsh
```

For fish, `homelabctl completion install fish` creates the completion
directory and exits with the command to write the script.

### Updates

A release build checks for updates before running your command, except
when you invoke `update` itself. After installing a newer release, it
restarts with the same arguments, working directory and terminal streams.
For example, `homelabctl regen` runs once on the new version.

The check times out after 5 seconds and downloads after 2 minutes.
A failed automatic check or install prints a warning to stderr and the
current version continues. A failed restart stops the command. Builds
that report `dev` skip updates.

```sh
homelabctl update --check   # check without installing
homelabctl update           # install a newer release
```

### Project tools

| Tool | When you need it |
| --- | --- |
| [Git](https://git-scm.com/downloads) | Working with repositories and recording the source for Argo CD |
| [GitHub CLI](https://cli.github.com/) | Creating or cloning a repository and opening the GitOps pull request |
| [Go 1.27](https://go.dev/doc/install) | Building Go services, tools and apps |
| [Node.js 24+](https://nodejs.org/en/download) and npm | Running a Node service or preparing the TypeScript client for a Go service |
| [kubectl](https://kubernetes.io/docs/tasks/tools/) | Live checks during rendering, Argo CD status and troubleshooting |
| Make | Running the same project targets as CI |

For a Node service, check `node --version` before running `init`.
The project requires Node.js 24 or later during installation. For an Android
release, see the [SDK and JDK requirements](docs/runtimes/go-mobile.md#building-an-apk).

Sign in with `gh auth login` before using GitHub. For local setup without
a GitHub repository, run `homelabctl init hello --local-only --owner
Example` in an empty directory. That writes into the current directory.
Replace `Example` with your GitHub user or organization.

## Quickstart (your first service)

### Create the project

Start in the directory where you keep your projects.

```sh
homelabctl init hello --runtime go-service
cd hello
```

`init` uses `--owner` or `HOMELAB_OWNER` if set. Otherwise it prompts
for an owner and suggests your `gh` login when available. Review the
plan before confirming. The command creates a public repository by
default, reuses an existing one if found and writes the project files
in the checkout.

```text
hello/
  openapi.yml        API contract
  main.go            startup and shutdown
  server.go          handlers
  api/               generated Go server interface and client
  clients/ts/        generated TypeScript client
  config.yaml        deployment settings
  deploy/hello/      Kubernetes manifests and argocd.json
  Dockerfile         container build
  .github/workflows/ service build and npm publication
```

If `init` prints a dependency warning, it has already written the files
and can still exit successfully. The warning lists command arguments
without shell quoting. After fixing the cause, run `homelabctl regen`
in `hello/` to regenerate the clients, tidy the Go module and refresh
the npm lockfile.

### Run it locally

```sh
go test ./...
go run .
```

In another terminal, run `curl http://localhost:3000/healthz`.
The service should respond with `{"status":"ok"}`. For restarts on
save, install [wgo](https://github.com/bokwoon95/wgo) with
`go install github.com/bokwoon95/wgo@latest` and run `wgo run .`.

Edit `server.go` to change the handlers. To add an endpoint, edit
`openapi.yml` and run `homelabctl regen`. The compiler identifies any
missing handler methods. See the [Go example](docs/runtimes/go-service.md#adding-an-endpoint).

### Push the service

From `hello/`, check the files before committing.

```sh
homelabctl check
homelabctl diff
git status --short
git add -A
git commit -m "hello: first version"
git push -u origin main
gh run watch
```

Wait for the build to pass. Make sure the cluster and Image Updater
can read the [container package](https://docs.github.com/en/packages/working-with-a-github-packages-registry/working-with-the-container-registry).
Private images need registry credentials even when the workflow can
push them.

### Register with Argo CD

`register` needs a local checkout of the homelab GitOps repository.
It looks in `~/homelab` by default. If yours is elsewhere, set
`HOMELAB_REPO` to its path. Both checkouts need an `origin` remote.

```sh
homelabctl register
```

Review and merge the registration pull request in the GitOps repository.
If the command returns no link, check for an open registration pull
request. The entry may already match, or the command may have updated
an existing branch.

```sh
homelabctl status
kubectl get pods -n hello
```

For this starter, look for `Synced / Healthy` and a running pod.
See [When something goes wrong](#when-something-goes-wrong) if the
rollout stalls.

## How deployment works

Kubernetes runs the containers described in the service's YAML
manifests. On `main`, a successful build pushes the service image to GitHub
Container Registry (GHCR). Pull requests build the image without
pushing it.

The homelab ApplicationSet reads `<name>/argocd.json` from the GitOps
repository. That file points Argo CD to the service repository and
its manifest directory, such as `deploy/hello/` or
`services/hello/deploy/hello/`. Argo CD follows the default branch
and syncs the resources listed in `kustomization.yaml`.

The generated workload uses `:latest` and `imagePullPolicy: IfNotPresent`.
Image Updater tracks the digest behind `:latest` and writes it to
`spec.source.kustomize.images` on the live Argo CD Application. The
digest lives in the cluster, so Git history alone can't tell you which
image is running.

Ordinary code changes don't require another registration. Rerun
`homelabctl register` if the team, namespace, image repository, source
URL or manifest path changes. A rename also changes the registration
path. Plan the old service's removal separately because deleting its
registration can delete running resources.

## Changing your service

A minimal `config.yaml` for the quickstart service needs the project
identity and image repository. Replace `example` with your lowercase
GitHub owner.

```yaml
name: hello
team: me-myself-and-i
runtime: go-service
image:
  repository: ghcr.io/example/hello
```

After editing the config, run these commands from the service directory.

```sh
homelabctl render
homelabctl check
git status --short
git diff -- deploy/
```

`render` writes the manifests and refreshes `config.schema.json` beside
the config. Review new files as well as tracked changes. Commit the
config, schema and generated files together. Rendering doesn't delete
old files, so check for obsolete resources before committing.

The CLI validates the config against its embedded schema. Use the local
`config.schema.json` for editor completion.

| Setting | Meaning and defaults |
| --- | --- |
| `name` | Required. Use 1 to 40 lowercase letters, digits or hyphens. Start with a letter and end with a letter or digit. |
| `team` | Required. Identifies the owner in labels and registration. |
| `runtime` | Required. Use `go-service` or `node-service` for a web service. |
| `module` | Go module path for scaffolding. The default uses the owner and repo, including `services/<name>` in a monorepo. |
| `spec` | Defaults to `true`. Enables OpenAPI setup and regeneration. |
| `image.repository` | Registry path without a tag. Required to render. The generated workflow logs in to GHCR. |
| `namespace` | Defaults to the service name. |
| `port` | The service listens on `3000` by default. |
| `replicas` | Defaults to `1`. Sets the maximum with [scale-to-zero](#scaling-to-zero). |
| `probes.path` | Liveness path, also used for readiness by default. Starts at `/healthz`. |
| `probes.readyPath` | Separate readiness path for deciding whether to send traffic. |
| `resources` | `cpuRequest` defaults to `10m`. Go defaults to `32Mi` for `memoryRequest` and `64Mi` for `memoryLimit`. For `node-service`, the defaults are `96Mi` and `256Mi`. |
| `hardened` | Defaults to `true` for a non-root container with a read-only root filesystem. |
| `metrics` | Defaults to `true` to add scrape annotations for `/metrics`. |
| `env`, `secrets` | [Environment variables and credentials](#adding-secrets). |
| `ingress` | [Hostnames and routing](#putting-it-on-the-internet). By default the service has no Ingress. |
| `kind` | Defaults to `service`. For `cronjob`, see [Scheduled jobs](#scheduled-jobs). |
| `manifests` | Extra files such as a [database manifest](#adding-a-database). |

### Setting a minimum client version

To block a broken client that's still sending requests, set a lower
bound in `config.yaml`.

```yaml
minVersion: v0.3.0
```

For example, an API request with `Client-Version: 0.2.9` gets `410 Gone`.
Generated clients don't retry that response. Requests without a version
still work, so a plain `curl` request won't test the limit.

Use a leading `v` and three version numbers in the config. Choose the
oldest version you're willing to serve. The renderer skips setting
`MIN_VERSION` from this field when you omit it or specify `v0.0.1`. An
explicit `env.MIN_VERSION` takes precedence.

### Patching a generated manifest

`patches` takes a YAML fragment keyed by resource kind. For example,
add an annotation to the generated Deployment with this config.

```yaml
patches:
  Deployment: |
    metadata:
      annotations:
        example.com/owner: platform
```

Mappings merge, but **a list replaces the entire existing list**.
Use `env` to add a variable. Patching `containers` with one field can
remove the image and other settings. On Deployments and CronJobs, the
renderer can flag lost top-level fields on the first container. Review
the full diff even if the check passes.

`overrides` replaces a whole generated file by filename. Its value is
a YAML string. The renderer replaces `{{ .ImageURL }}` with
`<image.repository>:latest`. Maintain the rest of that file yourself.

## Adding secrets

Put credentials in Vault. Commit only their paths and property names
to `config.yaml`.

```yaml
secrets:
  vaultPath: hello/config
  keys:
    - API_TOKEN
    - DATABASE_URL: legacy_connection_string
    - SHARED_TOKEN: other-service/config/api_token
```

Under the `kv` mount, `API_TOKEN` reads `api_token` at `hello/config`.
`DATABASE_URL` reads a differently named property at the same path.
The last key reads `api_token` from `other-service/config`.

Preview the Vault policy and Kubernetes auth role first.

```sh
homelabctl vault
```

The policy grants data reads at the default and additional Vault paths
**and their descendants**, plus read and list access to the corresponding
metadata. Access covers more than the named properties. Choose narrow
paths and review shared credentials before applying.

Set `VAULT_ADDR` and use a token with permission to manage the policy
and role. The CLI checks `VAULT_TOKEN`, `VAULT_TOKEN_FILE` and then
`~/.vault-token`, which `vault login` normally writes.

```sh
homelabctl vault --apply
homelabctl render
homelabctl check
```

`--apply` writes the policy, writes the role and reads the role back
to check the bindings, policies and TTL. It doesn't store the secret
values. Rerun it when access paths or role bindings change.

After you push the rendered files, External Secrets uses the service's
ServiceAccount and SecretStore to read Vault. For `hello` it writes a
Kubernetes Secret named `hello-secrets` with a one-hour refresh interval.
The container reads its keys as environment variables.

### Using a Kubernetes Secret

If a database operator already manages a Secret, reference it directly
alongside ordinary values. The Secret must exist in the pod's namespace.

```yaml
env:
  LOG_LEVEL: debug
  DATABASE_URL:
    secretKeyRef:
      name: hello-db-app
      key: uri
```

Containers read environment variables at startup. After rotating a
Secret, check whether the pods restarted. Restart the workload if
they still use the old value.

The renderer lists Secret names under
`reloader.stakater.com/secret-reload-on-change`. The homelab's
[Reloader version](https://github.com/stakater/Reloader/blob/v1.4.16/internal/pkg/options/flags.go#L14-L22)
looks for `secret.reloader.stakater.com/reload` by default.
The generated annotation alone won't trigger a restart.

## Putting it on the internet

Without `ingress`, the service has only its in-cluster address. To
publish a hostname, use a domain you control and point it at the right
ingress controller. Render, commit and push the changes.

```yaml
ingress:
  hosts:
    - hello.example.com
  public: true
```

The default is LAN access. Each host can override `ingress.public`.
For example, expose one name publicly and keep the other on the LAN.

```yaml
ingress:
  hosts:
    - hello.home.example.com
    - name: hello.example.com
      tls: true
      public: true
      rateLimitRPS: 10
```

The renderer groups hosts by controller, TLS setting and rate limit.
This example produces a LAN Ingress and a public Ingress. The optional
`rateLimitRPS` sets a per-client-IP limit for that host on each controller
replica.

For a prefix such as `ingress.path: /api`, nginx strips the prefix
before forwarding the request. Paths must start with `/`. Only the root
path can end with a slash.

### LAN names and Authelia

The renderer asks cert-manager for a certificate by default on eligible
hosts. Single-label names and private suffixes such as `.lab`, `.local`
and `.internal` default to HTTP. Include at least one TLS-enabled
hostname that can get a certificate, even in a LAN-only config.

```yaml
ingress:
  hosts:
    - hello.home.example.com
    - hello.lab
  authelia: true
```

Use `authelia: true` on the LAN to require login. The login host resolves
only on the LAN, so validation rejects a public host in that config.

## Scaling to zero

For a web service that can sleep between requests, add `scaleToZero: {}`
and an Ingress. The default idle period is 900 seconds. This example
uses two minutes and an optional waking page.

```yaml
ingress:
  hosts: [hello.home.example.com]
scaleToZero:
  idleSeconds: 120
  wakingPage: waking-page.html
```

Create a nonempty UTF-8 file named `waking-page.html` beside
`config.yaml` or omit `wakingPage`. The renderer stores the page in a
ConfigMap. During a cold start the KEDA HTTP add-on can return the page
with `Refresh: 5`. Without a page, the interceptor holds the request
while the service starts.

The cluster needs KEDA and its HTTP add-on. `render` writes
`scale-to-zero.yaml` and routes ingress traffic through the interceptor.
Requests sent directly to the service bypass it and can't wake an idle
deployment. Use the root ingress path. CronJobs and path prefixes
don't support this option.

KEDA controls the Deployment's replica count. Set `replicas` in
`config.yaml` for the maximum. Leave `spec.replicas` out of Deployment
patches. The renderer also rejects patches or overrides of
`scale-to-zero.yaml` and `kustomization.yaml` while this feature is on.

If NetworkPolicies restrict traffic to the pods, allow the `keda`
namespace to reach the container port. A rule allowing only
`ingress-nginx` will block the interceptor. The renderer checks policies
listed in `manifests`. It can't check other policies already on the
cluster.

## Scheduled jobs

For a process that runs to completion, change the workload to a CronJob.
Make sure the program exits when the job is done.

```yaml
kind: cronjob
schedule: "0 3 * * *"
timeZone: America/New_York
```

This runs daily at 3 a.m. New York time. The renderer uses UTC when
`timeZone` is absent. It sets `concurrencyPolicy: Forbid` and a
600-second active deadline. CronJobs have no Service or health probes.
Remove any `ingress` or `scaleToZero` setting.

When converting an existing service, run `homelabctl render` and check
`deploy/<name>/` for obsolete files. Rendering leaves old manifests on
disk. Review and remove the retired files, including `deployment.yaml`
and `service.yaml`, before running `homelabctl check`.

## Adding a database

Check whether an existing database will work and follow the cluster's
storage and backup conventions. For a new database, write a manifest
beside `config.yaml` and list its filename in the config.

```yaml
manifests:
  - db.yaml
```

Use a filename without a directory path. Each nonempty YAML document
needs `apiVersion` and `kind`. `render` copies the file to
`deploy/<name>/manifests/` and lists it in `kustomization.yaml`.
Commit the source file and generated copy. Argo CD applies it on sync.

**Protect persistent data before removing a resource.** The homelab
enables automatic pruning. To ask Argo CD to
[skip pruning](https://argo-cd.readthedocs.io/en/stable/user-guide/sync-options/)
a resource, add this annotation to its manifest and sync it before
removing the file from the resource list.

```yaml
metadata:
  annotations:
    argocd.argoproj.io/sync-options: Prune=false
```

Deleting the GitOps registration is a separate operation. The homelab
ApplicationSet can [delete the Application and its resources](https://argo-cd.readthedocs.io/en/stable/operator-manual/applicationset/Application-Deletion/).
Don't rely on `Prune=false` to protect a database during Application
deletion. Check backups and the operator's retention settings first.

## Refreshing project files

A new `homelabctl` release can change what `render` or `regen` writes.
It doesn't automatically update the Dockerfile, Makefile or CI workflows
that `init` wrote. Start with a clean working tree and run `init` from
the project directory to adopt selected templates.

In a monorepo, run this in `services/hello/` and omit `--parent-repo`.
Combining that flag with `--overwrite` targets the matching checkout
root or the supplied directory itself. Workflow paths then reach two
levels above that directory and can leave the checkout. Update
monorepo workflows by hand at the repository root. Without
`--parent-repo`, `init` looks for workflows under the service itself.

```sh
homelabctl init hello --overwrite Dockerfile,Makefile
git status --short
git diff
```

`--overwrite` skips GitHub repository setup. For a readable file whose
contents would change, it shows a diff and asks before replacing it.
If selected, `kustomization.yaml` and `argocd.json` are rewritten without
a diff or per-file prompt. `--yes` skips all confirmation prompts.

An unknown path lists eligible files. Go projects include `main.go` and
`scaffold_test.go`, so save any project-specific changes first.
The template selection excludes `config.yaml`, `openapi.yml`, `server.go`,
`go.mod` and `go.sum`.

Other steps can still write files. Service projects refresh
`config.schema.json`, and generators and dependency commands can change
other files. Go projects run `go get -u ./...` and `go mod tidy`.
A Go service with a spec also runs `go generate ./...` before upgrading
and refreshes the TypeScript lockfile after tidying. Node services run
`npm install --package-lock-only`. Review the dependency changes too.

A normal local rerun with `--local-only` fills in missing files and
refreshes `kustomization.yaml` and `argocd.json` even when they exist.
Without an explicit `--runtime`, `init` checks the current directory
for a valid config and recognizable project files. Pass the runtime
explicitly if it can't identify the project.

## Command reference

Run service commands from the directory containing `config.yaml`.
Most can find that file in a parent up to the repository root. The spec
check looks in the working directory. Use `--help` for all flags.

| Command | Action |
| --- | --- |
| `homelabctl init <name>` | Create a project or refresh selected files. |
| `homelabctl render` | Write `deploy/<name>/` and refresh the editor schema. |
| `homelabctl render --dry-run` | Load the config and try preflight. Stops before reading extra manifests or rendering output. |
| `homelabctl register` | Open or update a GitOps registration through a pull request. |
| `homelabctl regen` | With `spec: true`, create a missing spec and refresh generated files and dependencies. |
| `homelabctl regen --check` | Check the spec and any managed client versions and templates without running generators. |
| `homelabctl check [dir]` | Inspect manifests and check `openapi.yml` in the working directory if present and enabled. |
| `homelabctl diff` | Compare a fresh render with local files, including uncommitted edits. |
| `homelabctl image` | Print `image.repository` for the image build. |
| `homelabctl status` | Read the service's Argo CD Application through `kubectl`. |
| `homelabctl status --all` | Check service configs in the current Git repository. |
| `homelabctl vault` | Print the Vault policy and role commands. Add `--apply` to write them. |
| `homelabctl update` | Install a newer release. Add `--check` for a read-only check. |
| `homelabctl version` | Print the running version. |

### Options for init

| Flag | Action |
| --- | --- |
| `--runtime` | Choose the project type. New projects default to `go-service`. |
| `--owner` | Set the GitHub user or organization. Takes precedence over `HOMELAB_OWNER`. |
| `--no-spec` | Start a Go or Node service without an OpenAPI contract. |
| `--parent-repo tools` | For initial setup, put the project under `services/<name>/` in the `tools` repository. |
| `--private` | Make a new GitHub repository private. |
| `--dry-run` | Preview setup without creating a repository or writing files. |
| `--local-only` | Skip GitHub setup. Dependency commands can still use the network. |
| `--remote-only` | Set up the repository and checkout without scaffolding files. |
| `--overwrite` | Refresh a comma-separated list of [project files](#refreshing-project-files) from the project directory. Omit `--parent-repo`. |
| `--yes` | Skip confirmation prompts. Like `--dry-run`, use the `gh` login when no owner is set. |

## When something goes wrong

### A config change didn't deploy

Run `homelabctl diff`. It ignores blank lines, whole-line comments
and trailing spaces. It also masks the key and value on `image`,
`digest` and `newTag` lines.

Check `git status --short` and `git diff -- deploy/` first. Save any
edits you want to keep before `homelabctl render` overwrites files.
Run it, then check both Git commands again to see all changes,
including new files and updated comments. Push the generated files
with the config.

Before writing, `render` tries to compare the config with the live
Deployment. It can block a possible rename, missing environment variables
or a change to an existing custom ServiceAccount. Review the warning
before using `--force`. That flag bypasses blocking preflight findings.
If the cluster is unreachable, rendering continues without the live check.

### Argo CD skipped a manifest

Run `homelabctl check`. It checks for a top-level `images:` line in
`kustomization.yaml` and compares its resource list with the files on
disk. It also looks for invalid YAML, `CHANGEME` and abbreviated image
hashes in generated manifests. If `kubectl` can list External Secrets resources,
it also checks for the API version the renderer uses.

Add missing resources through `manifests` in `config.yaml` and render
again. Direct edits to `kustomization.yaml` disappear on the next render.
`check` verifies the paths under `manifests/` but leaves their contents
out of the generated YAML checks. Kubernetes can still reject a resource
during sync.

### An API change broke the build

Run `homelabctl regen` after editing `openapi.yml`. Implement any
missing Go methods in `server.go`, then run `make test`. If CI reports
stale generated files, inspect the changes from `regen` and `render`
and commit the relevant files, including new ones.

### The pod isn't running

Use the service's namespace and label. For a scale-to-zero service,
try a request through the Ingress first.

```sh
kubectl get pods -n hello
kubectl describe pods -n hello -l app=hello
kubectl logs -n hello -l app=hello
kubectl logs -n hello -l app=hello --previous
```

| Symptom | Check |
| --- | --- |
| `ImagePullBackOff` | Image name, registry access and the latest CI build |
| `CrashLoopBackOff` | Previous container logs and failing probes |
| `OOMKilled` | Memory use and `resources.memoryLimit` in `config.yaml` |
| `CreateContainerConfigError` | Pod events for a missing Secret or key. For Vault, inspect the ExternalSecret and review `homelabctl vault`. |
| `Pending` | Scheduling events, capacity and volume claims |

A [required Secret or key](https://kubernetes.io/docs/concepts/configuration/secret/)
can prevent startup, so check pod events even when the container has
no logs.

### The service is healthy but the code is old

```sh
gh run list --limit 5
homelabctl status
kubectl get application hello -n argocd -o jsonpath='{.spec.source.kustomize.images}'
```

Check that CI pushed the expected image and Image Updater recorded its
digest. A `Synced / Healthy` Application can still point at an older
image. Without a digest, a node may reuse a cached `:latest` image.

### The files pass local checks but sync fails

`homelabctl status` reports the revision, last sync and any resource
problems that Argo CD recorded. For example, a database can fail
while the Deployment is healthy.

```text
pokedex: OutOfSync / Degraded
  last sync failed: one or more objects failed to apply
  cluster/pokedex-db: OutOfSync / Degraded
    instance pokedex-db-1 is not ready
```

The command returns an error for Application conditions, `Degraded`
health or `OutOfSync` status. `Progressing` alone can be normal during
a rollout. Use `homelabctl status --all` to check other services in the
repository.
