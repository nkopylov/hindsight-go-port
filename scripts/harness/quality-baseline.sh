#!/usr/bin/env bash
# Plan P0.25b: SciFact and the 19 recall cases in production mode, replay only, chat denied.
# Runs prod x5, prod with exact vector scan (VECTOR_INDEX_MIN_ROWS=1e9) x2 and prod-py x5 through
# evals-emb.sh, then writes baselines/python-1.3.0/{scifact,recall-cases}.json.
# A finished run (summary.json present) is kept, so a rerun resumes.
#
#   quality-baseline.sh [--out DIR]     (default runs/p025b)
set -euo pipefail

root=$(cd "$(dirname "$0")/../.." && pwd)
cd "$root"

out=runs/p025b
while [ $# -gt 0 ]; do
	case "$1" in
	--out) out=$2; shift 2 ;;
	*) echo "quality-baseline.sh: unknown argument $1" >&2; exit 2 ;;
	esac
done
mkdir -p "$out"

run() { # name, evals-emb.sh args...
	local name=$1; shift
	if [ -f "$out/$name/summary.json" ]; then
		echo "==> $name: done before, kept"
		return
	fi
	echo "==> $name"
	env -u OPENROUTER_API_KEY scripts/harness/evals-emb.sh --mode replay --out "$out/$name" "$@" \
		> "$out/$name.log" 2>&1 || { tail -20 "$out/$name.log" >&2; exit 1; }
}

for k in 1 2 3 4 5; do run "prod-$k" --profile prod; done
for k in 1 2; do run "prod-exact-$k" --profile prod --set HINDSIGHT_API_VECTOR_INDEX_MIN_ROWS=1000000000; done
for k in 1 2 3 4 5; do run "prod-py-$k" --profile prod-py; done

"$root/.venv-ref/bin/python" -I scripts/harness/quality_baseline.py "$out"
