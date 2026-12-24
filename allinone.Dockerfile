# The server, an embedded Postgres (pg0) and upstream's web UI in one image, for a first start with one command.
# Built by GoReleaser (.goreleaser.yaml), like Dockerfile.

# The UI must be of the Hindsight version the server answers as (internal/version).
FROM ghcr.io/vectorize-io/hindsight-control-plane:1.4.1@sha256:2916acd0ef1c4a66c5f90e7ea76427a004970a68c74f5f6cf1806b36141f3d06 AS ui
# The UI serves its images unscaled; sharp, the image scaler, is 36 MB of LGPL libraries.
RUN rm -r /app/control-plane/node_modules/@img /app/control-plane/node_modules/sharp

FROM node:26.15.1-trixie-slim@sha256:a74d637856659a6f5bb7e8e815a0c9c0be1901711ae0d0279c1e8a53e8d0c27e AS node

FROM scratch AS pg0-amd64
ADD --chmod=755 --checksum=sha256:bdcad70fc450c1c09157fa019a7f0a80279dc17c0a4ef2423b30108865e202d8 \
    https://github.com/vectorize-io/pg0/releases/download/v0.18.1/pg0-linux-x86_64-gnu /pg0

FROM scratch AS pg0-arm64
ADD --chmod=755 --checksum=sha256:2feddcd4f38860af1729c9aeaf9acf67e794c91e9d32712e60366dc90a320b18 \
    https://github.com/vectorize-io/pg0/releases/download/v0.18.1/pg0-linux-aarch64-gnu /pg0

FROM pg0-${TARGETARCH} AS pg0

# glibc like upstream's image: the volume holds the Postgres programs too, so either image can run the other's.
FROM debian:trixie-slim@sha256:faa19aad47c2bab02ff384beff2e98af8a452d6a089015a639b502e123d48979

# procps: pg0 finds its postmaster with ps.
# The user, UID and data path are those of upstream's image, so that a volume can move between the two.
RUN apt-get update \
    && apt-get install -y --no-install-recommends ca-certificates procps \
    && rm -rf /var/lib/apt/lists/* \
    && useradd --create-home --uid 1000 hindsight \
    && install -d -o hindsight -g hindsight /home/hindsight/.pg0 \
    && chmod 755 /home/hindsight

COPY --from=node /usr/local/bin/node /usr/local/bin/
COPY --from=node /usr/local/LICENSE /usr/share/doc/node/LICENSE
COPY --from=pg0 /pg0 /usr/local/bin/
COPY --from=ui /app/control-plane /app/control-plane
COPY LICENSE NOTICE.md /usr/share/doc/hindsight-go-port/
COPY scripts/allinone/start.sh /usr/local/bin/start-all

ARG TARGETPLATFORM
COPY $TARGETPLATFORM/hindsight-api $TARGETPLATFORM/hindsight-admin $TARGETPLATFORM/hshealth /usr/local/bin/

# pg0 turns fsync off; fsync=on keeps the memories through a crash of the host.
# The embeddings and reranker models are downloaded to the volume on the first start.
# The drain time lets a stop finish within the 10 s of `docker stop`.
ENV HINDSIGHT_API_DATABASE_URL=pg0?fsync=on \
    HF_HOME=/home/hindsight/.pg0/huggingface \
    HINDSIGHT_API_WORKER_ID=hindsight \
    HINDSIGHT_API_WORKER_SHUTDOWN_DRAIN_SECONDS=3 \
    NODE_ENV=production

USER hindsight
EXPOSE 8888 9999
HEALTHCHECK --interval=30s --timeout=10s --start-period=300s --start-interval=2s --retries=3 \
    CMD hshealth && hshealth "http://127.0.0.1:${HINDSIGHT_CP_PORT:-9999}/api/health"
CMD ["start-all"]
