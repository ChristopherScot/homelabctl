# node-service

Write routes in TypeScript with [Fastify](https://fastify.dev/).
Install Node.js 24 or later and npm. The generated `package.json`
requires that version and `.npmrc` enables `engine-strict`, so
an older runtime can fail during `npm install`. CI uses Node.js 24.

```sh
homelabctl init myservice --runtime node-service
cd myservice
npm install
npm start
```

Try `curl http://localhost:3000/healthz` in another terminal.
The starter also serves the service name at `/` and Prometheus metrics
at `/metrics`. It logs the service name, team and build version as JSON.
On `SIGTERM` or `SIGINT` it closes the Fastify server.

## Development commands

| Command | What runs |
| --- | --- |
| `npm start` | `node server.ts` with type stripping |
| `npm run dev:fast` | The same source with Node's file watcher |
| `npm run dev` | A Vite build watcher and a Node watcher for `dist/server.js` |
| `npm run typecheck` | TypeScript checks without emitting files |
| `npm test` | The Node test runner against the TypeScript source |
| `make test` | Dependency setup, type checks and tests |
| `make build` | Dependency setup and a Vite production build |
| `make run-dist` | A build, then a copy of `dist/server.js` running in a temporary directory |

Node can start the service with a type error. Use `npm run typecheck`
to catch those errors. Keep the `.ts` extension on local imports.
The generated `tsconfig.json` also checks that the syntax can run
with type stripping.

## Adding a route

Put the route beside the existing `app.get` calls in `server.ts`.
Give Fastify the shape of the path parameters to type `request.params`.

```ts
app.get<{ Params: { id: string } }>('/things/:id', async (request, reply) => {
  const { id } = request.params
  return reply.send({ id, name: 'a thing' })
})
```

Add a test in `server.test.ts`. The file already imports `app`, `test`
and `assert`. It closes the app after the suite. `app.inject` exercises
the route without opening a port.

```ts
test('returns a thing', async () => {
  const res = await app.inject({ method: 'GET', url: '/things/abc' })
  assert.equal(res.statusCode, 200)
  assert.deepEqual(res.json(), { id: 'abc', name: 'a thing' })
})
```

Run `make test`. With a spec enabled, document the route in `openapi.yml`
too. The starter describes the initial Fastify routes. You maintain the
contract by hand. This runtime doesn't generate clients or check that
the routes match the contract.

Use `--no-spec` to start without the file. To add it later, set
`spec: true` in `config.yaml` and run `make regen`. It creates a
missing starter spec and refreshes `package-lock.json`, keeping
`server.ts` and an existing spec intact. With `spec: false` it skips
both steps. `homelabctl regen --check` checks that an enabled spec
exists and declares a version without running npm.

## The production bundle

The [test job](../../internal/runtime/templates/node-service/steps.yaml)
runs `npm ci` and `make test`, then builds `dist/server.js`. CI starts
that bundle on port 8099 and requests `/healthz`. The full route tests
import the source. To exercise other routes against the production
bundle locally, use `make run-dist`.

The [Dockerfile](../../internal/runtime/templates/node-service/Dockerfile)
builds from the repository root. The final image contains the bundle
without the checkout or `node_modules`. If a file loads in development
but fails in the image, check what Vite included in `dist/server.js`.

Install dependencies with `npm install <package>` and commit both
`package.json` and `package-lock.json`. The Docker build and CI use
`npm ci`, which expects them to agree.

## Calling a Go service in the same repo

A [Go service](go-service.md) with a spec generates a TypeScript client.
For sibling directories `services/web` and `services/hello` under GitHub
owner `Example`, add this entry to the existing `dependencies` in
`services/web/package.json`. Use the package name in the client's
`package.json`.

```json
{
  "@example/hello-client": "file:../hello/clients/ts"
}
```

From `services/web`, run `make deps`. Commit both services' lockfiles
and the generated client sources. The default npm setup links the local
package into the consumer's `node_modules`. You can change the API and
its caller in the same commit without publishing a package.

`scripts/build-clients.sh` looks for `file:` entries in `dependencies`
and `devDependencies`. Each directory needs a `package.json`. For each
package with a build script, it runs `npm ci` and `npm run build` there.
The client needs its own lockfile for this step. Both `make deps` and
the Docker build run the script. They skip packages without a build
script. The generated client bundles its fetch code. Declare any runtime
dependencies in the package that imports them. For generated clients,
add them to [homelabctl's package template](../../internal/runtime/templates/go-service/clients_ts_package.json.tmpl).
`homelabctl regen` replaces the client's `package.json`.

After running `homelabctl regen` in the Go service, run `make client`
in `services/web`. The service imports the compiled files in `dist/`,
which regen doesn't rebuild. Both `npm run dev` and `npm run dev:fast`
pick up changes to the rebuilt client.

If a watcher keeps serving the old client, remove
`resolve.preserveSymlinks: true` from older Vite configs and
`--preserve-symlinks` from Node scripts. Those settings point the
watchers at the link in `node_modules` instead of the client directory.
Check any separate browser build too. Regen leaves Vite configs and
Node scripts alone.

Add `services/hello/**` to both the `push` and `pull_request` path filters
in `.github/workflows/web.yaml`. Otherwise an API-only change can skip
the consumer's type checks. Vite can build a bundle even when a renamed
field breaks those checks.

### Updating an older service

If your project predates `scripts/build-clients.sh`, refresh the script,
Dockerfile and Makefile together from the service directory. Replace
`web` with your service name.

```sh
homelabctl init web --runtime node-service --overwrite Dockerfile,Makefile,scripts/build-clients.sh
make test
make build
```

Review the proposed changes before confirming. Refreshing just the
Dockerfile can leave a reference to a missing script. `homelabctl regen`
doesn't replace any of these files. See
[Refreshing project files](../../README.md#refreshing-project-files)
for the other effects of `init`.

## Deploying

Edit `config.yaml` and run `homelabctl render`. Commit the config
and files in `deploy/<name>/` together. CI checks the manifests and
runs a fresh render to detect changes to tracked files in `deploy/`.
Follow the [service quickstart](../../README.md#quickstart-your-first-service)
to publish the image and register the service with Argo CD.
