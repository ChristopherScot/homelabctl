# Build bin/app for the target platform before building this image.
# CI uses CGO_ENABLED=0 so the binary runs without a system C library.
# The local make build target writes a different file.
FROM gcr.io/distroless/static-debian12:nonroot

COPY --chown=65532:65532 bin/app /app/app

USER 65532:65532
EXPOSE {{ .Port }}
ENTRYPOINT ["/app/app"]
