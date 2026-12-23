# Pin both base images by digest to control upgrades.
FROM node:24-alpine AS build

WORKDIR /repo

# Build from the repository root to include sibling file: dependencies.
COPY . .

WORKDIR /repo{{ if ne .ServiceDir "." }}/{{ .ServiceDir }}{{ end }}

# Local packages can export files that exist only after a build.
RUN sh scripts/build-clients.sh

RUN npm ci

# The runtime image ships only the bundle, without node_modules or symlinks.
RUN npm run build

FROM gcr.io/distroless/nodejs24-debian12:nonroot

ARG VERSION=dev
ENV VERSION=$VERSION

WORKDIR /app
COPY --from=build --chown=65532:65532 /repo/{{ .ServiceDir }}/dist/server.js ./

USER 65532:65532
EXPOSE {{ .Port }}
CMD ["server.js"]
