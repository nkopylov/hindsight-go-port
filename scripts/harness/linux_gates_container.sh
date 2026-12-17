#!/usr/bin/env bash
# Inside the container of scripts/harness/linux-gates.sh.
#   (no argument, as root)  toolchains as on the Mac (Go, uv, Node, Rust from the env versions; OpenJDK 21 for TLC;
#                           libfaketime 0.9.13 MT as gate_linux_container.sh), user hs, a clone of /src in ~/work,
#                           .venv-ref on Ubuntu's /usr/bin/python3.12, setup-ref.sh, setup-systest.sh, the FlashRank
#                           model and the public snapshots from /cache, then /out/platform.txt
#   collect OUT (as hs)     the gate records of /home/hs/g/<OUT's name> and runs/p5/gate-summary.json into OUT,
#                           without database directories
set -euo pipefail

if [ "${1:-}" = collect ]; then
	out=$2
	g=/home/hs/g/${out#/out/}
	[ ! -d "$g" ] || rsync -a --prune-empty-dirs --max-size=20m --exclude 'pgdata/' --exclude 'pg/' --exclude 'data/' \
		--include '*/' --include '*.json' --include '*.log' --include '*.txt' --include '*.detail' --include '*.tsv' \
		--include '*.xml' --exclude '*' "$g/" "$out/records/"
	[ ! -f runs/p5/gate-summary.json ] || [ runs/p5/gate-summary.json -ot "$out/command.log" ] || cp runs/p5/gate-summary.json "$out/"
	exit 0
fi

export DEBIAN_FRONTEND=noninteractive
apt-get update -qq >/dev/null
apt-get install -y -qq git curl ca-certificates build-essential locales xz-utils python3 python3.12 jq zstd rsync perl \
	procps psmisc lsof iproute2 unzip pkg-config libssl-dev openjdk-21-jre-headless >/dev/null
lft=v0.9.13 lft_sha=8e56deeb805682b025107e095f1d94a6ea677472f05824cd475f5c5e6e1a5ddf
curl -fsSL -o /tmp/lft.tgz "https://github.com/wolfcw/libfaketime/archive/refs/tags/$lft.tar.gz"
echo "$lft_sha  /tmp/lft.tgz" | sha256sum -c - >/dev/null
mkdir -p /tmp/lft && tar -xzf /tmp/lft.tgz -C /tmp/lft --strip-components=1
make -C /tmp/lft -s PREFIX=/usr/local >/dev/null 2>&1 && make -C /tmp/lft -s install PREFIX=/usr/local >/dev/null 2>&1
sed -i 's/^# *en_US.UTF-8/en_US.UTF-8/' /etc/locale.gen && locale-gen >/dev/null
id hs >/dev/null 2>&1 || useradd -m -s /bin/bash hs
arch=$(dpkg --print-architecture)
case $arch in amd64) narch=x64 ;; *) narch=$arch ;; esac
curl -fsSL "https://go.dev/dl/go${GO_VERSION}.linux-${arch}.tar.gz" | tar -xz -C /usr/local
curl -fsSL "https://nodejs.org/dist/v${NODE_VERSION}/node-v${NODE_VERSION}-linux-${narch}.tar.xz" | tar -xJ -C /usr/local --strip-components=1
cat >/etc/profile.d/hs.sh <<'EOF'
export PATH=/usr/local/go/bin:$HOME/go/bin:$HOME/.cargo/bin:$HOME/.local/bin:$PATH GOTOOLCHAIN=local
export HSRUN_FAKETIME_LIB=/usr/local/lib/faketime/libfaketimeMT.so.1
EOF
chown hs /out

runuser -u hs -- env UV_VERSION="$UV_VERSION" RUST_VERSION="$RUST_VERSION" HOME=/home/hs bash -l -s <<'INNER'
set -euo pipefail
curl -LsSf "https://astral.sh/uv/$UV_VERSION/install.sh" | sh >/dev/null 2>&1
curl -fsSL https://sh.rustup.rs | sh -s -- -y -q --profile minimal --default-toolchain "$RUST_VERSION" >/dev/null 2>&1
. ~/.cargo/env
git config --global --add safe.directory "*"
rm -rf ~/work
git clone -q /src ~/work
cd ~/work
git submodule init -q
git config submodule.reference.url /src/reference
git -c protocol.file.allow=always submodule update -q reference
# setup-ref.sh keeps a .venv-ref whose interpreter is 3.12.3: Ubuntu's, as prod's venv (P6.0).
uv venv --no-config --python /usr/bin/python3.12 --seed .venv-ref
scripts/harness/setup-ref.sh >/out/setup-ref.log 2>&1
scripts/harness/setup-systest.sh >/out/setup-systest.log 2>&1
mkdir -p runs/cache/snapshots
cp -R /cache/flashrank runs/cache/flashrank
cp /cache/snapshots/* runs/cache/snapshots/
make "$PWD/bin/golangci-lint" >/out/golangci-lint.log 2>&1
{
	uname -a; nproc; free -m | sed -n 2p; ldd --version 2>&1 | sed -n 1p; sed -n 's/^PRETTY_NAME=//p' /etc/os-release
	date; echo "TZ=${TZ:-} $(cat /etc/timezone 2>/dev/null)"; locale 2>/dev/null | sed -n 1p
	go version; uv --version; node -v; rustc --version; java -version 2>&1 | sed -n 1p
	.venv-ref/bin/python -c 'import sys, platform; print(sys.executable, sys.version.split()[0], sys.hash_info.algorithm, platform.libc_ver())'
	~/.pg0/installation/18.7.0/bin/postgres --version
	echo "libfaketime $HSRUN_FAKETIME_LIB"; git rev-parse HEAD
} >/out/platform.txt 2>&1
INNER
