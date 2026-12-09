#!/usr/bin/env bash
# DF.1 check: every corpus/retain scenario of recordings/retain-gate.tsv replayed under exact-retain-autocons
# (auto-consolidation on, consolidation rows held pending by the harness, H-37). Per scenario: two Python
# replays that must be identical, one Go replay, and a Python-vs-Go compare that must be identical (dumps,
# responses, requests); the consolidation rows of every dump are counted, and a scenario whose Python
# final dump holds facts but no consolidation row fails, so the check cannot pass vacuously. Scenarios of
# scripts/gate/phase2-replay.pending.tsv are reported as pending.
#
#   scripts/gate/df1-autocons.sh [--only R01,R13-append-x1-ru,...] [--keep]
#
# Output in out/df1/: <scenario>/{py,go,control.json,compare.json,result.json} and summary.json.
set -uo pipefail

root=$(cd "$(dirname "$0")/../.." && pwd)
cd "$root" || exit 1

only=''
keep=0
while [ $# -gt 0 ]; do
	case "$1" in
	--only) only=$2; shift ;;
	--keep) keep=1 ;;
	*) echo "df1-autocons: unknown argument $1" >&2; exit 2 ;;
	esac
	shift
done

profile=exact-retain-autocons
registry=recordings/retain-gate.tsv
pending=scripts/gate/phase2-replay.pending.tsv
out=out/df1
bin=runs/df1-autocons-bin
mkdir -p "$out" "$bin"

if ! { go build -o "$bin/hsrun" ./cmd/hsrun && go build -o "$bin/hindsight-api" ./cmd/hindsight-api; } >"$out/build.log" 2>&1; then
	echo "df1-autocons: go build failed (log $out/build.log)" >&2
	exit 1
fi
hsrun=$bin/hsrun

scenarios=()
if [ -n "$only" ]; then
	IFS=, read -r -a want <<<"$only"
	for w in "${want[@]}"; do
		s=$(awk -F'\t' -v w="$w" 'NR > 1 && $2 == "retain" && ($1 == w || index($1, w "-") == 1) {print $1; exit}' "$registry")
		[ -n "$s" ] || { echo "df1-autocons: no retain scenario $w in $registry" >&2; exit 2; }
		scenarios+=("$s")
	done
else
	while IFS= read -r s; do scenarios+=("$s"); done < <(awk -F'\t' 'NR > 1 && $2 == "retain" {print $1}' "$registry")
fi

# result <scenario> <pass|fail|pending> <detail> [consolidation rows]
result() {
	mkdir -p "$out/$1"
	jq -n --arg s "$1" --arg st "$2" --arg d "$3" --argjson n "${4:-null}" \
		'{scenario: $s, status: $st, detail: $d, consolidation_rows: $n}' >"$out/$1/result.json"
	printf 'df1-autocons: %-34s %s  %s\n' "$1" "$2" "$3"
}

# consolidation_rows <dump dir>: the consolidation rows of a dump, one JSON object per line.
consolidation_rows() {
	jq -c 'select(.operation_type == "consolidation")' "$1/async_operations.jsonl"
}

gate() {
	local s=$1 d=$out/$1 n facts
	/bin/rm -rf "$d"
	mkdir -p "$d"
	if awk -F'\t' -v s="$s" '!/^#/ && $1 == s {f = 1} END {exit !f}' "$pending"; then
		result "$s" pending "pending in $pending"
		return 0
	fi
	if ! "$hsrun" repeat --server python --runs 2 --profile "$profile" --mode replay --recordings recordings --drop-pgdata --scenario "$s" --out "$d/py" >"$d/py.log" 2>&1; then
		result "$s" fail "python control: runs differ, missed or failed (log $d/py.log)"
		return 1
	fi
	"$hsrun" compare --out "$d/control.json" "$d/py/run-01/$s" "$d/py/run-02/$s" >"$d/control.log" 2>&1
	if [ "$(jq -r '.identical' "$d/control.json" 2>/dev/null)" != true ]; then
		result "$s" fail "python control: run-01 and run-02 differ (log $d/control.log)"
		return 1
	fi
	if ! "$hsrun" run --server go --go-bin "$bin/hindsight-api" --profile "$profile" --mode replay --recordings recordings --drop-pgdata --scenario "$s" --out "$d/go" >"$d/go.log" 2>&1; then
		result "$s" fail "go run failed or missed (log $d/go.log)"
		return 1
	fi
	"$hsrun" compare --out "$d/compare.json" "$d/py/run-01/$s" "$d/go/$s" >"$d/compare.log" 2>&1
	if [ "$(jq -r '"\(.identical) \(.misses // 0) \(.errors // [] | length)"' "$d/compare.json" 2>/dev/null)" != 'true 0 0' ]; then
		result "$s" fail "python and go differ (log $d/compare.log): $(jq -c '[.pairs[0].diffs // [] | .[] | {step, what}]' "$d/compare.json" 2>/dev/null | head -c 600)"
		return 1
	fi
	n=$(consolidation_rows "$d/py/run-01/$s/final-dump" | wc -l | tr -d ' ')
	facts=$(wc -l <"$d/py/run-01/$s/final-dump/memory_units.jsonl" | tr -d ' ')
	if [ "$n" -eq 0 ] && [ "$facts" -gt 0 ]; then
		result "$s" fail "$facts memory units but no consolidation row in the python final dump" 0
		return 1
	fi
	result "$s" pass "python control identical; go identical; $n consolidation row(s), $facts memory unit(s)" "$n"
	[ "$keep" -eq 1 ] || /bin/rm -rf "$d/py" "$d/go"
}

failed=0
for s in "${scenarios[@]}"; do
	gate "$s" || failed=$((failed + 1))
done

results=()
for s in "${scenarios[@]}"; do results+=("$out/$s/result.json"); done
jq -s --arg p "$profile" '{profile: $p, scenarios: length, passed: (map(select(.status == "pass")) | length),
	failed: (map(select(.status == "fail")) | map(.scenario)),
	pending: (map(select(.status == "pending")) | map(.scenario)),
	consolidation_rows: (map(.consolidation_rows // 0) | add), results: .}' "${results[@]}" >"$out/summary.json"
echo "df1-autocons: $(jq -r '"\(.passed)/\(.scenarios) scenarios green, \(.failed | length) failed, \(.pending | length) pending, \(.consolidation_rows) consolidation rows"' "$out/summary.json") (summary $out/summary.json)"
[ "$failed" -eq 0 ]
