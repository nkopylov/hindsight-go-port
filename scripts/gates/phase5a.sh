#!/usr/bin/env bash
# Milestone-5A gate (plan phase 5 §5, task P5.15): G5.1-G5.3 for reflect plus G5.10 narrowed to
# ./internal/{llm,prompts,reflect,doc}/... and the module packages they import.
#   G5.1  goldens: reflect prompts (F.*), reflect tool definitions, CallWithTools request bodies
#   G5.2  differential fuzzing: every TestOracle of the 5A tasks at the plan's N (1e6 doc, present; 1e5 others)
#   G5.3  strict replay R01..R21 S20 N02, Python and Go, hsrun compare green, invariants after every step. A scenario listed in
#         scripts/gates/phase5a.pending.tsv waits for a later task; it must instead pass in the D14 hybrid
#         topology (hsrun --server hybrid) with no difference from Python but the doubled startup probes (H-38).
#         A pending scenario whose Go replay turns green fails the gate until its row is removed. A scenario listed
#         for this platform in scripts/gates/phase5a.platform.tsv is first recorded again with Python against its
#         scripted stub, and both servers replay that cassette.
#   G5.10 golangci-lint and go test -race on the narrowed package set
#   G5.3p (--private, P5.15m, MAC-ONLY) strict replay of the private cassette N04 (reflect ru/de on bank family,
#         recorded by scripts/p5/record-private.sh, never committed), Python and Go: hsrun compare green, 0 misses.
#         Prints counts only.
# Then runs/p5/recording-cost.json (scripts/p5/recording-cost.sh) is written.
#
#   scripts/gates/phase5a.sh [--only G5.1,G5.3] [--private] [--oracle-n N] [--out DIR] [--keep]
# --oracle-n replaces every oracle N (a quick pass; the summary records it and the gate is then not the plan's).
# Output: DIR/<gate>/ and DIR/summary.json, DIR default runs/p5/gate-5a.
set -uo pipefail
root=$(cd "$(dirname "$0")/../.." && pwd)
cd "$root" || exit 1
# shellcheck source=scripts/harness/runcache-lib.sh
. scripts/harness/runcache-lib.sh # Python (INF.2) and Go (INF.4) results from the cache; HS_NO_CACHE=1 off, HS_CACHE_VERIFY=N rechecks N

only='G5.1,G5.2,G5.3,G5.10'
oracle_n=''
keep=0
private=0
out=runs/p5/gate-5a
while [ $# -gt 0 ]; do
  case "$1" in
  --only) only=$2; shift ;;
  --oracle-n) oracle_n=$2; shift ;;
  --out) out=$2; shift ;;
  --keep) keep=1 ;;
  --private) private=1 ;;
  *) echo "phase5a: unknown argument $1" >&2; exit 2 ;;
  esac
  shift
done
[ "$private" -eq 0 ] || only="$only,G5.3p"
want() { [[ ",$only," == *",$1,"* ]]; }

bin=$out/bin
pending=scripts/gates/phase5a.pending.tsv
platform=scripts/gates/phase5a.platform.tsv
os=$(uname -s | tr '[:upper:]' '[:lower:]')
heavy=scripts/harness/heavy.sh
gotest=("$heavy" -- go test -p 3 -count=1)
mkdir -p "$out" "$bin"
results=()

# result <gate> <pass|fail> <detail>
result() {
  jq -n --arg g "$1" --arg s "$2" --arg d "$3" '{gate: $g, status: $s, detail: $d}' >"$out/$1.json"
  results+=("$out/$1.json")
  printf 'phase5a: %-6s %s  %s\n' "$1" "$2" "$3"
}

if ! bin=$(scripts/harness/build.sh 2>"$out/build.log"); then
  echo "phase5a: go build failed (log $out/build.log)" >&2
  exit 1
fi
hsrun=$bin/hsrun

if want G5.1; then
  d=$out/G5.1
  mkdir -p "$d"
  if "${gotest[@]}" ./internal/prompts/reflect/... ./internal/llm/toolschema/... ./internal/llm -run 'Golden|Catalog' -v >"$d/test.log" 2>&1; then
    result G5.1 pass "$(grep -c -- '^--- PASS' "$d/test.log") golden tests (reflect prompts, tool definitions, CallWithTools bodies)"
  else
    result G5.1 fail "golden tests failed (log $d/test.log)"
  fi
fi

if want G5.2; then
  d=$out/G5.2
  mkdir -p "$d"
  bad=()
  # oracle <task> <tags> <N or -> <run pattern> <packages...>
  oracle() {
    local task=$1 tags=$2 n=$3 run=$4 log
    shift 4
    log=$d/$task-$(basename "$1").log
    local args=(-tags "$tags" -timeout 6h -v -run "$run" "$@")
    [ "$n" = - ] || args+=(-oracle.n="${oracle_n:-$n}")
    if HS_ORACLE=1 "${gotest[@]}" "${args[@]}" >"$log" 2>&1 && ! grep -q -- '--- SKIP: TestOracle' "$log"; then
      echo "$task $* $run: ok ($(grep -m1 -o -- '^--- PASS: [^ ]* ([0-9.]*s)' "$log"))" >>"$d/oracle.txt"
    else
      bad+=("$task $*")
      echo "$task $* $run: FAILED or skipped (log $log)" >>"$d/oracle.txt"
    fi
  }
  : >"$d/oracle.txt"
  oracle P5.3 oracle 100000 'TestOracle' ./internal/llm/toolschema
  oracle P5.4 oracle 1000000 'TestOracle/(Split|Render|Canonical|FromSections|Promote|Dump)' ./internal/doc
  oracle P5.7 oracle 100000 'TestOracle' ./internal/pages/markdown ./internal/mentalmodels/refreshtypes
  oracle P5.8 oracle 100000 'TestOracle' ./internal/prompts/reflect
  oracle P5.10 oracle 1000000 'TestOracle' ./internal/reflect/present
  if P5_TOOLS_SNAPSHOT=$d/tools-snapshot HSRUN=$hsrun "$heavy" -- scripts/p5/tools-snapshot.sh >"$d/tools-snapshot.log" 2>&1; then
    HS_P5_TOOLS_SNAPSHOT=$PWD/$d/tools-snapshot oracle P5.11 'oracle integration' - 'TestOracleOnSnapshot' ./internal/reflect/tools
  else
    bad+=("P5.11 tools-snapshot")
    echo "P5.11 tools-snapshot.sh FAILED (log $d/tools-snapshot.log)" >>"$d/oracle.txt"
  fi
  oracle P5.13 oracle 100000 'TestOracle/StructuredResponse' ./internal/llm/jsonschema
  oracle P5.13 oracle 100000 'TestOracleStructuredOutput' ./internal/reflect
  oracle P5.16 'oracle integration' 500 'TestOracleList' ./internal/directives
  oracle P5.17 oracle 100000 'TestOracle/(ScopeTrigger|StaleScope|PageRowsInTagScope)' ./internal/mentalmodels
  [ "$keep" -eq 1 ] || /bin/rm -rf "$d/tools-snapshot"
  if [ ${#bad[@]} -eq 0 ]; then
    result G5.2 pass "$(wc -l <"$d/oracle.txt" | tr -d ' ') oracle runs, 0 mismatches${oracle_n:+ (N overridden to $oracle_n)}"
  else
    result G5.2 fail "${#bad[@]} oracle runs failed: ${bad[*]} (see $d/oracle.txt)"
  fi
fi

if want G5.3; then
  d=$out/G5.3
  /bin/rm -rf "$d"
  mkdir -p "$d"
  ids=(R01 R02 R03 R04 R05 R06 R07 R08 R09 R10 R11 R12 R13 R14 R15 R16 R17 R18 R19 R20 R21 S20 N02)
  : >"$d/replay.txt"
  runcache_pick "${ids[@]}"
  failed=()
  pend=()
  rerec=()
  for id in "${ids[@]}"; do
    if ls corpus/p5/"$id"-*.yaml >/dev/null 2>&1; then
      scen=$(basename "$(ls corpus/p5/"$id"-*.yaml)" .yaml)
      rec=testdata/cassettes
    else
      scen=$(basename "$(ls corpus/synthetic/"$id"-*.yaml)" .yaml)
      rec=recordings
    fi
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
    reason=$(awk -F'\t' -v s="$id" '!/^#/ && $1 == s {print $2 ": " $3}' "$pending")
    run() { rc_flags=(); case $1 in python | go) runcache_flags "$id" ;; hybrid) runcache_hybrid_flags "$id" ;; esac; "$heavy" -- "$hsrun" run --server "$1" --go-bin "$bin/hindsight-api" --front-bin "$bin/hsfront" --profile exact \
      --mode replay --recordings "$rec" --invariants-each-step --scenario "$scen" --out "$d/$1" --drop-pgdata ${rc_flags[@]+"${rc_flags[@]}"} >"$d/$1-$scen.log" 2>&1; }
    run python || { failed+=("$id"); echo "$scen: FAILED python replay (log $d/python-$scen.log)" >>"$d/replay.txt"; continue; }
    go_green=0
    run go && "$hsrun" compare "$d/python/$scen" "$d/go/$scen" >"$d/compare-go-$scen.log" 2>&1 && go_green=1
    if [ -z "$reason" ]; then
      if [ $go_green = 1 ]; then
        echo "$scen: green${row:+ on the cassette recorded on $os ($row)}" >>"$d/replay.txt"
      else
        failed+=("$id")
        echo "$scen: FAILED go replay or compare (logs $d/go-$scen.log, $d/compare-go-$scen.log)" >>"$d/replay.txt"
      fi
      continue
    fi
    if [ $go_green = 1 ]; then
      failed+=("$id")
      echo "$scen: Go replay is green now: drop its row from $pending" >>"$d/replay.txt"
      continue
    fi
    if ! run hybrid; then
      failed+=("$id")
      echo "$scen: pending ($reason), FAILED hybrid replay (log $d/hybrid-$scen.log)" >>"$d/replay.txt"
      continue
    fi
    "$hsrun" compare --out "$d/compare-hybrid-$scen.json" "$d/python/$scen" "$d/hybrid/$scen" >"$d/compare-hybrid-$scen.log" 2>&1
    extra=$(jq -r '.pairs[0].diffs // [] | .[] | . as $x | $x.lines[] | select(($x.step == "startup" and $x.what == "requests"
        and (capture(": (?<a>[0-9]+) vs (?<b>[0-9]+)$") // {a: "0", b: "1"} | (.b | tonumber) == 2 * (.a | tonumber))) | not)
        | "\($x.step) [\($x.what)] \(.)"' "$d/compare-hybrid-$scen.json" 2>/dev/null) || extra='compare report unreadable'
    if [ -s "$d/compare-hybrid-$scen.json" ] && [ -z "$extra" ] &&
      [ "$(jq -r '.misses // 0' "$d/compare-hybrid-$scen.json")" = 0 ]; then
      pend+=("$id")
      echo "$scen: pending ($reason); hybrid green (python worker: $(jq -r '[.rows[] | select(.worker == "python") | "\(.operation_type)/\(.status) x\(.n)"] | join(", ")' "$d/hybrid/$scen/hybrid-workers.json"))" >>"$d/replay.txt"
    else
      failed+=("$id")
      echo "$scen: pending ($reason), hybrid differs from python (log $d/compare-hybrid-$scen.log): $(head -c 400 <<<"$extra")" >>"$d/replay.txt"
    fi
  done
  cat "$d/replay.txt"
  if [ ${#failed[@]} -eq 0 ]; then
    result G5.3 pass "$((${#ids[@]} - ${#pend[@]})) green on Go, ${#pend[@]} pending and green in the hybrid (${pend[*]-none})$([ ${#rerec[@]} -eq 0 ] || echo "; recorded again on $os: ${rerec[*]}")"
  else
    result G5.3 fail "failed: ${failed[*]} (see $d/replay.txt)"
  fi
  [ "$keep" -eq 1 ] || /bin/rm -rf "$d/python" "$d/go" "$d/hybrid" "$d/cassettes" "$d/record"
fi

if want G5.3p; then
  d=$out/G5.3p
  /bin/rm -rf "$d"
  mkdir -p "$d"
  scen=N04-family-reflect-ru-de
  scenfile=corpus/private/family/$scen.yaml
  session=recordings/private/family/p5/$scen/session.jsonl
  if [ ! -f "$scenfile" ] || [ ! -f "$session" ]; then
    result G5.3p fail "no private cassette $scen (scripts/p5/record-private.sh --fetch)"
  else
    prun() { "$heavy" -- "$hsrun" run --server "$1" --go-bin "$bin/hindsight-api" --profile exact --mode replay --recordings recordings \
      --invariants-each-step --scenario "$scenfile" --out "$d/$1" --drop-pgdata >"$d/$1.log" 2>&1; }
    fixtures=$(jq -s -r '"\(map(select(.endpoint == "chat")) | length) chat, \(map(select(.endpoint == "embeddings")) | length) embedding requests"' "$session")
    if ! prun python; then
      result G5.3p fail "$scen: Python replay failed (log $d/python.log)"
    elif ! prun go; then
      result G5.3p fail "$scen: Go replay failed (log $d/go.log)"
    elif "$hsrun" compare --out "$d/compare.json" "$d/python/$scen" "$d/go/$scen" >"$d/compare.log" 2>&1 &&
      [ "$(jq -r '.misses // 0' "$d/compare.json")" = 0 ]; then
      result G5.3p pass "$scen: Python and Go replays equal, 0 misses ($fixtures)"
    else
      result G5.3p fail "$scen: Python vs Go: $(jq -r '"\(.misses // 0) misses, \([.pairs[0].diffs // [] | .[] | .lines | length] | add // 0) difference lines"' "$d/compare.json" 2>/dev/null) (log $d/compare.log)"
    fi
  fi
  # private run data: removed after a pass, otherwise only the server runs
  if [ "$keep" -eq 0 ]; then
    if [ "$(jq -r .status "$out/G5.3p.json")" = pass ]; then /bin/rm -rf "$d"; else /bin/rm -rf "$d/python" "$d/go"; fi
  fi
fi

if want G5.10; then
  d=$out/G5.10
  mkdir -p "$d"
  pkgs=$(go list -deps ./internal/llm/... ./internal/prompts/... ./internal/reflect/... ./internal/doc/... |
    sed -n 's|^github.com/nkopylov/hindsight-go-port/|./|p' | sort)
  echo "$pkgs" >"$d/packages.txt"
  lint_ok=1
  [ -x bin/golangci-lint ] || make -s "$PWD/bin/golangci-lint" >"$d/lint-install.log" 2>&1
  # shellcheck disable=SC2086
  "$heavy" -- bin/golangci-lint run $pkgs >"$d/lint.log" 2>&1 || lint_ok=0
  # shellcheck disable=SC2086
  "$heavy" -- bin/golangci-lint run --build-tags 'oracle integration' $pkgs >>"$d/lint.log" 2>&1 || lint_ok=0
  ! grep -q 'level=error' "$d/lint.log" || lint_ok=0
  race_ok=1
  # shellcheck disable=SC2086
  "${gotest[@]}" -race $pkgs >"$d/race.log" 2>&1 || race_ok=0
  n=$(wc -l <"$d/packages.txt" | tr -d ' ')
  if [ $lint_ok = 1 ] && [ $race_ok = 1 ]; then
    result G5.10 pass "golangci-lint (default and oracle+integration tags) and go test -race green on $n packages"
  else
    result G5.10 fail "lint $([ $lint_ok = 1 ] && echo ok || echo FAILED) (log $d/lint.log), race $([ $race_ok = 1 ] && echo ok || echo FAILED) (log $d/race.log)"
  fi
fi

P5_COST_OUT=runs/p5/recording-cost.json scripts/p5/recording-cost.sh >"$out/recording-cost.log" 2>&1 && tail -1 "$out/recording-cost.log"

if [ ${#results[@]} -eq 0 ]; then
  echo "phase5a: no gate selected (--only $only)" >&2
  exit 2
fi
jq -s --arg n "$oracle_n" '{gates: ., passed: (map(select(.status == "pass")) | length),
  failed: (map(select(.status == "fail")) | map(.gate)), oracle_n_override: (if $n == "" then null else ($n | tonumber) end)}' \
  "${results[@]}" >"$out/summary.json"
echo "phase5a: $(jq -r '"\(.passed)/\(.gates | length) gates green\(if (.failed | length) > 0 then ", failed: \(.failed | join(" "))" else "" end)"' "$out/summary.json") (summary $out/summary.json)"
[ "$(jq -r '.failed | length' "$out/summary.json")" = 0 ]
