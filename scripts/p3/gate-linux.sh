#!/bin/sh
# scripts/p3/gate.sh family on the Linux/glibc reference (plan phase 3 §1.3 item 7, P3.22), in a local
# ubuntu:24.04 container (default linux/amd64, familyclaw's architecture): a clean clone of REV, a Linux .venv-ref from setup-ref.sh, the private
# family inputs copied in from a read-only mount (they live only in the container, which is removed at the
# end), then gate.sh family and gate.sh public --only G3-E there.
#   scripts/p3/gate-linux.sh [--rev REV] [--platform linux/amd64|linux/arm64] [--out runs/p3-gate-linux/<ts>]
# linux/arm64 is not a reference for G3-D: uv's CPython 3.12.3 aarch64 build hashes str with fnv, not siphash13,
# so its PYTHONHASHSEED=0 order of the default fact types differs (P3.22 report).
# Writes <out>/summary.json (family) and <out>/public-g3e/summary.json, the gate records and report.json
# files (counters, no query text). Needs docker and network (go.dev, astral.sh, PyPI, github.com). No key.
set -eu
src=$(cd "$(dirname "$0")/../.." && pwd)
cd "$src"
rev=HEAD out='' platform=linux/amd64
while [ $# -gt 0 ]; do
	case $1 in
	--rev) rev=$2 ;;
	--out) out=$2 ;;
	--platform) platform=$2 ;;
	*) sed -n '2,10p' "$0" >&2; exit 2 ;;
	esac
	shift 2
done
fam=$src/corpus/private/recall
for f in "$fam/family.dump" "$fam/queries.jsonl" "$fam/fixtures/family" runs/cache/snapshots/public-noindex.dump runs/cache/flashrank; do
	[ -e "$f" ] || { echo "gate-linux: missing $f" >&2; exit 2; }
done
sha=$(git rev-parse --verify "$rev^{commit}")
out=${out:-runs/p3-gate-linux/$(date -u +%Y%m%dT%H%M%SZ)}
mkdir -p "$out"
out=$(cd "$out" && pwd)
git clone -q --no-checkout "$src" "$out/clone"
git -C "$out/clone" checkout -q -B p3-gate-linux "$sha"
git -C "$out/clone" submodule init -q
git -C "$out/clone" config submodule.reference.url "$src/reference"
git -C "$out/clone" -c protocol.file.allow=always submodule update -q reference
# The container cannot follow alternates into this host's .git: make the submodule self-contained.
git -C "$out/clone/reference" repack -a -d -q
/bin/rm -f "$(git -C "$out/clone/reference" rev-parse --path-format=absolute --git-path objects/info/alternates)"
echo "$sha" >"$out/rev"
rc=0
docker run --rm --platform "$platform" -e GO_VERSION="$(go env GOVERSION | sed 's/^go//')" \
	-e UV_VERSION="$(uv --version | awk '{print $2}')" \
	-v "$out/clone:/src:ro" -v "$fam:/private:ro" -v "$src/runs/cache/flashrank:/flashrank:ro" \
	-v "$src/runs/cache/snapshots/public-noindex.dump:/snapshots/public-noindex.dump:ro" -v "$out:/out" \
	ubuntu:24.04 bash /src/scripts/p3/gate_linux_container.sh >"$out/docker.log" 2>&1 || rc=$?
/bin/rm -rf "$out/clone"
echo "p3 gate-linux rc $rc ($sha): $out/summary.json"
exit $rc
