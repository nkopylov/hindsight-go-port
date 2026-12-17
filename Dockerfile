# Built by GoReleaser (.goreleaser.yaml): the binaries are already in the build context under
# $TARGETPLATFORM/. To build the image from source, run `goreleaser release --snapshot --clean`.
# distroless/static: CA certificates, tzdata and /etc/passwd only; no shell, no package manager.
FROM gcr.io/distroless/static-debian13:nonroot@sha256:8ce6dd87e9823c5b48dcfb2c8604714ccb351ce59607327bcc4957448da279b5

LABEL io.modelcontextprotocol.server.name="io.github.nkopylov/hindsight-go-port"

ARG TARGETPLATFORM
COPY $TARGETPLATFORM/hindsight-api $TARGETPLATFORM/hindsight-admin $TARGETPLATFORM/hshealth /usr/local/bin/

# The UID and GID of the 0.1.0 image, so files it was given stay readable.
USER 10001:10001
EXPOSE 8888
HEALTHCHECK --interval=30s --timeout=5s --start-period=30s --retries=3 CMD ["/usr/local/bin/hshealth"]
ENTRYPOINT ["/usr/local/bin/hindsight-api"]
