#!/bin/sh
# Build local file: dependencies before the service uses them. The
# generated TypeScript client exports files from dist/ and needs its
# own dev dependencies to compile. Both make deps and Docker invoke this
# script with sh because init writes it without an executable bit.
#
# Use declared dependencies instead of scanning ../*/clients/ts. In a
# single-service repo, that glob could run npm in unrelated checkouts.
set -eu

# Resolve file: paths relative to the service package.
cd "$(dirname "$0")/.."

# Read dependencies and devDependencies as JSON. Emit one path per
# line, so paths containing newlines are unsupported.
clients=$(node -e '
  const pkg = require("./package.json");
  const deps = { ...pkg.dependencies, ...pkg.devDependencies };
  for (const spec of Object.values(deps)) {
    if (typeof spec === "string" && spec.startsWith("file:")) {
      console.log(spec.slice(5));
    }
  }
')

[ -n "$clients" ] || exit 0

# Split on newlines to preserve spaces in paths. Restore IFS before
# adding commands that depend on the default word splitting.
IFS='
'
for c in $clients; do
  # Report the declared path if a local package is missing.
  if [ ! -f "$c/package.json" ]; then
    echo "build-clients: $c is declared as a file: dependency but has no package.json" >&2
    exit 1
  fi
  # npm can link a local package that needs no build step.
  if ! node -e 'process.exit(require(require("path").resolve(process.argv[1], "package.json")).scripts?.build ? 0 : 1)' "$c"; then
    continue
  fi
  # Use the local package's own lockfile and leave it unchanged.
  ( cd "$c" && npm ci --no-audit --no-fund && npm run build )
done
