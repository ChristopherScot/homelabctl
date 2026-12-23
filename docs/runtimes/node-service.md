# node-service

A web service written in TypeScript, running on
[Fastify](https://fastify.dev/).

```sh
homelabctl init myservice --runtime node-service
```

Pick this over `go-service` when you or your team would rather write
TypeScript, or when the service needs a library that exists in the npm
ecosystem and not in Go.

## What you get

```
myservice/
  server.ts          your routes — this is where you work
  server.test.ts     tests
  openapi.yml        starter contract, unless you use --no-spec
  package.json       dependencies and scripts
  tsconfig.json      TypeScript settings
  vite.config.ts     how the production bundle is built
  config.yaml        how this service is deployed
  deploy/            Kubernetes manifests, generated
  Dockerfile         how the container is built
```

Already working, with no setup from you:

- **A health check** at `/healthz`, which Kubernetes uses to tell whether
  your service is alive.
- **Metrics** at `/metrics`, scraped automatically and visible in Grafana.
- **Structured logs** carrying the service name, team and version, in the
  same shape a `go-service` emits — so one Loki query finds either.
- **Graceful shutdown**.
- **A container build and deploy pipeline**, already wired up.

Three routes are scaffolded: `/healthz`, `/metrics`, and `/` which returns
the service name.

## Working on it

```sh
cd myservice
npm install
npm start
```

Then in another terminal:

```sh
curl localhost:3000/healthz
```

| command | what it does |
|---|---|
| `npm start` | run the service |
| `npm run dev` | run it, rebuilding and restarting on every save |
| `npm run dev:fast` | restart on save without rebuilding — quicker, less like production |
| `npm test` | run the tests |
| `npm run typecheck` | check types without running |

### TypeScript with no build step

`npm start` runs `node server.ts` directly. Node strips the types as it
loads the file, so there is no compile step and no `dist/` directory while
you are working.

**Stripping is not checking.** Node ignores your types rather than
verifying them, so a type error will not stop the service from starting.
`npm run typecheck` is what actually checks them, and CI runs it before
the tests.

Stripping works on a Node older than the one the tooling table asks
for, so it is not what sets the floor. The scaffold's `package.json`
declares `"node": ">=24"` with `engine-strict=true`, and every workflow
it generates runs 24 - so below 24 the failure is `npm install`, not
`node server.ts`. That is why the main guide asks for **Node 24 or
newer**.

## Adding a route

Open `server.ts` and add it:

```ts
app.get('/things/:id', async (request, reply) => {
  const { id } = request.params as { id: string }
  return reply.send({ id, name: 'a thing' })
})
```

Fastify infers the types of `request` and `reply` from the route, so you
rarely need to annotate them.

Then add a test in `server.test.ts`:

```ts
test('returns a thing', async () => {
  const res = await app.inject({ method: 'GET', url: '/things/abc' })
  assert.equal(res.statusCode, 200)
})
```

`app.inject()` calls your routes directly without opening a port, so the
tests are fast and need no cleanup.

## Which files are yours

| file | yours to edit? |
|---|---|
| `server.ts` | **yes** — this is where your code goes |
| `server.test.ts` | **yes** |
| `openapi.yml` | **yes** — document changes to your routes here |
| `package.json` | **yes** — add dependencies here |
| `config.yaml` | **yes** — how it deploys |
| `tsconfig.json`, `vite.config.ts` | yours, but rarely need changing |
| `Dockerfile`, CI, `.gitignore` | yours after the first generation |
| `deploy/` | **no** — `homelabctl render` rewrites it |

Start with `--no-spec` to skip the contract. To add one later, set
`spec: true` in `config.yaml` and run `make regen`. It creates a starter
`openapi.yml` if missing and refreshes `package-lock.json`. The starter
describes the original Fastify routes. Update it by hand when your
routes change. Regen preserves both the existing spec and `server.ts`.

With `spec: false`, regen leaves the service alone. Use
`homelabctl regen --check` to report a missing enabled spec without
creating files or running npm.

## What ships is not quite what you run

Worth knowing, because it occasionally explains a surprise.

Locally, `node server.ts` runs your source. The container runs a bundled
version built by Vite instead — one file, with the dependencies inlined,
so the image needs no `node_modules`.

CI runs the tests against the **bundle**, not just against your source, so
a difference between the two shows up in CI rather than in the cluster.
If something works locally and fails in the container, this is the first
thing to suspect.

## Adding dependencies

Normally:

```sh
npm install some-package
```

Commit both `package.json` and `package-lock.json`. The container build
uses the lockfile, so a dependency that is not in it will not be
installed.

## No generated client

Unlike a spec-first `go-service`, a `node-service` does not publish a
client library for other services to import. Callers write their own HTTP
requests.

If you want other services to have a generated client, use `go-service`
instead.

## Calling a go-service in the same repo

A spec-first `go-service` generates a TypeScript client into
`clients/ts/`, and a node-service in the same repo can use it. Point at
the directory rather than at npm:

```json
"dependencies": {
  "@you/thatservice-client": "file:../thatservice/clients/ts"
}
```

`file:` is npm's version of Go's `replace` directive. It symlinks the
client into `node_modules`, so `homelabctl regen` on the API reaches this
service on the next build - which means changing an API and the thing
that calls it is one commit, not a publish between two.

Depending on the published package instead works, but you cannot test a
spec change until it is released, and the pinned range drifts behind the
spec without anything failing.

The client has no runtime dependencies of its own - the generator
vendors its fetch layer into the package - and nothing else needs
configuring. Node and vite resolve the client's imports from its own
directory, not from this service's `node_modules`. So if the generator
ever gives the client a dependency, the client's own `package.json`
declares it - regen writes that file, so it is not one to edit by
hand - and `scripts/build-clients.sh` installs it there with `npm ci`.
Declaring it in this service would not help: it would not be found.

That covers the generated client. `scripts/build-clients.sh` builds and
installs only the `file:` packages that have a `build` script; a linked
package without one, such as a shared utils package, gets nothing from
it.

The Dockerfile already supports it: the build context is the REPOSITORY
root, so the sibling directory is visible, and vite inlines the client
into the bundle, so no symlink reaches the running image. The client is
built by `scripts/build-clients.sh`, which the Dockerfile and
`make deps` both run.

A service scaffolded before that script existed has to pull in all
three files together:

```sh
homelabctl init <name> --overwrite Dockerfile,Makefile,scripts/build-clients.sh
```

`--overwrite Dockerfile` on its own rewrites the Dockerfile to run a
script the service does not have, and the next image build stops with
`sh: can't open 'scripts/build-clients.sh'`. `homelabctl regen` does
not cover these files - a node-service renders none of them from the
spec - so `--overwrite` is the only way they arrive.

Two more things worth knowing. The consumer's workflow needs the API
service in both its `push` and `pull_request` `paths:` filters, or a
spec change skips the job that would have caught it - and `vite build`
does not typecheck, so the typecheck that `make test` runs is the
only thing that catches a renamed field.

`homelabctl regen` on the API rewrites the client's TypeScript but not
its `dist/`, which is what this service imports, so run `make client`
here after a regen. A running `npm run dev` or `npm run dev:fast`
restarts on the rebuilt client.

An older scaffold's `vite.config.ts` may still set
`resolve.preserveSymlinks: true` - init writes that file once, and
regen never rewrites it. Delete the `resolve` block. It makes vite
resolve the client through `node_modules`, which vite's watcher
ignores, so `npm run dev` keeps running the old client after
`make client`. This page used to recommend more of the same, which a
service may have added by hand: `preserveSymlinks` in any other vite
config, and `--preserve-symlinks` on `node` scripts such as `start` and
`dev:fast`. Remove those too - with the flag, `node --watch` does not
restart on the rebuilt client either.

## Deploying

Covered in the [main guide](../../README.md#quickstart-your-first-service).
In short: push, then once ever run

```sh
homelabctl register
```

and merge the PR it opens. Every push after that deploys itself.
