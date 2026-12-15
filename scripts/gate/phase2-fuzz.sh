#!/usr/bin/env bash
# G2.2 differential fuzzing and properties (plan phase 2 §5) against tools/pyoracle:
#   oracle  each package's TestOracle* tests, N generated cases per random target (HS_ORACLE_CASES, -oracle.n)
#   fuzz    each FuzzDiff* target of the package, native fuzzing for N executions (-fuzztime Nx)
#   prop    the rapid properties of internal/retain and internal/difflib (-rapid.checks)
#
#   scripts/gate/phase2-fuzz.sh [--execs N] [--cases N] [--checks N] [--only area,...] [--skip oracle,fuzz,prop] [--seed S]
#
# N: --execs 100000 per FuzzDiff target (plan: 1e6 once before the phase closes, 1e4 in CI); --cases defaults to
# --execs, capped per area where one case is an LLM loop, and for prompts-delta (a phase-5 target) at its N of
# 1e5; --checks 10000. A crasher stays in the package's
# testdata/fuzz/. Output in out/phase2-fuzz/: <area>-<step>.log and summary.json. Exit 0 only when every run is green.
set -uo pipefail

root=$(cd "$(dirname "$0")/../.." && pwd)
cd "$root" || exit 1

execs=100000 cases='' checks=10000 only='' skip='' seed=0
while [ $# -gt 0 ]; do
	case "$1" in
	--execs) execs=$2; shift ;;
	--cases) cases=$2; shift ;;
	--checks) checks=$2; shift ;;
	--only) only=",$2,"; shift ;;
	--skip) skip=",$2,"; shift ;;
	--seed) seed=$2; shift ;;
	*) echo "phase2-fuzz: unknown argument $1" >&2; exit 2 ;;
	esac
	shift
done
cases=${cases:-$execs}

# area -> "<package> [max cases]"
areas=(
	"llm ./internal/llm"
	"jsonparse ./internal/llm/jsonparse"
	"jsonschema ./internal/llm/jsonschema"
	"mock ./internal/llm/mock"
	"openaicompat ./internal/llm/openaicompat 2000"
	"anthropic ./internal/llm/anthropic 2000"
	"gemini ./internal/llm/gemini 2000"
	"difflib ./internal/difflib"
	"embeddings ./internal/embeddings"
	"memorydefense ./internal/memorydefense"
	"pyiso ./internal/pyiso"
	"prompts-retain ./internal/prompts/retain"
	"prompts-delta ./internal/prompts/delta 100000"
	"chunking ./internal/retain/chunking"
	"embed ./internal/retain/embed"
	"entities ./internal/retain/entities"
	"extract ./internal/retain/extract 10000"
	"fold ./internal/retain/fold"
	"links ./internal/retain/links"
	"pipeline ./internal/retain/pipeline"
	"split ./internal/retain/split"
)

out=out/phase2-fuzz
/bin/rm -rf "$out"
mkdir -p "$out"
: >"$out/results.jsonl"
heavy=scripts/harness/heavy.sh

selected() { [ -z "$only" ] || [[ $only == *",$1,"* ]]; }
skipped() { [[ $skip == *",$1,"* ]]; }

# record <area> <step> <n> <log> <exit>
record() {
	local st=pass
	[ "$5" -eq 0 ] || st=fail
	jq -n -c --arg a "$1" --arg s "$2" --argjson n "$3" --arg l "$4" --arg st "$st" \
		'{area: $a, step: $s, n: $n, status: $st, log: $l}' >>"$out/results.jsonl"
	printf 'phase2-fuzz: %-14s %-36s %-4s n=%s (log %s)\n' "$1" "$2" "$st" "$3" "$4"
}

for entry in "${areas[@]}"; do
	read -r area pkg cap <<<"$entry"
	selected "$area" || continue
	n=$cases
	[ -z "$cap" ] || [ "$n" -le "$cap" ] || n=$cap
	if ! skipped oracle; then
		log=$out/$area-oracle.log
		HS_ORACLE=1 HS_ORACLE_CASES=$n "$heavy" -- go test -tags oracle -count=1 -timeout 120m -run '^TestOracle' "$pkg" \
			-args -oracle.n="$n" -oracle.seed="$seed" >"$log" 2>&1
		record "$area" oracle "$n" "$log" $?
	fi
	skipped fuzz && continue
	# shellcheck disable=SC2013 # one name per line, no spaces
	for f in $(grep -h '^func FuzzDiff' "${pkg#./}"/*_test.go 2>/dev/null | sed 's/^func \(FuzzDiff[A-Za-z0-9_]*\).*/\1/'); do
		log=$out/$area-$f.log
		"$heavy" -- go test -tags oracle -count=1 -timeout 120m -parallel 4 -run '^$' -fuzz "^$f\$" -fuzztime "${execs}x" "$pkg" >"$log" 2>&1
		record "$area" "$f" "$execs" "$log" $?
	done
done

if ! skipped prop && selected prop; then
	log=$out/prop.log
	# shellcheck disable=SC2046 # package paths have no spaces
	"$heavy" -- go test -count=1 -run 'Prop' $(grep -rl '^func TestProp' --include='*_test.go' internal/retain internal/difflib |
		xargs -n1 dirname | sort -u | sed 's|^|./|') -rapid.checks="$checks" >"$log" 2>&1
	record prop rapid "$checks" "$log" $?
fi

jq -s --arg head "$(git rev-parse HEAD)" --argjson execs "$execs" --argjson cases "$cases" \
	'{gate: "phase2-fuzz", head: $head, execs: $execs, cases: $cases, runs: length,
	  failed: [.[] | select(.status != "pass") | "\(.area)/\(.step)"], results: .}' "$out/results.jsonl" >"$out/summary.json"
echo "phase2-fuzz: $(jq -r '"\(.runs - (.failed | length))/\(.runs) green, failed: \(.failed | join(",") | if . == "" then "none" else . end)"' "$out/summary.json") (summary $out/summary.json)"
[ "$(jq '.runs' "$out/summary.json")" -gt 0 ] && [ "$(jq '.failed | length' "$out/summary.json")" -eq 0 ]
