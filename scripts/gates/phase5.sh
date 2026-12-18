#!/usr/bin/env bash
# Phase-5 gates (plan phase 5 §5, P5.35): reflect, mental models, pages, directives, bank templates, MCP.
#   G5.1   goldens: reflect and delta prompts, tool definitions, CallWithTools bodies, MCP catalog
#   G5.2   oracles at the plan's N: phase5a.sh --only G5.2 and scripts/p5/oracle.sh; no ulp_allow.txt in their packages
#   G5.3   phase5a.sh --only G5.3: strict replay R01..R21 S20 N02, invariants after every step; no pending scenario
#          (--private, MAC-ONLY: the private cassette N04 too)
#   G5.4   phase5b.sh --only G5.4: strict replay M01..M16 N03, invariants after every step, correction classes
#   G5.5   phase5b.sh --only G5.5, httpdiff of reflect and preview-reflect; specdiff over the observations
#   G5.6   scripts/p5/systest.sh --runs 2 --strict: the system tests in harness/systest/scope.yaml
#   G5.7   scripts/p5/sdk.sh on Python and on Go: the four reference SDKs
#   G5.8   mcpdiff (default and audit profile), the MCP e2e tests, system test 114, the ported MCP unit tests
#   G5.9   phase5b.sh --only G5.9; in this pass's G5.6 Go violates only the rows of scripts/p5/invariants-python.accepted.tsv
#   G5.10  make lint; go test -race ./...
#   G5.11  scripts/p5/prodmode.sh: the scenarios in production mode
#
#   scripts/gates/phase5.sh [--twice] [--private] [--only G5.1,...] [--oracle-n N] [--jobs 1|2] [--out DIR] [--keep]
#
# --twice runs every gate a second time and compares the two summaries. HS_NO_CACHE=1 turns the result caches off
# (acceptance runs). --oracle-n is a quick pass, not the plan's gate. --jobs 2 runs two lanes at once. One phase5.sh at
# a time: some checks write fixed directories under runs/.
# Output: DIR/pass-<n>/<gate>.{log,json} and <gate>/ (default DIR runs/p5/gate), runs/p5/gate-summary.json.
# Exit 0 only if every selected gate is green in every pass, the summaries are equal and HEAD did not move.
set -uo pipefail
root=$(cd "$(dirname "$0")/../.." && pwd)
cd "$root" || exit 1

only='' passes=1 private=0 oracle_n='' jobs=1 out=runs/p5/gate keep=0
while [ $# -gt 0 ]; do
  case $1 in
  --twice) passes=2 ;;
  --private) private=1 ;;
  --only) only=",$2,"; shift ;;
  --oracle-n) oracle_n=$2; shift ;;
  --jobs) jobs=$2; shift ;;
  --out) out=$2; shift ;;
  --keep) keep=1 ;;
  *) echo "phase5: unknown argument $1" >&2; exit 2 ;;
  esac
  shift
done
case $jobs in 1 | 2) ;; *) echo "phase5: --jobs is 1 or 2" >&2; exit 2 ;; esac
heavy=scripts/harness/heavy.sh
summary=runs/p5/gate-summary.json
lane1=(G5.10 G5.1 G5.2)
lane2=(G5.3 G5.4 G5.5 G5.6 G5.9 G5.7 G5.8 G5.11)
/bin/rm -rf "$out" "$summary"
mkdir -p "$out" "$(dirname "$summary")"
HS_BIN_DIR=$(scripts/harness/build.sh 2>"$out/build.log") || { echo "phase5: go build failed (log $out/build.log)" >&2; exit 1; }
export HS_BIN_DIR
bin=$HS_BIN_DIR
keepflag=() oracleflag=()
[ "$keep" -eq 0 ] || keepflag=(--keep)
[ -z "$oracle_n" ] || oracleflag=(--oracle-n "$oracle_n")

# Each gate function runs in a subshell with its own directory $d, writes its verdict line to $d.detail and returns
# non-zero when it is red. The detail must be the same in every green pass.
detail() { echo "$*" >"$d.detail"; }
subdetail() { jq -r --arg g "$2" '.gates[] | select(.gate == $g) | .detail' "$1/summary.json"; }

g_G5.1() {
  "$heavy" -- go test -count=1 -v -run 'Golden|Catalog' ./internal/prompts/reflect/... ./internal/prompts/delta/... \
    ./internal/llm/toolschema/... ./internal/mcp/catalog/... ./internal/llm >"$d/test.log" 2>&1 || { tail -30 "$d/test.log"; return 1; }
  detail "$(grep -c '^--- PASS' "$d/test.log") golden and catalog tests"
}

g_G5.2() {
  local rc=0 allow
  scripts/gates/phase5a.sh --only G5.2 --out "$d/5a" ${oracleflag[@]+"${oracleflag[@]}"} ${keepflag[@]+"${keepflag[@]}"} || rc=1
  scripts/p5/oracle.sh --out "$d/5bc" ${oracleflag[@]+"${oracleflag[@]}"} || rc=1
  allow=$(find internal/doc internal/prompts internal/reflect internal/llm internal/mcp internal/pages internal/directives \
    internal/mentalmodels internal/banktemplate internal/difflib internal/memorydefense -name 'ulp_allow*' -size +0)
  [ -z "$allow" ] || { echo "phase5: ULP allowances: $allow"; rc=1; }
  [ $rc -eq 0 ] || return 1
  detail "$(cat "$d/5a/G5.2/oracle.txt" "$d/5bc/oracle.txt" | wc -l | tr -d ' ') oracle runs, 0 mismatches, no ULP allowance${oracle_n:+ (N overridden to $oracle_n)}"
}

g_G5.3() {
  local flags=()
  [ "$private" -eq 0 ] || flags=(--private)
  grep -v '^#' scripts/gates/phase5a.pending.tsv | grep -q . && { echo "phase5: scripts/gates/phase5a.pending.tsv is not empty"; return 1; }
  scripts/gates/phase5a.sh --only G5.3 --out "$d/5a" ${flags[@]+"${flags[@]}"} ${keepflag[@]+"${keepflag[@]}"} || return 1
  detail "$(subdetail "$d/5a" G5.3)$([ "$private" -eq 0 ] || echo "; $(subdetail "$d/5a" G5.3p)")"
}

g_G5.4() {
  scripts/gates/phase5b.sh --only G5.4 --out "$d/5b" ${keepflag[@]+"${keepflag[@]}"} || return 1
  detail "$(subdetail "$d/5b" G5.4)"
}

g_G5.5() {
  local rc=0 c
  scripts/gates/phase5b.sh --only G5.5 --out "$d/5b" ${keepflag[@]+"${keepflag[@]}"} || rc=1
  for c in reflect preview-reflect; do
    "$heavy" -- "$bin/hsrun" pair --profile p1-ref --server python,go --go-bin "$bin/hindsight-api" --out "$d/$c" -- \
      "$bin/httpdiff" -corpus "testdata/http/$c.jsonl" -out "$d/$c/httpdiff" >"$d/$c.log" 2>&1 || { rc=1; echo "phase5: httpdiff $c failed (log $d/$c.log)"; }
    grep '^httpdiff:' "$d/$c.log" | tail -1
    go run ./tools/specdiff -observed "$d/$c/httpdiff" -out "$d/$c/specdiff.json" >"$d/$c-specdiff.log" 2>&1 || { rc=1; echo "phase5: specdiff $c failed (log $d/$c-specdiff.log)"; }
  done
  [ $rc -eq 0 ] || return 1
  detail "$(subdetail "$d/5b" G5.5); reflect and preview-reflect: $(cat "$d"/{reflect,preview-reflect}/httpdiff/observations.jsonl | wc -l | tr -d ' ') observations, 0 differing"
}

g_G5.6() {
  local rc=0
  "$heavy" -- scripts/p5/systest.sh --runs 2 --strict --label phase5 || rc=1
  cp runs/p5/systest-phase5.txt runs/p5/stublog-phase5.txt runs/systest/phase5-{1,2}.invariants.jsonl "$d/" || rc=1
  [ $rc -eq 0 ] || return 1
  detail "$(grep 'Go runs: required' "$d/systest-phase5.txt")"
}

g_G5.7() {
  local s
  for s in python go; do "$heavy" -- scripts/p5/sdk.sh --server $s --out "$d/$s" || return 1; done
  detail "passed on Python and on Go: $(jq -r '.suites | to_entries | map("\(.key) \(.value.passed | length)") | join(", ")' baselines/python-1.3.0/sdk.json)"
}

g_G5.8() {
  local rc=0 p
  for p in default audit; do "$heavy" -- scripts/p5/mcpdiff.sh --profile $p --out "$d/mcpdiff-$p" || rc=1; done
  jq -es 'all(.pending == [])' "$d"/mcpdiff-*/*/summary.json >/dev/null || { echo "phase5: mcpdiff has pending calls"; rc=1; }
  "$heavy" -- scripts/p5/mcp-e2e.sh --out "$d/e2e" || rc=1
  "$heavy" -- scripts/p5/mcp-systest.sh --runs 2 || rc=1
  "$heavy" -- scripts/p5/mcp-ported-count.sh >"$d/ported.txt" || rc=1
  cat "$d/ported.txt"
  [ $rc -eq 0 ] || return 1
  detail "mcpdiff $(jq -s 'map(.calls) | add' "$d"/mcpdiff-*/*/summary.json) calls, 0 differences; e2e 4/4 on both; test 114 as on Python; $(head -1 "$d/ported.txt")"
}

g_G5.9() {
  local run
  scripts/gates/phase5b.sh --only G5.9 --out "$d/5b" ${keepflag[@]+"${keepflag[@]}"} || return 1
  for run in 1 2; do
    python3 -I scripts/p5/systest_invariants.py "$pass/G5.6/phase5-$run.invariants.jsonl" || return 1
  done
  detail "$(subdetail "$d/5b" G5.9); system tests on Go: no violation outside the rows accepted on Python"
}

g_G5.10() {
  local rc=0
  "$heavy" -- make lint || rc=1
  "$heavy" -- go test -race -p 3 -count=1 ./... >"$d/race.log" 2>&1 || { rc=1; grep -E '^(--- FAIL|FAIL|panic)' "$d/race.log"; }
  [ $rc -eq 0 ] || return 1
  detail "golangci-lint 0 issues; go test -race green on $(grep -c '^ok' "$d/race.log") packages"
}

g_G5.11() {
  "$heavy" -- scripts/p5/prodmode.sh --out "$d/prodmode" ${keepflag[@]+"${keepflag[@]}"} || return 1
  detail "$(jq -r '"\(.scenarios | length) scenarios: equal operation outcomes and stub steps, invariants empty"' "$d/prodmode/compare.json")"
}

run_gate() {
  local g=$1 start st status
  [ -z "$only" ] || [[ $only == *",$g,"* ]] || return 0
  d=$pass/$g
  mkdir -p "$d"
  start=$(date +%s)
  echo "phase5: pass $n: $g started $(date '+%H:%M:%S')"
  ("g_$g") >"$d.log" 2>&1
  st=$?
  status=pass
  if [ $st -ne 0 ] || [ ! -s "$d.detail" ]; then
    status=fail
    echo "failed (log $d.log)" >"$d.detail"
  fi
  jq -n --arg g "$g" --arg s $status --arg d "$(cat "$d.detail")" --argjson sec $(($(date +%s) - start)) \
    '{gate: $g, status: $s, detail: $d, seconds: $sec}' >"$d.json"
  printf 'phase5: pass %s: %-6s %s  %s (%ss)\n' "$n" "$g" $status "$(cat "$d.detail")" $(($(date +%s) - start))
}
lane() { for g in "$@"; do run_gate "$g"; done; }

commit=$(git rev-parse HEAD)
dirty=$(git status --porcelain --untracked-files=no | wc -l | tr -d ' ')
cache=on
[ "${HS_NO_CACHE:-0}" != 1 ] || cache=off
echo "phase5: $commit ($dirty modified tracked files), passes $passes, jobs $jobs, caches $cache, output $out"
runs=()
for n in $(seq $passes); do
  pass=$out/pass-$n
  mkdir -p "$pass"
  started=$(date -u +%Y-%m-%dT%H:%M:%SZ)
  if [ "$jobs" -eq 2 ]; then
    lane "${lane1[@]}" &
    lane "${lane2[@]}" &
    wait
  else
    lane "${lane1[@]}" "${lane2[@]}"
  fi
  results=()
  for g in G5.1 G5.2 G5.3 G5.4 G5.5 G5.6 G5.7 G5.8 G5.9 G5.10 G5.11; do [ ! -f "$pass/$g.json" ] || results+=("$pass/$g.json"); done
  [ ${#results[@]} -gt 0 ] || { echo "phase5: no gate selected" >&2; exit 2; }
  jq -s --arg s "$started" --arg e "$(date -u +%Y-%m-%dT%H:%M:%SZ)" \
    '{started: $s, ended: $e, seconds: (map({(.gate): .seconds}) | add), gates: map(del(.seconds))}' "${results[@]}" >"$pass/summary.json"
  runs+=("$pass/summary.json")
done
jq -s --arg c "$commit" --arg c2 "$(git rev-parse HEAD)" --argjson dirty "$dirty" --arg cache "$cache" --arg only "$only" \
  --argjson dirty2 "$(git status --porcelain --untracked-files=no | wc -l | tr -d ' ')" \
  --argjson private "$([ "$private" -eq 1 ] && echo true || echo false)" --arg n "$oracle_n" \
  '{commit: $c, commit_at_end: $c2, modified_tracked_files: $dirty, modified_tracked_files_at_end: $dirty2, caches: $cache,
    private: $private, only: (if $only == "" then null else $only end), oracle_n_override: (if $n == "" then null else ($n | tonumber) end),
    passes: ., failed: ([.[].gates[] | select(.status != "pass") | .gate] | unique), equal: (map(.gates) | unique | length == 1)}' \
  "${runs[@]}" >"$summary"
echo "phase5: $(jq -r '"\(.passes | length) pass(es) of \(.passes[0].gates | length) gates, failed: \(if .failed == [] then "none" else .failed | join(" ") end); summaries equal: \(.equal)"' "$summary") (summary $summary)"
jq -e '.failed == [] and .equal and .commit == .commit_at_end' "$summary" >/dev/null
