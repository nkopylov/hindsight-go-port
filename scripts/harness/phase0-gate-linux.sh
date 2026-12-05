#!/bin/sh
# Linux part of the phase-0 gate (plan phase 0 §5) in a local ubuntu:24.04 linux/arm64 container: a clean clone of
# HEAD, a Linux .venv-ref built by setup-ref.sh in the container, then phase0-gate.sh --gates LIST there.
#   phase0-gate-linux.sh [--gates G0.1,G0.2,G0.3,G0.4,G0.5,G0.6,G0.7,G0.12] [--jobs 2] [--twice]
#                        [--out runs/gate-linux/<ts>]
# Writes <out>/gate-summary.json (pass this to phase0-gate.sh --linux-summary). Needs docker and network
# (go.dev, astral.sh, PyPI). No key, no upstream LLM.
set -eu
src=$(cd "$(dirname "$0")/../.." && pwd)
cd "$src"
gates=G0.1,G0.2,G0.3,G0.4,G0.5,G0.6,G0.7,G0.12 jobs=2 out='' gate_args=''
while [ $# -gt 0 ]; do
	case $1 in
	--twice) gate_args=--twice; shift; continue ;;
	--gates) gates=$2 ;;
	--jobs) jobs=$2 ;;
	--out) out=$2 ;;
	*) sed -n '2,7p' "$0" >&2; exit 2 ;;
	esac
	shift 2
done
out=${out:-runs/gate-linux/$(date -u +%Y%m%dT%H%M%SZ)}
mkdir -p "$out"
out=$(cd "$out" && pwd)
git clone -q "$src" "$out/clone"
git -C "$out/clone" submodule init -q
git -C "$out/clone" config submodule.reference.url "$src/reference"
git -C "$out/clone" -c protocol.file.allow=always submodule update -q reference
# The container cannot follow alternates into this host's .git: make the submodule self-contained.
git -C "$out/clone/reference" repack -a -d -q
/bin/rm -f "$(git -C "$out/clone/reference" rev-parse --path-format=absolute --git-path objects/info/alternates)"
go_version=$(go env GOVERSION | sed 's/^go//')
uv_version=$(uv --version | awk '{print $2}')
rc=0
docker run --rm --platform linux/arm64 -e GATES="$gates" -e JOBS="$jobs" -e GATE_ARGS="$gate_args" \
	-e GO_VERSION="$go_version" \
	-e UV_VERSION="$uv_version" -v "$out/clone:/src:ro" -v "$src/runs/pilot/h2-fixtures:/h2:ro" -v "$out:/out" \
	ubuntu:24.04 bash /src/scripts/harness/gate_linux_container.sh >"$out/docker.log" 2>&1 || rc=$?
/bin/rm -rf "$out/clone"
echo "linux gate rc $rc: $out/gate-summary.json"
exit $rc
