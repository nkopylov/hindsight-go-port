#!/usr/bin/env bash
# G5.2 (plan phase 5 §5), the packages of milestones 5B and 5C: every TestOracle that scripts/gates/phase5a.sh --only
# G5.2 does not run, at the plan's N (1e6 doc, 2e5 mcp/args, 5e4 banktemplate, 1e5 the rest).
#   scripts/p5/oracle.sh [--oracle-n N] [--out DIR]       (--oracle-n replaces every N: a quick pass)
# Output: DIR/<task>-<package>.log, DIR/oracle.txt (default DIR runs/p5/oracle). Exit 0 only when all are green.
set -uo pipefail
root=$(cd "$(dirname "$0")/../.." && pwd)
cd "$root" || exit 1
out=runs/p5/oracle override=''
while [ $# -gt 0 ]; do
  case $1 in
  --oracle-n) override=$2; shift ;;
  --out) out=$2; shift ;;
  *) echo "oracle: unknown argument $1" >&2; exit 2 ;;
  esac
  shift
done
mkdir -p "$out"
: >"$out/oracle.txt"
bad=0
# oracle <task> <N> <run pattern> <package>
oracle() {
  local log n=${override:-$2}
  log=$out/$1-$(tr / - <<<"$4").log
  if HS_ORACLE=1 scripts/harness/heavy.sh -- go test -p 3 -count=1 -tags oracle -timeout 6h -v -run "$3" "./internal/$4" -oracle.n="$n" >"$log" 2>&1 &&
    grep -q -- '^--- PASS: TestOracle' "$log" && ! grep -q -- '--- SKIP: TestOracle' "$log" && ! grep -qE ' [1-9][0-9]* mismatches' "$log"; then
    echo "$1 $4 $3 (N $n): ok" | tee -a "$out/oracle.txt"
  else
    bad=$((bad + 1))
    echo "$1 $4 $3 (N $n): FAILED or skipped (log $log)" | tee -a "$out/oracle.txt"
  fi
}
oracle P5.5 1000000 '^TestOracleDelta$' doc
oracle P5.6 1000000 '^TestOracleRetractions$' doc
oracle P5.9 100000 '^TestOracle$' prompts/delta
oracle P5.17 100000 '^TestOracle$/^MergeTrigger$' mentalmodels
oracle P5.18 100000 '^TestOracle$' mentalmodels/refresh
oracle P5.19 100000 '^TestOracle$/^UnifiedDiff$' difflib
oracle P5.20 100000 '^TestOracle$' pages
oracle P5.21 50000 '^TestOracle$' banktemplate
oracle P5.24 200000 '^TestOracle$' mcp/args
oracle P5.26 100000 '^TestOracle(Encode|MM)$' mcp/tools
oracle P5.32 1000000 '^TestOracle$' memorydefense
oracle P5.32b 100000 '^TestOracleBinding$' httpapi/binding
echo "oracle: $(wc -l <"$out/oracle.txt" | tr -d ' ') runs, $bad failed"
[ $bad -eq 0 ]
