#!/bin/sh
# Later-phase gates (phase5.sh, phase4.sh, scripts/p3/gate.sh) in one long-lived ubuntu:24.04 container on this
# Mac (OrbStack), with the server's platform facts where they matter: glibc, UTC, CPython 3.12.3 built from source
# for .venv-ref (H-67: uv's aarch64 3.12.3 hashes str with fnv, Ubuntu's carries backports), PG 18.7/pgvector 0.8.7
# from pg0. --init reaps the postmasters pg0 daemonizes (pg0 stop waits for their pid). linux/arm64 by default: Rosetta is
# off in OrbStack, so linux/amd64 runs under qemu at about 1/10 speed.
#   linux-gates.sh up [--rev REV] [--platform linux/arm64|linux/amd64]  clean clone of REV, container, toolchains
#   linux-gates.sh run --out DIR [--collect PATH] -- <command...>
#                                                 runs <command> in the container's work tree as user hs with
#                                                 HS_NO_CACHE=1; copies the gate records under PATH (a work tree
#                                                 path, default runs/p5/gate; no pgdata) into DIR
#   linux-gates.sh down                           removes the container and the clone
# The work tree lives in the container; <command> sees /out = runs/linux-gates on the host. Needs docker and network
# (go.dev, nodejs.org, static.rust-lang.org, astral.sh, PyPI, npm, crates.io). No key, no upstream LLM.
set -eu
src=$(cd "$(dirname "$0")/../.." && pwd)
cd "$src"
name=${HS_LINUX_CONTAINER:-hs-linux-gates}
base=$src/runs/linux-gates
usage() { sed -n '2,14p' "$0" >&2; exit 2; }
[ $# -gt 0 ] || usage
cmd=$1
shift

case $cmd in
up)
	rev=HEAD platform=linux/arm64
	while [ $# -gt 0 ]; do
		case $1 in
		--rev) rev=$2 ;;
		--platform) platform=$2 ;;
		*) usage ;;
		esac
		shift 2
	done
	sha=$(git rev-parse --verify "$rev^{commit}")
	mkdir -p "$base"
	/bin/rm -rf "$base/clone"
	git clone -q --no-checkout "$src" "$base/clone"
	git -C "$base/clone" checkout -q -B linux-gates "$sha"
	git -C "$base/clone" submodule init -q
	git -C "$base/clone" config submodule.reference.url "$src/reference"
	git -C "$base/clone" -c protocol.file.allow=always submodule update -q reference
	# The container cannot follow alternates into this host's .git: make the submodule self-contained.
	git -C "$base/clone/reference" repack -a -d -q
	/bin/rm -f "$(git -C "$base/clone/reference" rev-parse --path-format=absolute --git-path objects/info/alternates)"
	echo "$sha" >"$base/rev"
	docker rm -f "$name" >/dev/null 2>&1 || true
	docker run -d --init --name "$name" --platform "$platform" --shm-size 2g \
		-v "$base/clone:/src:ro" -v "$base:/out" \
		-v "$src/runs/cache/flashrank:/cache/flashrank:ro" -v "$src/runs/cache/snapshots:/cache/snapshots:ro" \
		ubuntu:24.04 sleep infinity >/dev/null
	rc=0
	docker exec -e GO_VERSION="$(go env GOVERSION | sed 's/^go//')" -e UV_VERSION="$(uv --version | awk '{print $2}')" \
		-e NODE_VERSION="$(node -v | sed 's/^v//')" -e RUST_VERSION="$(rustc --version | awk '{print $2}')" \
		"$name" bash /src/scripts/harness/linux_gates_container.sh >"$base/setup.log" 2>&1 || rc=$?
	echo "linux-gates up rc $rc ($sha, $platform): $base/setup.log, $base/platform.txt"
	exit $rc
	;;
run)
	out='' collect=runs/p5/gate
	while [ $# -gt 0 ]; do
		case $1 in
		--out) out=$2; shift 2 ;;
		--collect) collect=$2; shift 2 ;;
		--) shift; break ;;
		*) usage ;;
		esac
	done
	[ -n "$out" ] && [ $# -gt 0 ] || usage
	mkdir -p "$out"
	out=$(cd "$out" && pwd)
	case $out in "$base"/*) ;; *) echo "linux-gates: --out must be under $base" >&2; exit 2 ;; esac
	rel=${out#"$base"/}
	rc=0
	docker exec -u hs -w /home/hs/work -e HS_NO_CACHE=1 -e OUT="/out/$rel" -e COLLECT="$collect" "$name" \
		bash -lc '"$@" > "$OUT/command.log" 2>&1; rc=$?; scripts/harness/linux_gates_container.sh collect "$OUT" "$COLLECT"; exit $rc' \
		linux-gates "$@" || rc=$?
	echo "linux-gates run rc $rc: $out/command.log"
	exit $rc
	;;
down)
	docker rm -f "$name" >/dev/null 2>&1 || true
	/bin/rm -rf "$base/clone"
	;;
*) usage ;;
esac
