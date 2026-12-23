# go-service

`go-service` is the default runtime. It generates an HTTP server
interface and clients for Go and TypeScript from `openapi.yml`.
For a small webhook, you can [write the routes by hand](#starting-without-a-spec).

```sh
homelabctl init myservice --runtime go-service
cd myservice
make test
go run .
```

In another terminal, try `curl http://localhost:3000/healthz`.
Set `PORT` to change the port. For automatic restarts during development,
install [wgo](https://github.com/bokwoon95/wgo) and run `wgo run .`.

The starter exposes Prometheus metrics at `/metrics`. It writes JSON logs
with the service name, team and build version. On `SIGTERM` or `SIGINT`,
`main.go` gives the HTTP server up to 20 seconds to shut down.

## Adding an endpoint

Add this operation under the existing `paths` key in `openapi.yml`.
Keep the starter's `Error` schema for the default response.

```yaml
  /things/{id}:
    get:
      operationId: getThing
      summary: Fetch one thing.
      parameters:
        - name: id
          in: path
          required: true
          schema: { type: string }
      responses:
        '200':
          description: The requested thing.
          content:
            application/json:
              schema:
                type: object
                required: [id, name]
                properties:
                  id: { type: string }
                  name: { type: string }
        default:
          description: Unexpected error.
          content:
            application/json:
              schema:
                $ref: '#/components/schemas/Error'
```

Set `info.version` to `0.2.0` for this change. Use a three-part version
without a leading `v`. Run the generator and build the service.

```sh
homelabctl regen
go build .
```

The compiler reports `service does not implement api.Handler (missing
method GetThing)`. The interface in `api/oas_server_gen.go` gives you the
signature. Add the method to `server.go`.

```go
func (service) GetThing(_ context.Context, p api.GetThingParams) (*api.GetThingOK, error) {
	return &api.GetThingOK{ID: p.ID, Name: "a thing"}, nil
}
```

```sh
make test
homelabctl check
go run .
```

In the other terminal, `curl http://localhost:3000/things/abc` should
return a JSON object with `id` set to `abc` and `name` set to `a thing`.
Commit the spec, handler and generated code together.

## Regeneration and CI

| Files | Where to make changes |
| --- | --- |
| `main.go` and `server.go` | Edit startup, shutdown, handlers and middleware here. |
| `generate.go` | Add your own `//go:generate` directives here. Regeneration runs them too. |
| `generate_clients.go`, generated files in `api/` and `clients/ts/` | Edit the spec and run `homelabctl regen`. The generator can replace these files. |
| `config.yaml` and `deploy/<name>/` | Edit the config, run `homelabctl render` and commit the output. |
| Dockerfile, Makefile and workflows | Edit them in your project. To adopt a new template, see [Refreshing project files](../../README.md#refreshing-project-files). |

`homelabctl regen --check` reports a missing enabled spec, mismatched
client versions and stale managed templates. It skips generation.
The [Go service workflow](../../internal/runtime/templates/go-service/workflow.yaml)
runs that check before `homelabctl regen` and `git diff --exit-code`.
Keep that order in older workflows. Otherwise regeneration can recreate
a missing spec as an untracked file that `git diff` misses.

The workflow also tests and builds the service, checks the manifests
and renders them again to detect changes to tracked files in `deploy/`.
CI compiles `bin/app` before building the container. For a local Linux
image, build the binary for the target architecture first.

```sh
CGO_ENABLED=0 GOOS=linux go build -o bin/app .
docker build .
```

## Starting without a spec

```sh
homelabctl init myservice --runtime go-service --no-spec
```

Register routes in `server.go`. The starter still includes `/healthz`,
`/metrics` and a deployment workflow. While `spec: false`,
`homelabctl regen` leaves the service alone.

To add a contract later, set `spec: true` in `config.yaml` and run
`make regen`. It creates a starter `openapi.yml` if missing and generates
the server interface and clients. Review the spec against your actual
routes, edit it and rerun `make regen`. Older projects may serve
`/health`. Check that your handler and probes agree on the path.

Your handlers and CI workflow stay in place. To use the generated router,
implement `api.Handler` and mount it in `handler()`. Add the generation
checks and client release steps to your workflows separately.

## Calling the service

The examples below use GitHub owner `Example` and the new `getThing`
operation. Replace the owner and repository with yours. Both clients send
the caller's name in `Client-Name` and the spec version in `Client-Version`.

### Go

For a root module released at `v0.2.0`, install the API package.

```sh
go get github.com/Example/myservice/api@v0.2.0
```

Import `context` and `github.com/Example/myservice/api` in your caller.

```go
func fetchThing(ctx context.Context, url string) (*api.GetThingOK, error) {
	c, err := api.New(url, "my-caller")
	if err != nil {
		return nil, err
	}
	return c.GetThing(ctx, api.GetThingParams{ID: "abc"})
}
```

`api.New` sets a five-second timeout per attempt and retries eligible
requests once. It skips retries when `Retry-After` exceeds 30 seconds.
Set a context deadline to bound the whole call. Use `WithTimeout` for
the timeout, `WithPolicy` for retries and `WithTransport` for a custom
transport. The generated README shows how to enable circuit breaking
with `WithBreaker`.

The lower-level `api.NewClient` omits those defaults. `make test` uses
grep to flag `api.NewClient(` in Go files, including comments. It skips
`_test.go` files and directories named `api`, and misses aliased imports.

### TypeScript

```sh
npm install @example/myservice-client@0.2.0
```

```ts
import { createClient, getThing } from '@example/myservice-client'

const client = createClient({
  baseUrl: 'http://localhost:3000',
  name: 'my-caller',
})
const result = await getThing({ client, path: { id: 'abc' } })
```

For a sibling service, you can [use the local client](node-service.md#calling-a-go-service-in-the-same-repo)
before publishing it.

## Releasing clients

### Go module tags

After a successful build on a push to `main`, CI reads `info.version`
with `yq` and creates the repository tag `v<version>` if missing.
Copy the [tag step](../../internal/runtime/templates/go-service/workflow.yaml)
into older workflows that use `grep` and `awk`. It handles quoted versions.

In a monorepo, the workflow still creates a repository tag. Go requires
a [directory prefix](https://go.dev/ref/mod#vcs-version) for a nested
module. For `services/myservice/go.mod`, tag the release commit separately
as `services/myservice/v0.2.0`. A sibling may have already used `v0.2.0`
for a different commit. Check that the module tag points to this
service's release commit. Consumers can then run
`go get github.com/Example/tools/services/myservice/api@v0.2.0`.

### npm packages

The package is public. Sign in to npm with an account that can publish
under the generated scope. For the first release, run this from the service
directory. `npm ci` installs the compiler that the `prepack` script needs.

```sh
(cd clients/ts && npm ci && npm publish)
```

Keep `clients/ts/node_modules/` out of your commit.
Configure [trusted publishing](https://docs.npmjs.com/cli/v11/commands/npm-trust/)
for that package. Use npm 11.15 or later for `--allow-publish`. Keep the
scope lowercase and match the spelling of the GitHub owner and repository.
For a monorepo, replace `Example/myservice` with the parent repository.

```sh
npm trust github @example/myservice-client \
  --file publish.yaml --repo Example/myservice --allow-publish
```

For later versions, run the repository's
[`publish.yaml`](../../internal/runtime/templates/go-service/publish.yaml)
workflow manually on the release tag after the build passes. In a
monorepo, choose the service's module tag. For example, from the
repository run

```sh
gh workflow run publish.yaml --ref services/myservice/v0.2.0
```

The workflow listens for `v*` tag pushes too. The build uses `GITHUB_TOKEN` to push the tag, and
[GitHub skips push workflows triggered by that token](https://docs.github.com/en/actions/how-tos/write-workflows/choose-when-workflows-run/trigger-a-workflow).

Each run checks all generated TypeScript client packages in the repository.
It skips versions it finds on npm and attempts to publish the others.
Check the log for your package and version.

## Deploying

Follow the [service quickstart](../../README.md#quickstart-your-first-service).
Run `homelabctl register` after pushing the service and again when the
registration data changes. Review and merge the GitOps pull request.
