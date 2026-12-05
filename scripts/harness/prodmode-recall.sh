#!/usr/bin/env bash
# Plan P0.23 (H9 part 1): recall top-10 spread between fresh production-mode instances on one database.
#
#   prodmode-recall.sh [--out DIR] [--recordings DIR] [--source-without NN]... [--runs N] [--jobs J]
#                      [--private] [--budget-usd USD] [STAGE...]
#
# Stages (default: build measure aggregate; a finished job is kept, so a rerun resumes):
#   build      replay every scenario named by corpus/queries/*.yaml (and F01 with --private) with
#              exact-hnsw.env (per-bank HNSW, as in production), then hsrun pg-dump -> DIR/dumps/<S>.dump.
#              --source-without NN replays on a copy of .venv-ref without those refpatches (recordings made
#              before the patch); the shared .venv-ref is never changed.
#   record     one prod.env instance per dump in replay-or-record: records the query embeddings into
#              <recordings>/<corpus>/prodmode-queries (chat denied; needs the key in the env and --budget-usd).
#   measure    N fresh instances per variant and dump (hsrun serve --restore, replay, chat denied):
#              prod, prod-py and prod-noseed (no PYTHONHASHSEED) on a pristine 1.3.0 copy of .venv-ref
#              (production Python), prod-patched on the shared .venv-ref; every query of the scenario's set.
#   aggregate  baselines/python-1.3.0/prodmode-recall-variance.json (scripts/harness/prodmode_recall.py).
set -euo pipefail

root=$(cd "$(dirname "$0")/../.." && pwd)
cd "$root"

if [ "${1:-}" = __job ]; then
	IFS='|' read -r stage variant k corpus scen queries scen_arg <<<"$2"
	out=$3 rec=$4 budget=$5
	hsrun=$out/bin/hsrun
	src_py=$out/venv-source/bin/python
	[ -x "$src_py" ] || src_py=$root/.venv-ref/bin/python
	case "$stage" in
	build)
		[ -f "$out/dumps/$scen.dump" ] && exit 0
		rm -rf "$out/src/$scen"
		# a replay miss (known reference nondeterminism, P0.19b) still leaves a complete database: dumped, reported
		env -u OPENROUTER_API_KEY HSRUN_REF_PY="$src_py" "$hsrun" run --profile exact-hnsw --mode replay \
			--recordings "$rec" --corpus "$corpus" --scenario "$scen_arg" --out "$out/src/$scen" \
			>"$out/src/$scen.log" 2>&1 || true
		state=$(python3 -c 'import json,sys; d=json.load(open(sys.argv[1])); print("misses", d.get("misses", 0), "error", d.get("error") or "none")' \
			"$out/src/$scen/$scen/run.json" 2>/dev/null) || state="no run.json"
		case "$state" in
		*"error none") ;;
		*) echo "build $scen: hsrun run failed: $state (see $out/src/$scen.log)" >&2; exit 1 ;;
		esac
		"$hsrun" pg-dump --pgdata "$out/src/$scen/$scen/pgdata" --out "$out/dumps/$scen.dump.tmp" >/dev/null
		mv "$out/dumps/$scen.dump.tmp" "$out/dumps/$scen.dump"
		rm -rf "$out/src/$scen/$scen/pgdata"
		echo "build $scen: $state"
		;;
	record | measure)
		dir=$out/inst/$variant/$k/$scen
		[ -f "$dir/results.json" ] && [ -f "$dir/run.json" ] && exit 0
		profile=prod py=$out/venv-pristine/bin/python mode=replay extra=()
		case "$variant" in
		prod-py) profile=prod-py ;;
		prod-patched) py=$root/.venv-ref/bin/python ;;
		prod-noseed) extra=(--set PYTHONHASHSEED=) ;;
		esac
		if [ "$stage" = record ]; then
			mode=replay-or-record extra=(--budget-usd "$budget")
		else
			unset OPENROUTER_API_KEY
		fi
		mkdir -p "$(dirname "$dir")"
		HSRUN_REF_PY="$py" "$hsrun" serve --profile "$profile" --corpus "$corpus" --session prodmode-queries \
			--mode "$mode" --chat deny --recordings "$rec" ${extra[@]+"${extra[@]}"} --restore "$out/dumps/$scen.dump" \
			--out "$dir" -- "$root/.venv-ref/bin/python" -I scripts/harness/prodmode_recall.py client \
			--queries "$queries" --scenario "$scen" --out "$dir" --hsrun "$hsrun" >"$dir.log" 2>&1 ||
			{ echo "$stage $variant/$k/$scen failed (see $dir.log)" >&2; rm -rf "$dir/pgdata"; exit 1; }
		rm -rf "$dir/pgdata"
		echo "$stage $variant/$k/$scen: $(grep '^client:' "$dir.log")"
		;;
	esac
	exit 0
fi

out=runs/p023 rec=recordings runs=5 jobs=4 private=0 budget=0
without=() stages=()
while [ $# -gt 0 ]; do
	case "$1" in
	--out) out=$2; shift 2 ;;
	--recordings) rec=$2; shift 2 ;;
	--source-without) without+=(--without "$2"); shift 2 ;;
	--runs) runs=$2; shift 2 ;;
	--jobs) jobs=$2; shift 2 ;;
	--private) private=1; shift ;;
	--budget-usd) budget=$2; shift 2 ;;
	build | record | measure | aggregate) stages+=("$1"); shift ;;
	*) echo "prodmode-recall.sh: unknown argument $1" >&2; exit 2 ;;
	esac
done
[ ${#stages[@]} -gt 0 ] || stages=(build measure aggregate)
mkdir -p "$out"/{bin,src,dumps,inst}
out=$(cd "$out" && pwd)
rec=$(cd "$rec" && pwd)
go build -o "$out/bin/hsrun" ./cmd/hsrun

clone() { cp -cR "$1" "$2" 2>/dev/null || cp -R "$1" "$2"; }
if [ ${#without[@]} -gt 0 ] && [ ! -x "$out/venv-source/bin/python" ]; then
	clone .venv-ref "$out/venv-source.tmp"
	"$out/venv-source.tmp/bin/python" -I scripts/harness/refenv.py refpatch apply "${without[@]}"
	mv "$out/venv-source.tmp" "$out/venv-source"
fi
if [ ! -x "$out/venv-pristine/bin/python" ]; then
	clone .venv-ref "$out/venv-pristine.tmp"
	"$out/venv-pristine.tmp/bin/python" -I scripts/harness/refenv.py refpatch revert
	mv "$out/venv-pristine.tmp" "$out/venv-pristine"
fi

# corpus|scenario|queries file|hsrun run --scenario, one line per scenario that has queries
scenarios() {
	.venv-ref/bin/python -I -c '
import sys, yaml
from pathlib import Path
for f in sys.argv[1:]:
    for s in sorted({q["scenario"] for q in yaml.safe_load(open(f))["queries"]}):
        print(f"{Path(f).stem}|{s}|{f}|{s}")
' corpus/queries/*.yaml
	if [ $private = 1 ]; then
		echo "private/family|F01-family-rebuild|corpus/private/queries.yaml|corpus/private/family/rebuild.yaml"
	fi
}

jobs_for() { # stage
	case "$1" in
	build) scenarios | sed "s/^/build|-|-|/" ;;
	record) scenarios | sed "s/^/record|record|0|/" ;;
	measure)
		for v in prod prod-py prod-patched prod-noseed; do
			for k in $(seq 1 "$runs"); do scenarios | sed "s/^/measure|$v|$k|/"; done
		done
		;;
	esac
}

for st in "${stages[@]}"; do
	echo "==> $st"
	case "$st" in
	aggregate)
		v=$(.venv-ref/bin/python -I -c 'import json,sys; print(json.load(open(sys.argv[1])).get("applied", []))' .venv-ref/refpatch-applied.json)
		python3 -I -c '
import json, sys
out, without, applied, private = sys.argv[1:5]
json.dump({
  "variants": {
    "prod": "harness/profiles/prod.env on pristine hindsight-api-slim 1.3.0 (production Python, no refpatches)",
    "prod-py": "harness/profiles/prod-py.env (QUERY_ANALYZER_LANGUAGES unset, as production) on pristine 1.3.0",
    "prod-patched": "harness/profiles/prod.env on the shared .venv-ref with refpatches " + applied,
    "prod-noseed": "harness/profiles/prod.env without PYTHONHASHSEED (RP-1 dropped, random hash seed as in production) on pristine 1.3.0"},
  "threshold_from": ["prod", "prod-py"],
  "private_scenarios": ["F01-family-rebuild"] if private == "1" else [],
  "method": ("source database per scenario: replay of the recording with harness/profiles/exact-hnsw.env "
             "(exact.env + VECTOR_INDEX_MIN_ROWS=0, three idx_mu_emb_* per bank)"
             + (" on a copy of .venv-ref with refenv.py refpatch apply " + without if without else "")
             + "; hsrun pg-dump; every instance: fresh initdb + pg_restore (HNSW rebuilt), server on the real "
             "clock with default concurrency and its session GUCs, query embeddings replayed, chat denied; "
             "hsrun invariants --vector-indexes green before the queries; queries in file order")},
  open(out + "/inst/meta.json", "w"), indent=2)
' "$out" "${without[*]+${without[*]}}" "$v" "$private"
		.venv-ref/bin/python -I scripts/harness/prodmode_recall.py aggregate "$out/inst"
		;;
	*)
		jobs_for "$st" | xargs -P "$jobs" -I{} "$0" __job {} "$out" "$rec" "$budget"
		;;
	esac
done
