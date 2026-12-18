#!/usr/bin/env bash
# Milestone-5B gate (plan phase 5 §5, task P5.22): mental models, refresh, pages, directives, bank templates.
#   G5.4  strict replay M01..M16 N03, Python and Go, hsrun compare green (dumps with async_operations and their
#         result_metadata, answers, LLM and embedding requests), harness invariants after every step of both sides;
#         a scenario listed for this platform in scripts/gates/phase5a.platform.tsv is first recorded again with
#         Python against its scripted stub, as in phase5a.sh G5.3;
#         the refresh outcomes and failure reasons of these runs (refresh-coverage.sh); the recorded delta
#         corrections quote only failures internal/doc produces (correction-classes.sh)
#   G5.5  httpdiff of mental-models, mm-refresh, pages, directives, templates (and templates-default), 0 differing;
#         specdiff over their observations, 0 violations
#   G5.9  every harness invariant of gate severity is empty on Python: runs/p5/invariants-python.json, rebuilt by
#         scripts/p5/invariants-python.sh when it is missing or an invariant file changed; tools/repro/r1_refresh_submits.py
#         (F-P5-9: concurrent refresh submits fold)
#   race  go test -race, with the integration and oracle tags (default N; own Postgres), of ./internal/{mentalmodels,pages,directives,banktemplate}/...
#
#   scripts/gates/phase5b.sh [--only G5.4,G5.5,G5.9,race] [--out DIR] [--keep]
# Python and Go replays come from the result cache; HS_NO_CACHE=1 runs them fresh, HS_CACHE_VERIFY=N rechecks N.
# Output: DIR/<gate>/ and DIR/summary.json, DIR default runs/p5/gate-5b.
set -uo pipefail
root=$(cd "$(dirname "$0")/../.." && pwd)
cd "$root" || exit 1
# shellcheck source=scripts/harness/runcache-lib.sh
. scripts/harness/runcache-lib.sh

only='G5.4,G5.5,G5.9,race'
out=runs/p5/gate-5b
keep=0
while [ $# -gt 0 ]; do
  case "$1" in
  --only) only=$2; shift ;;
  --out) out=$2; shift ;;
  --keep) keep=1 ;;
  *) echo "phase5b: unknown argument $1" >&2; exit 2 ;;
  esac
  shift
done
want() { [[ ",$only," == *",$1,"* ]]; }

heavy=scripts/harness/heavy.sh
platform=scripts/gates/phase5a.platform.tsv
os=$(uname -s | tr '[:upper:]' '[:lower:]')
mkdir -p "$out"
results=()

# result <gate> <pass|fail> <detail>
result() {
  jq -n --arg g "$1" --arg s "$2" --arg d "$3" '{gate: $g, status: $s, detail: $d}' >"$out/$1.json"
  results+=("$out/$1.json")
  printf 'phase5b: %-5s %s  %s\n' "$1" "$2" "$3"
}

if ! bin=$(scripts/harness/build.sh 2>"$out/build.log"); then
  echo "phase5b: go build failed (log $out/build.log)" >&2
  exit 1
fi
hsrun=$bin/hsrun

if want G5.4; then
  d=$out/G5.4
  /bin/rm -rf "$d"
  mkdir -p "$d"
  ids=(M01 M02 M03 M04 M05 M06 M07 M08 M09 M10 M11 M12 M13 M14 M15 M16 N03)
  runcache_pick "${ids[@]}"
  failed=()
  rerec=()
  steps=0
  : >"$d/replay.txt"
  for id in "${ids[@]}"; do
    scen=$(basename "$(ls corpus/p5/"$id"-*.yaml)" .yaml)
    rec=testdata/cassettes
    row=$(awk -F'\t' -v s="$id" -v o="$os" '!/^#/ && $1 == s && $2 == o {print $3}' "$platform")
    if [ -n "$row" ]; then
      rec=$d/cassettes
      if ! HSRUN=$hsrun P5_RECORDINGS=$rec P5_RECORD_OUT=$d/record "$heavy" -- harness/scripted/record.sh "$id" >"$d/record-$scen.log" 2>&1 ||
        ! harness/systest/.venv/bin/python -I harness/scripted/check.py --cassettes "$rec/p5" --runs "$d/record/$scen" "$id" >>"$d/record-$scen.log" 2>&1; then
        failed+=("$id")
        echo "$scen: FAILED the $os recording of $row (log $d/record-$scen.log)" >>"$d/replay.txt"
        continue
      fi
      rerec+=("$id")
    fi
    runcache_flags "$id"
    ok=1
    for server in python go; do
      if ! "$heavy" -- "$hsrun" run --server "$server" --go-bin "$bin/hindsight-api" --profile exact --mode replay \
        --recordings "$rec" --invariants-each-step --scenario "$scen" --out "$d/$server" --drop-pgdata \
        "${rc_flags[@]}" >"$d/$server-$scen.log" 2>&1; then
        ok=0
        echo "$scen: FAILED $server replay (log $d/$server-$scen.log)" >>"$d/replay.txt"
      fi
      mkdir -p "$d/runs/$server"
      /bin/rm -rf "$d/runs/$server/$scen"
      mv "$d/$server/$scen" "$d/runs/$server/$scen" 2>/dev/null || ok=0
    done
    n=$(find "$d/runs/go/$scen/steps" -name invariants.json 2>/dev/null | wc -l | tr -d ' ')
    [ "$n" -gt 0 ] || { ok=0; echo "$scen: FAILED no invariants checked" >>"$d/replay.txt"; }
    steps=$((steps + n))
    if ! "$hsrun" compare "$d/runs/python/$scen" "$d/runs/go/$scen" >"$d/compare-$scen.log" 2>&1; then
      ok=0
      echo "$scen: FAILED compare (log $d/compare-$scen.log)" >>"$d/replay.txt"
    fi
    if [ $ok = 1 ]; then
      echo "$scen: green, invariants after $n steps${row:+ on the cassette recorded on $os ($row)}" >>"$d/replay.txt"
    else
      failed+=("$id")
    fi
  done
  cat "$d/replay.txt"
  P5_COVERAGE_RUNS=$d/runs scripts/p5/refresh-coverage.sh >"$d/refresh-coverage.log" 2>&1 || failed+=("refresh-coverage (log $d/refresh-coverage.log)")
  "$heavy" -- scripts/p5/correction-classes.sh >"$d/correction-classes.log" 2>&1 || failed+=("correction-classes (log $d/correction-classes.log)")
  if [ ${#failed[@]} -eq 0 ]; then
    result G5.4 pass "${#ids[@]} scenarios equal on Python and Go, invariants empty after $steps steps of each side, every refresh outcome and delta correction covered$([ ${#rerec[@]} -eq 0 ] || echo "; recorded again on $os: ${rerec[*]}")"
  else
    result G5.4 fail "failed: ${failed[*]} (see $d/replay.txt)"
  fi
  [ "$keep" -eq 1 ] || [ ${#failed[@]} -gt 0 ] || /bin/rm -rf "$d/runs"
fi

if want G5.5; then
  d=$out/G5.5
  /bin/rm -rf "$d"
  mkdir -p "$d"
  failed=()
  # httpdiff_run <name> <env var of its output dir> <script>
  httpdiff_run() {
    env "$2=$d/$1" "$heavy" -- "$3" >"$d/$1.log" 2>&1 || failed+=("$1 (log $d/$1.log)")
  }
  httpdiff_run mental-models P5_MM_OUT scripts/p5/mm-httpdiff.sh
  httpdiff_run mm-refresh P5_MMR_OUT scripts/p5/mm-refresh-httpdiff.sh
  httpdiff_run pages P5_PAGES_OUT scripts/p5/pages-httpdiff.sh
  httpdiff_run templates P5_TPL_OUT scripts/p5/templates-httpdiff.sh
  "$heavy" -- "$hsrun" pair --profile p1-ref --server python,go --go-bin "$bin/hindsight-api" --out "$d/directives" -- \
    "$bin/httpdiff" -corpus testdata/http/directives.jsonl -out "$d/directives/httpdiff" >"$d/directives.log" 2>&1 ||
    failed+=("directives (log $d/directives.log)")
  seen=0
  while IFS= read -r obs; do
    seen=$((seen + $(wc -l <"$obs")))
    go run ./tools/specdiff -observed "$(dirname "$obs")" -out "$(dirname "$obs")/specdiff.json" >>"$d/specdiff.log" 2>&1 ||
      failed+=("specdiff $(dirname "$obs") (log $d/specdiff.log)")
  done < <(find "$d" -name observations.jsonl | sort)
  runs=$(find "$d" -name observations.jsonl | wc -l | tr -d ' ')
  [ "$runs" -ge 9 ] || failed+=("only $runs httpdiff runs")
  if [ ${#failed[@]} -eq 0 ]; then
    result G5.5 pass "$runs httpdiff runs, 0 differing; specdiff over $seen observations, 0 violations"
  else
    result G5.5 fail "${failed[*]}"
  fi
fi

if want G5.9; then
  d=$out/G5.9
  mkdir -p "$d"
  failed=()
  proof=runs/p5/invariants-python.json
  # fresh: every invariant file, as it is now, was checked on all three sources
  fresh() {
    [ -s "$proof" ] || return 1
    local f n
    for f in harness/sql/invariants/*.sql; do
      n=$(basename "$f" .sql)
      [ "$(jq -r --arg n "$n" '.invariants[$n] | if .systest and .exact and .prod then .sql_sha256 else "" end' "$proof")" = "$(shasum -a 256 "$f" | cut -d' ' -f1)" ] || return 1
    done
  }
  fresh || scripts/p5/invariants-python.sh >"$d/invariants-python.log" 2>&1 || failed+=("invariants-python.sh (log $d/invariants-python.log)")
  fresh || failed+=("$proof is missing or stale")
  red=$(jq -r '[.invariants | to_entries[] | select(.value.severity == "gate") | select([.value.systest, .value.exact, .value.prod | .rows // 0] | add > 0) | .key] | join(" ")' "$proof" 2>/dev/null) || red=unreadable
  [ -z "$red" ] || failed+=("red on Python: $red")
  .venv-ref/bin/python -I tools/repro/r1_refresh_submits.py >"$d/r1.json" 2>"$d/r1.log" &&
    [ "$(jq -r '"\(.status) \(.observed.f_p5_9_duplicate_submits)"' "$d/r1.json")" = "confirmed false" ] || failed+=("r1_refresh_submits (log $d/r1.log)")
  if [ ${#failed[@]} -eq 0 ]; then
    result G5.9 pass "$(jq -r '.invariants | length' "$proof") invariants proven on Python ($(jq -r '.invariants.mm_one_submitted_refresh | "\(.systest.checks) system tests, \(.exact.checks) exact and \(.prod.checks) production-mode checks"' "$proof")); concurrent refresh submits fold"
  else
    result G5.9 fail "${failed[*]}"
  fi
fi

if want race; then
  d=$out/race
  mkdir -p "$d"
  if "$heavy" -- env HS_ORACLE=1 go test -race -tags 'oracle integration' -p 3 -count=1 ./internal/mentalmodels/... ./internal/pages/... \
    ./internal/directives/... ./internal/banktemplate/... >"$d/race.log" 2>&1 && ! grep -q '^--- FAIL\|^FAIL' "$d/race.log"; then
    result race pass "go test -race (oracle and integration tags) green on $(grep -c '^ok' "$d/race.log") packages"
  else
    result race fail "log $d/race.log"
  fi
fi

if [ ${#results[@]} -eq 0 ]; then
  echo "phase5b: no gate selected (--only $only)" >&2
  exit 2
fi
jq -s '{gates: ., passed: (map(select(.status == "pass")) | length), failed: (map(select(.status == "fail")) | map(.gate))}' \
  "${results[@]}" >"$out/summary.json"
echo "phase5b: $(jq -r '"\(.passed)/\(.gates | length) gates green\(if (.failed | length) > 0 then ", failed: \(.failed | join(" "))" else "" end)"' "$out/summary.json") (summary $out/summary.json)"
[ "$(jq -r '.failed | length' "$out/summary.json")" = 0 ]
