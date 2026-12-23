# Build bin/app for the target platform with CGO_ENABLED=0 first. The image
# has no system C library. Local make build writes a different file.
FROM gcr.io/distroless/static-debian12:nonroot

COPY --chown=65532:65532 bin/app /app/app

USER 65532:65532
EXPOSE {{ .Port }}
ENTRYPOINT ["/app/app"]
