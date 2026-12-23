# node-service

Write routes in TypeScript with [Fastify](https://fastify.dev/).
Use Node.js 24 or later and npm. CI runs 24. The generated `.npmrc`
enables `engine-strict`, so `npm install` can fail on older versions.

```sh
homelabctl init myservice --runtime node-service
cd myservice
npm install
npm start
```

In another terminal, run `curl http://localhost:3000/healthz`.
The starter serves its name at `/` and Prometheus metrics at `/metrics`.
JSON logs include the service name, team and build version. Fastify
shuts down on `SIGTERM` or `SIGINT`.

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

Node strips types and can run code with type errors. Keep the `.ts`
extension on local imports. Run `npm run typecheck` to catch errors
and syntax that type stripping can't handle.

## Adding a route

In `server.ts`, add a route beside the other `app.get` calls. The
`Params` type gives `request.params.id` its string type.

```ts
app.get<{ Params: { id: string } }>('/things/:id', async (request, reply) => {
  const { id } = request.params
  return reply.send({ id, name: 'a thing' })
})
```

In `server.test.ts`, use `app.inject` to test the route without opening
a port. The file imports `app`, `test` and `assert` and closes the app
after the suite.

```ts
test('returns a thing', async () => {
  const res = await app.inject({ method: 'GET', url: '/things/abc' })
  assert.equal(res.statusCode, 200)
  assert.deepEqual(res.json(), { id: 'abc', name: 'a thing' })
})
```

Run `make test`. If you use a spec, keep `openapi.yml` in sync by hand.
This runtime doesn't generate clients or check routes against the spec.

Use `--no-spec` to skip the spec. To add one later, set `spec: true`
in `config.yaml` and run `make regen`. It creates a missing spec and
refreshes `package-lock.json`, leaving `server.ts` and any existing spec
intact. With `spec: false` it skips both steps. `homelabctl regen --check`
checks for a versioned spec without running npm.

## The production bundle

The [test job](../../internal/runtime/templates/node-service/steps.yaml)
runs `npm ci` and `make test` against the source. It then builds
`dist/server.js`, starts it on port 8099 and requests `/healthz`.
Use `make run-dist` to try other routes against the bundle locally.

The [Dockerfile](../../internal/runtime/templates/node-service/Dockerfile)
builds from the repository root. The image ships the bundle without
`node_modules`. For an import that fails only in the image, check
what Vite included in `dist/server.js`.

After `npm install <package>`, commit both `package.json` and
`package-lock.json`. Docker and CI use `npm ci`, which requires them to agree.

## Calling a Go service in the same repo

A [Go service](go-service.md) with a spec generates a TypeScript client.
To call `services/hello` from `services/web`, add the client to
`dependencies` in `services/web/package.json`. Copy its package name
from `services/hello/clients/ts/package.json`. For GitHub owner `Example`
the entry looks like this.

```json
{
  "@example/hello-client": "file:../hello/clients/ts"
}
```

Run `make deps` in `services/web`. npm links the local package into
`node_modules` so you can change the API and its caller in one commit.
Commit both lockfiles and the generated client sources.

Both `make deps` and Docker run `scripts/build-clients.sh`. It finds
`file:` entries in `dependencies` and `devDependencies`. Each directory
needs a `package.json`. For packages with a build script, it runs
`npm ci` and `npm run build` in that directory using the package's own
lockfile.

The generated client bundles its fetch code. Declare runtime dependencies
in the package that imports them. For generated clients, edit
[homelabctl's package template](../../internal/runtime/templates/go-service/clients_ts_package.json.tmpl)
because `homelabctl regen` replaces the client's `package.json`.

After `homelabctl regen` in the Go service, run `make client` in
`services/web`. Both `npm run dev` and `npm run dev:fast` watch the
compiled files in `dist/`. Regeneration alone leaves those files stale.

If a watcher still serves old code, remove `resolve.preserveSymlinks: true`
from older Vite configs and `--preserve-symlinks` from Node scripts.
Those settings point watchers at the link in `node_modules`. Check
separate browser builds too. Regen leaves these settings alone.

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
