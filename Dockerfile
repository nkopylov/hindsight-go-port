# Built by GoReleaser (.goreleaser.yaml): the binaries are already in the build context under
# $TARGETPLATFORM/. To build the image from source, run `goreleaser release --snapshot --clean`.
FROM alpine:3.25

LABEL io.modelcontextprotocol.server.name="io.github.nkopylov/hindsight-go-port"

RUN apk add --no-cache ca-certificates tzdata \
    && adduser -D -H -u 10001 hindsight

ARG TARGETPLATFORM
COPY $TARGETPLATFORM/hindsight-api $TARGETPLATFORM/hindsight-admin $TARGETPLATFORM/hsfakellm /usr/local/bin/

USER 10001
EXPOSE 8888
ENTRYPOINT ["/usr/local/bin/hindsight-api"]
