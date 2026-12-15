#!/usr/bin/env bash
# Inside an ubuntu:24.04 linux/amd64 or linux/arm64 container (called by scripts/p3/gate-linux.sh): Go, uv, jq
# and libfaketime 0.9.13 (MT library, as scripts/harness/gate_linux_container.sh), a Linux .venv-ref from setup-ref.sh, then
# scripts/p3/gate.sh family and public --only G3-E as an unprivileged user.
# Mounts: /src (clean clone), /private (corpus/private/recall), /flashrank, /snapshots (public-noindex.dump),
# /out (results) — all read-only except /out.
set -euo pipefail
export DEBIAN_FRONTEND=noninteractive
apt-get update -qq >/dev/null
apt-get install -y -qq git curl ca-certificates build-essential locales xz-utils python3 jq >/dev/null
lft=v0.9.13 lft_sha=8e56deeb805682b025107e095f1d94a6ea677472f05824cd475f5c5e6e1a5ddf
curl -fsSL -o /tmp/lft.tgz "https://github.com/wolfcw/libfaketime/archive/refs/tags/$lft.tar.gz"
echo "$lft_sha  /tmp/lft.tgz" | sha256sum -c - >/dev/null
mkdir /tmp/lft && tar -xzf /tmp/lft.tgz -C /tmp/lft --strip-components=1
make -C /tmp/lft -s PREFIX=/usr/local >/dev/null 2>&1 && make -C /tmp/lft -s install PREFIX=/usr/local >/dev/null 2>&1
sed -i 's/^# *en_US.UTF-8/en_US.UTF-8/' /etc/locale.gen && locale-gen >/dev/null
useradd -m -s /bin/bash hs
goarch=$(dpkg --print-architecture)
curl -fsSL "https://go.dev/dl/go${GO_VERSION}.linux-${goarch}.tar.gz" | tar -xz -C /usr/local
chown hs /out
runuser -u hs -- env UV_VERSION="$UV_VERSION" HOME=/home/hs \
	HSRUN_FAKETIME_LIB=/usr/local/lib/faketime/libfaketimeMT.so.1 bash -s <<'INNER'
set -euo pipefail
export PATH=/usr/local/go/bin:$HOME/.local/bin:$PATH GOTOOLCHAIN=local HS_NO_CACHE=1
curl -LsSf "https://astral.sh/uv/$UV_VERSION/install.sh" | sh >/dev/null 2>&1
git config --global --add safe.directory "*"
git clone -q /src ~/work
cd ~/work
git submodule init -q
git config submodule.reference.url /src/reference
git -c protocol.file.allow=always submodule update -q reference
scripts/harness/setup-ref.sh >/out/setup-ref.log 2>&1
mkdir -p corpus/private runs/cache/snapshots
cp -R /private corpus/private/recall
cp -R /flashrank runs/cache/flashrank
cp /snapshots/public-noindex.dump runs/cache/snapshots/
{ uname -a; nproc; go version; .venv-ref/bin/python -c 'import sys; print(sys.version, sys.hash_info.algorithm)'; ldd --version 2>&1 | sed -n 1p; echo "libfaketime $HSRUN_FAKETIME_LIB"; } >/out/platform.txt 2>&1
rc=0
scripts/p3/gate.sh family --out ~/gate >/out/gate-family.log 2>&1 || rc=$?
scripts/p3/gate.sh public --only G3-E --out ~/gate-public >/out/gate-public-g3e.log 2>&1 || rc=$((rc | $?))
copy() { # <gate dir> <dest>: gate records, summaries and report.json files (counters only)
	mkdir -p "$2"
	cp "$1"/*.json "$2"/ 2>/dev/null || true
	for r in "$1"/*/report.json; do
		[ -f "$r" ] || continue
		mkdir -p "$2/$(basename "$(dirname "$r")")"
		cp "$r" "$2/$(basename "$(dirname "$r")")/"
	done
}
copy ~/gate /out
copy ~/gate-public /out/public-g3e
/bin/rm -rf corpus/private ~/gate
exit $rc
INNER
