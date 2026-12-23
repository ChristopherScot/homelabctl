#!/bin/sh
# Build only declared file: dependencies. A ../*/clients/ts glob can run npm
# in unrelated checkouts.
set -eu

cd "$(dirname "$0")/.."

# One path per line excludes filenames with embedded newlines.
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

# Split only on newlines to preserve spaces in paths.
IFS='
'
for c in $clients; do
  if [ ! -f "$c/package.json" ]; then
    echo "build-clients: $c is declared as a file: dependency but has no package.json" >&2
    exit 1
  fi
  if ! node -e 'process.exit(require(require("path").resolve(process.argv[1], "package.json")).scripts?.build ? 0 : 1)' "$c"; then
    continue
  fi
  ( cd "$c" && npm ci --no-audit --no-fund && npm run build )
done
