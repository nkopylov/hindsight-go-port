#!/usr/bin/env bash
# G5.11 (plan phase 5 §5, P5.35): each phase-5 scenario on Python and on Go in production mode (profile prod: real
# clock, production concurrency, HNSW), the scripted stub (harness/scripted, the scenario's rulebook) behind hsreplay
# as the live upstream. Request keys are not compared. scripts/p5/prodmode_compare.py decides: the invariants hold
# after every quiescent step, and both sides have the same operation outcomes and the same stub steps.
#   scripts/p5/prodmode.sh [--servers python,go] [--out DIR] [--keep] [R01 M05 ...]    (default: R01..R21 M01..M15)
# H-61: M07 runs with a refresh interval of 30 s instead of 1200 s, M15 with the prod-webhooks profile, M13 (no LLM
# call) with an empty rulebook, and M16 does not run (its ceilings need the exact profile's limits).
# Output: DIR/{a,b}/<scenario>/, DIR/compare.json (default runs/p5/prodmode). Server runs are removed after a pass.
set -uo pipefail
root=$(cd "$(dirname "$0")/../.." && pwd)
cd "$root" || exit 1

servers=python,go out=runs/p5/prodmode keep=0 ids=()
while [ $# -gt 0 ]; do
  case $1 in
  --servers) servers=$2; shift ;;
  --out) out=$2; shift ;;
  --keep) keep=1 ;;
  -*) echo "prodmode: unknown argument $1" >&2; exit 2 ;;
  *) ids+=("$1") ;;
  esac
  shift
done
if [ ${#ids[@]} -eq 0 ]; then
  for f in corpus/p5/R[0-9]*.yaml corpus/p5/M[0-9]*.yaml; do b=$(basename "$f" .yaml); [ "${b%%-*}" = M16 ] || ids+=("${b%%-*}"); done
fi
py=harness/systest/.venv/bin/python
[ -x "$py" ] || { echo "prodmode: no $py: run scripts/harness/setup-systest.sh" >&2; exit 2; }
heavy=scripts/harness/heavy.sh
/bin/rm -rf "$out"
mkdir -p "$out/scenarios"
bin=$(scripts/harness/build.sh 2>"$out/build.log") || { echo "prodmode: go build failed (log $out/build.log)" >&2; exit 1; }
printf 'def install(stubs):\n    pass\n' >"$out/scenarios/empty.py"

# side <dir> <server> <id> <scenario>
side() {
  local d=$out/$1/$4 server=$2 id=$3 scen=$4 profile=prod port stub rc=0
  local file=corpus/p5/$scen.yaml rulebook=harness/scripted/rulebooks/$id.py
  [ -f "$rulebook" ] || rulebook=$out/scenarios/empty.py
  case $id in
  M07) file=$out/scenarios/$scen.yaml ;;
  M15) profile=prod-webhooks ;;
  esac
  mkdir -p "$d/stub"
  port=$("$py" -I -c 'import socket; s=socket.socket(); s.bind(("127.0.0.1",0)); print(s.getsockname()[1])')
  "$py" -I harness/scripted/run_stub.py --rulebook "$rulebook" --port "$port" --log-dir "$d/stub" >"$d/stub/stdout.log" 2>&1 &
  stub=$!
  for _ in $(seq 600); do curl -fs "http://127.0.0.1:$port/health" >/dev/null 2>&1 && break; sleep 0.1; done
  "$bin/hsrun" run --server "$server" --go-bin "$bin/hindsight-api" --profile "$profile" --mode record \
    --upstream "http://127.0.0.1:$port/v1" --recordings "$d/fixtures" --invariants-each-step --drop-pgdata \
    --scenario "$file" --out "$d/run" >"$d/hsrun.log" 2>&1 || rc=$?
  kill "$stub" 2>/dev/null
  wait "$stub" 2>/dev/null
  echo "$rc" >"$d/rc"
}
export -f side
export out py bin

scens=()
for id in "${ids[@]}"; do
  scen=$(basename "$(ls corpus/p5/"$id"-*.yaml)" .yaml)
  scens+=("$scen")
  sed 's/"min_refresh_interval_seconds": 1200/"min_refresh_interval_seconds": 30/' "corpus/p5/$scen.yaml" >"$out/scenarios/$scen.yaml"
  "$heavy" -- bash -c 'side a "$1" "$3" "$4" & side b "$2" "$3" "$4" & wait' prodmode "${servers%,*}" "${servers#*,}" "$id" "$scen"
done
rc=0
python3 -I scripts/p5/prodmode_compare.py --out "$out" --servers "$servers" "${scens[@]}" || rc=1
[ "$keep" -eq 1 ] || [ $rc -ne 0 ] || /bin/rm -rf "$out/a" "$out/b"
exit $rc
