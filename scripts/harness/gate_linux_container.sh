#!/usr/bin/env bash
# Inside an ubuntu:24.04 linux/arm64 container (called by phase0-gate-linux.sh): Go, uv, faketime from the
# network, a Linux .venv-ref from setup-ref.sh, then phase0-gate.sh --gates "$GATES" as an unprivileged user.
# Mounts: /src (clean clone, read-only), /h2 (H2 startup fixtures), /out (results).
set -euo pipefail
export DEBIAN_FRONTEND=noninteractive
apt-get update -qq >/dev/null
apt-get install -y -qq git curl ca-certificates build-essential faketime locales xz-utils python3 >/dev/null
sed -i 's/^# *en_US.UTF-8/en_US.UTF-8/' /etc/locale.gen && locale-gen >/dev/null
useradd -m -s /bin/bash hs
curl -fsSL "https://go.dev/dl/go${GO_VERSION}.linux-arm64.tar.gz" | tar -xz -C /usr/local
chown hs /out
runuser -u hs -- env GATES="$GATES" JOBS="$JOBS" UV_VERSION="$UV_VERSION" HOME=/home/hs bash -s <<'INNER'
set -euo pipefail
export PATH=/usr/local/go/bin:$HOME/.local/bin:$PATH GOTOOLCHAIN=local
curl -LsSf "https://astral.sh/uv/$UV_VERSION/install.sh" | sh >/dev/null 2>&1
git config --global --add safe.directory "*"
git clone -q /src ~/work
cd ~/work
git submodule init -q
git config submodule.reference.url /src/reference
git -c protocol.file.allow=always submodule update -q reference
mkdir -p runs/pilot && cp -R /h2 runs/pilot/h2-fixtures
scripts/harness/setup-ref.sh >/out/setup-ref.log 2>&1
rc=0
scripts/harness/phase0-gate.sh --gates "$GATES" --jobs "$JOBS" --out ~/gate >/out/gate.log 2>&1 || rc=$?
cp ~/gate/gate-summary.json /out/gate-summary.json
cp ~/gate/pass-1/gate-summary.json /out/pass-1-summary.json
tar -C ~/gate/pass-1 --exclude="*/pgdata" -czf /out/pass-1.tgz .
{ uname -a; go version; .venv-ref/bin/python -V; faketime --version 2>&1 | head -1; } >/out/platform.txt 2>&1
exit $rc
INNER
