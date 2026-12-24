# go-service

The default runtime generates an HTTP server interface and clients for
Go and TypeScript from `openapi.yml`. For a small webhook, you can
[write the routes by hand](#starting-without-a-spec).

```sh
homelabctl init myservice --runtime go-service
cd myservice
make test
go run .
```

Run `curl http://localhost:3000/healthz` in a second terminal. Set `PORT`
to change the port. For restarts on save, install
[wgo](https://github.com/bokwoon95/wgo) and run `wgo run .`.

The starter serves Prometheus metrics at `/metrics`. JSON logs include
the service name, team and build version. On `SIGTERM` or `SIGINT`,
`main.go` gives the HTTP server 20 seconds to shut down.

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

Set `info.version` to `0.2.0`. Use three numbers without a leading `v`,
then regenerate and build.

```sh
homelabctl regen
go build .
```

Expect `service does not implement api.Handler (missing method GetThing)`.
Copy the signature from `api/oas_server_gen.go` into `server.go` and
implement the method.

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

Run `curl http://localhost:3000/things/abc` in the other terminal.
Expect `{"id":"abc","name":"a thing"}`. Commit the spec, handler and
generated code together.

## Regeneration and CI

| Files | Where to make changes |
| --- | --- |
| `main.go` and `server.go` | Edit startup, shutdown, handlers and middleware here. |
| `generate.go` | Add your own `//go:generate` directives here. Regeneration runs them too. |
| `generate_clients.go`, generated files in `api/` and `clients/ts/` | Edit the spec and run `homelabctl regen`. The generator can replace these files. |
| `config.yaml` and `deploy/<name>/` | Edit the config, run `homelabctl render` and commit the output. |
| Dockerfile, Makefile and workflows | Edit them in your project. To adopt a new template, see [Refreshing project files](../../README.md#refreshing-project-files). |

The [Go service workflow](../../internal/runtime/templates/go-service/workflow.yaml)
runs `homelabctl regen --check` before `homelabctl regen` and
`git diff --exit-code`. Keep that order. The first command catches a
missing spec, mismatched client versions and stale templates. Running
the generator first could recreate a missing spec as an untracked
file that `git diff` ignores.

CI also tests and builds the service, checks the manifests and renders
them again to catch changes under `deploy/`. For a local image, compile
`bin/app` for the target architecture before building the container.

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
`make regen`. It creates a missing `openapi.yml` and generates the server
interface and clients. Edit the spec to match your routes and regenerate.
Check the probe paths too. Older projects may serve `/health`.

Regen leaves your handlers and CI workflow alone. To switch routers,
implement `api.Handler` and mount it in `handler()`. Add generation
checks and client release steps to CI separately.

## Calling the service

Replace `Example/myservice` with your owner and repository. Both clients
send the caller's name in `Client-Name` and the spec version in
`Client-Version`.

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

`api.New` allows five seconds per attempt and retries eligible requests
once unless `Retry-After` exceeds 30 seconds. Set a context deadline to
bound the whole call. Use `WithTimeout` for the per-attempt limit,
`WithPolicy` for retries and `WithTransport` for a custom transport.
The generated README shows how to enable `WithBreaker`.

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

After a successful build on a push to `main`, CI reads `info.version`
with `yq`, tags the commit and publishes the npm client from that tag.
CI skips a version that is already tagged and on npm.

### Go module tags

A service in its own repository gets the tag `v0.2.0`. In a monorepo,
Go requires a [directory prefix](https://go.dev/ref/mod#vcs-version), so
the tag is `services/myservice/v0.2.0` and each service releases on its
own. Consumers can then run
`go get github.com/Example/tools/services/myservice/api@v0.2.0`.

### npm packages

The package is public. Sign in to npm with an account that can publish
under the generated scope. Before the first push to `main`, run this from the
service directory. CI can't publish a package that doesn't exist yet.
`npm ci` installs the compiler that the `prepack` script needs.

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

For later versions, the `tag` job starts
[`publish.yaml`](../../internal/runtime/templates/go-service/publish.yaml)
on the release tag and waits for it. If publishing fails, the `tag` job
fails too. Fix the cause and re-run the job, or run the workflow yourself.

```sh
gh workflow run publish.yaml --ref services/myservice/v0.2.0
```

The tag selects one client. The workflow fails on a branch, or on a tag
that doesn't match the client's version. Prereleases get the npm tag `next`.

### Updating an existing repository

`regen` leaves workflows alone. Copy the
[`tag` job](../../internal/runtime/templates/go-service/workflow.yaml) and
`publish.yaml` together. If only the `tag` job is new, GitHub rejects its
request to an older `publish.yaml`, which would publish every client in the
repository.

In a monorepo, the first push with the new job releases the current
`info.version` if its prefixed tag is missing. An unprefixed `v<version>`
tag doesn't prevent that. To release a new version instead, bump it in the
same pull request.

## Deploying

Follow the [service quickstart](../../README.md#quickstart-your-first-service).
Run `homelabctl register` after pushing the service and again when the
registration data changes. Review and merge the GitOps pull request.
