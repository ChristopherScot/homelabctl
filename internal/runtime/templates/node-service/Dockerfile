# Build with npm and TypeScript, then copy the bundle into a distroless
# Node.js image. Both stages use floating tags. Pin their digests to
# control when base images change.
FROM node:24-alpine AS build

WORKDIR /repo

# Build from the repository root so the context includes sibling
# clients linked via file:../<api>/clients/ts.
COPY . .

WORKDIR /repo{{ if ne .ServiceDir "." }}/{{ .ServiceDir }}{{ end }}

# Build local packages before npm links them. Their entry points can
# refer to files under dist/.
RUN sh scripts/build-clients.sh

# The build stage needs the dev dependencies for Vite and TypeScript.
RUN npm ci

# Vite bundles dependencies into server.js so the runtime image can
# omit node_modules and its symlinks to sibling packages.
RUN npm run build

FROM gcr.io/distroless/nodejs24-debian12:nonroot

# CI passes the commit SHA as VERSION for the server logs.
ARG VERSION=dev
ENV VERSION=$VERSION

WORKDIR /app
COPY --from=build --chown=65532:65532 /repo/{{ .ServiceDir }}/dist/server.js ./

USER 65532:65532
EXPOSE {{ .Port }}
# The distroless entrypoint runs Node.js.
CMD ["server.js"]
