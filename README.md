<p align="center">
  <img src="assets/logo.png" alt="Platy the Platypus" width="200">
</p>

<h1 align="center">homelabctl</h1>

<p align="center">Create a Go or TypeScript project and deploy a service to the homelab.</p>

`homelabctl init` creates a project with a Makefile and GitHub Actions
workflows. Web services also get a Dockerfile and Kubernetes manifests.
To change the deployment, edit `config.yaml` and run `homelabctl render`.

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

| Runtime | Project | First command after setup |
| --- | --- | --- |
| [go-service](docs/runtimes/go-service.md) | Go HTTP service with an OpenAPI spec and clients in Go and TypeScript | `go run .` |
| [node-service](docs/runtimes/node-service.md) | Fastify service with handwritten TypeScript routes | `make run` |
| [go-cli](docs/runtimes/go-cli.md) | Cobra command-line tool for macOS and Linux | `go run . --help` |
| [go-tui](docs/runtimes/go-tui.md) | Full-screen Bubble Tea app for macOS and Linux | `go run .` |
| [go-mobile](docs/runtimes/go-mobile.md) | Gio app with a desktop development window and Android APK releases | `go run .` |

`homelabctl init hello` defaults to `go-service`. Use `--no-spec` to start
a Go or Node service without `openapi.yml`. To add it later, set
`spec: true` in `config.yaml` and run `make regen`. Match the starter spec
to your routes. Regen leaves existing handlers and workflows alone.

To generate a typed client from someone else's spec, use
[oapi-gen](https://github.com/ChristopherScot/oapi-gen), the generator
behind `go-service`.

## Install

Choose the archive for your platform from the
[latest release](https://github.com/ChristopherScot/homelabctl/releases/latest).

| Platform | Archive |
| --- | --- |
| Apple Silicon Mac | `homelabctl_darwin_arm64.tar.gz` |
| Intel Mac | `homelabctl_darwin_amd64.tar.gz` |
| Linux x86-64 | `homelabctl_linux_amd64.tar.gz` |
| Linux ARM64 | `homelabctl_linux_arm64.tar.gz` |

Choose your archive and download it in an empty directory. This example
checks the Apple Silicon build against the release's SHA-256 checksums.

```sh
archive=homelabctl_darwin_arm64.tar.gz
release=https://github.com/ChristopherScot/homelabctl/releases/latest/download
curl -fLO "$release/$archive"
curl -fLO "$release/checksums.txt"
awk -v file="$archive" '$2 == file' checksums.txt | shasum -a 256 -c -
```

Continue only if the check prints `OK` for your archive. In the same
shell, unpack the binary into `~/bin`.

```sh
mkdir -p "$HOME/bin"
tar -xzf "$archive" -C "$HOME/bin" homelabctl
export PATH="$HOME/bin:$PATH"
homelabctl version
```

If a new terminal reports `command not found`, add the `export PATH`
line to your shell startup file, such as `~/.zshrc`. If macOS blocks
the download, check the source and follow
[Apple's instructions for opening a trusted app](https://support.apple.com/en-us/102445).

Run `homelabctl completion install zsh` or `homelabctl completion install bash`.
Pass `--file` to choose a different startup file. For fish,
`homelabctl completion install fish` creates the completion directory,
prints the command to stderr and exits with status 1. Run the printed
command to write the script.

### Updates

Release builds check for updates before each command except `update`.
After installing a release, the new binary runs your command once with
the same arguments, working directory and terminal streams.

The check times out after 5 seconds and the download after 2 minutes.
If the check or install fails, the current version warns on stderr and
continues. A failed restart stops the command. Development builds
(`dev`) skip updates.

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

Check `node --version` before creating a Node service. Installation
requires Node.js 24 or later. For Android, see the
[SDK and JDK requirements](docs/runtimes/go-mobile.md#building-an-apk).

Sign in with `gh auth login` to use GitHub. To work locally, start in an
empty directory and run `homelabctl init hello --local-only --owner Example`.
Replace `Example` with your GitHub user or organization. This writes
directly into the current directory.

## Quickstart (your first service)

### Create the project

Start in the directory where you keep your projects.

```sh
homelabctl init hello --runtime go-service
cd hello
```

Set the owner with `--owner` or `HOMELAB_OWNER`. If you omit both,
`init` prompts you and suggests your `gh` login when available.
Review the plan before confirming. By default, `init` creates a public
repository or reuses an existing one and writes files in the checkout.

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

`init` can exit successfully after a dependency warning. The files are
already on disk. Fix the cause and run `homelabctl regen` in `hello/` to
regenerate clients, tidy the Go module and refresh the npm lockfile.
The warning shows arguments without shell quoting.

### Run it locally

```sh
go test ./...
go run .
```

Run `curl http://localhost:3000/healthz` in a second terminal. Expect
`{"status":"ok"}`. For restarts on save, install
[wgo](https://github.com/bokwoon95/wgo) with
`go install github.com/bokwoon95/wgo@latest` and run `wgo run .`.

Edit handlers in `server.go`. For a [new endpoint](docs/runtimes/go-service.md#adding-an-endpoint),
edit `openapi.yml` and run `homelabctl regen`. The compiler reports
missing handler methods.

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

In a monorepo, each service's workflow runs on every pull request and
push. Its jobs skip when neither the service nor a directory in
`SIBLINGS` changed. Only a change to the service's own files publishes an
image, tag or release. To block merges that fail CI, require the
`build <name>` check for a service or `test <name>` for a tool or app.
GitHub counts a skipped job as passing.

### Register with Argo CD

Keep a checkout of the homelab GitOps repo at `~/homelab` or set
`HOMELAB_REPO` to its path. Both checkouts need an `origin` remote.

```sh
homelabctl register
```

Review and merge the GitOps registration PR. If `register` gives no
link, look for an existing PR. The command may have updated its branch,
or the registration may already match.

```sh
homelabctl status
kubectl get pods -n hello
```

For this starter, look for `Synced / Healthy` and a running pod.
See [When something goes wrong](#when-something-goes-wrong) if the
rollout stalls.

## How deployment works

CI builds the container image on pull requests and pushes it to
GitHub Container Registry (GHCR) after a successful build on `main`.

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

For the quickstart service, replace `example` in this minimal
`config.yaml` with your lowercase GitHub owner.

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

`render` writes manifests and refreshes `config.schema.json` for your
editor. The CLI validates against its embedded schema. Review new files
and remove obsolete manifests yourself. Commit the config, schema and
generated files together.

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

Set the oldest client version you support in `config.yaml`.

```yaml
minVersion: v0.3.0
```

An API request with `Client-Version: 0.2.9` now gets `410 Gone`.
Generated clients skip retries on that response. Include the header
when testing with `curl`. Unversioned requests still pass.

Use a leading `v` and three version numbers. Omitting `minVersion` or
setting it to `v0.0.1` leaves `MIN_VERSION` unset unless you provide
`env.MIN_VERSION`, which takes precedence.

If the live Deployment sets `MIN_VERSION`, preflight can block a render
even when `minVersion` supplies that value. It checks `env` and secret
keys for the variable. Review the proposed change before using `--force`.

### Patching a generated manifest

Key each YAML fragment by resource kind. This patch adds a Deployment
annotation.

```yaml
patches:
  Deployment: |
    metadata:
      annotations:
        example.com/owner: platform
```

Patches merge mappings and replace **entire lists**. To add a variable,
use `env`. A one-field `containers` patch can erase the image and other
settings. The renderer checks for lost top-level fields on the first
container in Deployments and CronJobs. Review the full diff.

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

Choose narrow Vault paths. The policy grants read access to **all
properties at each path and its descendants**, plus read and list access
to their metadata. Review shared paths before applying.

Set `VAULT_ADDR` and use a token with permission to manage the policy
and role. The CLI checks `VAULT_TOKEN`, `VAULT_TOKEN_FILE` and then
`~/.vault-token`, which `vault login` normally writes.

```sh
homelabctl vault --apply
homelabctl render
homelabctl check
```

`--apply` writes the policy and role, then reads back the role to check
bindings, policies and TTL. It leaves secret values alone. Rerun it
after changing paths or bindings.

After you push the manifests, External Secrets reads Vault through the
service's ServiceAccount and SecretStore. For `hello` it refreshes the
`hello-secrets` Kubernetes Secret hourly. The container reads the keys
as environment variables.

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

Without `ingress` the service has only an in-cluster address. Point a
domain you control at the ingress controller, then render, commit and
push the config and manifests.

```yaml
ingress:
  hosts:
    - hello.example.com
  public: true
```

Hosts default to LAN access. To expose just one, override `public` on
that host.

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
This example produces separate LAN and public Ingresses. Each public
controller replica limits this host to 10 requests per second per
client IP, with room for bursts.

With `ingress.path: /api`, nginx forwards `/api/pokemon` as `/pokemon`.
Paths must start with `/`. Only the root path can end with a slash.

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

Add `scaleToZero: {}` and an Ingress to stop idle pods after 900 seconds.
This example shortens the wait to two minutes and adds a startup page.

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
Requests sent straight to the Service bypass the interceptor and
can't wake idle pods. Scaling to zero requires a web service with
the root ingress path.

KEDA controls the Deployment's replica count. Set `replicas` in
`config.yaml` for the maximum. Leave `spec.replicas` out of Deployment
patches. The renderer also rejects patches or overrides of
`scale-to-zero.yaml` and `kustomization.yaml` while this feature is on.

If NetworkPolicies restrict ingress, allow the `keda` namespace on the
container port. A rule allowing only `ingress-nginx` blocks the
interceptor. The renderer checks only policies listed in `manifests`.

## Scheduled jobs

Use a CronJob for a program that exits when the work finishes.

```yaml
kind: cronjob
schedule: "0 3 * * *"
timeZone: America/New_York
```

This runs daily at 3 a.m. New York time. The renderer uses UTC when
`timeZone` is absent. It sets `concurrencyPolicy: Forbid` and a
600-second active deadline. CronJobs have no Service or health probes.
Remove any `ingress` or `scaleToZero` setting.

To convert a service, run `homelabctl render` and review `deploy/<name>/`.
Remove obsolete manifests such as `deployment.yaml` and `service.yaml`
before running `homelabctl check`.

## Adding a database

If you need a new database, follow the cluster's storage and backup
conventions. Write its manifest beside `config.yaml` and list it by
filename in the config.

```yaml
manifests:
  - db.yaml
```

Use a filename without a directory path. Each nonempty YAML document
needs `apiVersion` and `kind`. `render` copies the file to
`deploy/<name>/manifests/` and lists it in `kustomization.yaml`.
Commit the source file and generated copy. Argo CD applies it on sync.

The homelab prunes resources automatically. To
[protect a resource from pruning](https://argo-cd.readthedocs.io/en/stable/user-guide/sync-options/),
sync this annotation **before** removing the file from the resource list.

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

Upgrading `homelabctl` can change the output of `render` and `regen`.
To update the Dockerfile, Makefile or workflows, start with a clean
working tree and rerun `init` from the project directory.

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

An unknown path lists eligible files. In Go projects the list includes
`main.go` and `scaffold_test.go`, so save local edits first. It excludes
`config.yaml`, `openapi.yml`, `server.go`, `go.mod` and `go.sum`.

Check the rest of the diff too. Service projects refresh
`config.schema.json`. Go projects run `go get -u ./...` and `go mod tidy`.
Go services with a spec run `go generate ./...` before upgrading and
refresh the TypeScript lockfile after tidying. Node services run
`npm install --package-lock-only`.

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

Run `git status --short` and `git diff -- deploy/` before and after
`homelabctl render`. Save local edits first because rendering can
overwrite them. Push new and changed files with the config.

Before writing, `render` tries to compare the config with the live
Deployment. It can block a possible rename, missing environment variables
or a change to an existing custom ServiceAccount. Review the warning
before using `--force`. That flag bypasses blocking preflight findings.
If the cluster is unreachable, rendering continues without the live check.

### Argo CD skipped a manifest

Run `homelabctl check`. It compares `kustomization.yaml` with the files
on disk and checks for a top-level `images:` line. It flags invalid
YAML, `CHANGEME` and abbreviated image hashes in generated manifests.
If `kubectl` can list External Secrets resources, it also checks the API
version the renderer uses.

Add missing resources to `manifests` in `config.yaml` and render again.
Rendering replaces direct edits to `kustomization.yaml`. For files under
`manifests/`, `check` verifies only the paths. Kubernetes can still reject
the contents during sync.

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
