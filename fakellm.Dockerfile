# The deterministic fake LLM and embeddings server (cmd/hsfakellm) for `docker compose --profile demo`.
# Built by GoReleaser (.goreleaser.yaml), like Dockerfile.
FROM gcr.io/distroless/static-debian13:nonroot@sha256:8ce6dd87e9823c5b48dcfb2c8604714ccb351ce59607327bcc4957448da279b5

ARG TARGETPLATFORM
COPY $TARGETPLATFORM/hsfakellm $TARGETPLATFORM/hshealth /usr/local/bin/

USER 10001:10001
EXPOSE 18080
HEALTHCHECK --interval=10s --timeout=5s --retries=3 \
    CMD ["/usr/local/bin/hshealth", "-post", "{\"model\":\"m\",\"input\":\"ping\"}", "http://127.0.0.1:18080/v1/embeddings"]
ENTRYPOINT ["/usr/local/bin/hsfakellm"]
CMD ["-host", "0.0.0.0", "-port", "18080", "-reflect"]
