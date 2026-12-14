#!/usr/bin/env bash
# G2.4 + G2.5 on the private family corpus (plan phase 2 §5, P2.37, MAC-ONLY): bank family rebuilt from its prod
# retain operations, replayed under exact-retain. Scenario, fixtures and run directories are private, so nothing is
# cached and only counts and labels are printed.
#   F02-family-rebuild  prod items with their event dates, recorded against hsfakellm (P2.3)
#   F01-family-rebuild  the same calls without event dates, recorded live with gpt-6-luna (P0.15); the recording
#                       also holds consolidation, which exact-retain turns off
# Per scenario: two Python replays that must be identical, one Go replay, both sending only recorded requests (F02:
# all of them), and the Python-vs-Go compare (dump, responses, requests, per-step SQL), whose differences must all be rows of
# scripts/gate/phase2-replay.accepted.tsv. Misses, extra calls and invariant violations fail the run itself.
#
#   scripts/gate/phase2-private.sh [--only F01,F02] [--keep] [--out DIR]
#
# <out>/summary.json holds counts only. Run directories are removed after a green scenario unless --keep.
set -uo pipefail

root=$(cd "$(dirname "$0")/../.." && pwd)
cd "$root" || exit 1

only='' keep=0 out=runs/phase2-private
while [ $# -gt 0 ]; do
	case "$1" in
	--only) only=$2; shift ;;
	--keep) keep=1 ;;
	--out) out=$2; shift ;;
	*) echo "phase2-private: unknown argument $1" >&2; exit 2 ;;
	esac
	shift
done
unset OPENROUTER_API_KEY

# scenario, scenario file, fixture corpus, which of the recorded requests a replay sends
table='F02-family-rebuild corpus/private/family/F02-family-rebuild.yaml private/family/fake all
F01-family-rebuild corpus/private/family/rebuild.yaml private/family some'
for w in ${only//,/ }; do
	grep -qE "^${w}[- ]" <<<"$table" || { echo "phase2-private: unknown scenario $w" >&2; exit 2; }
done

profile=exact-retain
accepted=scripts/gate/phase2-replay.accepted.tsv
heavy=scripts/harness/heavy.sh
mkdir -p "$out"
/bin/rm -f "$out/summary.json"
bin=$(scripts/harness/build.sh 2>"$out/build.log") || { echo "phase2-private: go build failed (log $out/build.log)" >&2; exit 1; }
hsrun=$bin/hsrun

rules=$(grep -v '^#' "$accepted" | jq -R -s -c '
	split("\n") | map(select(length > 0) | split("\t") | {id: .[0], scenario: .[1], what: .[2], step: .[3], line: .[4]})')
for id in $(jq -r '.[].id' <<<"$rules" | sort -u); do
	grep -qF "| $id |" docs/deviations.md || { echo "phase2-private: $accepted cites $id, not in docs/deviations.md" >&2; exit 1; }
done

# requests <session.jsonl>: the sorted (step, endpoint, key, occurrence) multiset.
requests() { jq -c '[.step, .endpoint, .key, .occurrence]' "$1" | LC_ALL=C sort; }

# rows <final-dump> <table>
rows() { awk 'END {print NR}' "$1/$2.jsonl" 2>/dev/null; }

# result <scenario> <pass|fail> <detail> [counts json]
result() {
	jq -n --arg s "$1" --arg st "$2" --arg d "$3" --argjson c "${4:-null}" \
		'{scenario: $s, status: $st, detail: $d, counts: $c}' >"$out/$1/result.json"
	printf 'phase2-private: %-20s %s  %s\n' "$1" "$2" "$3"
	[ "$2" = pass ]
}

gate() {
	local s=$1 file=$2 corpus=$3 sends=$4 d=$out/$1 rec=recordings/$3/$1 run extra unsent verdict bad total ids counts
	/bin/rm -rf "$d"
	mkdir -p "$d"
	[ -f "$file" ] && [ -f "$rec/session.jsonl" ] || { result "$s" fail "private scenario or fixtures missing"; return; }
	local flags=(--profile "$profile" --mode replay --recordings recordings --corpus "$corpus" --scenario "$file" --drop-pgdata)

	"$heavy" -- "$hsrun" repeat --server python --runs 2 "${flags[@]}" --out "$d/py" >"$d/py.log" 2>&1 ||
		{ result "$s" fail "python control: runs differ, missed or failed (log $d/py.log)"; return; }
	"$hsrun" compare --out "$d/control.json" "$d/py/run-01/$s" "$d/py/run-02/$s" >"$d/control.log" 2>&1
	[ "$(jq -r .identical "$d/control.json" 2>/dev/null)" = true ] ||
		{ result "$s" fail "python control: run-01 and run-02 differ (log $d/control.log)"; return; }
	"$heavy" -- "$hsrun" run --server go --go-bin "$bin/hindsight-api" "${flags[@]}" --out "$d/go" >"$d/go.log" 2>&1 ||
		{ result "$s" fail "go run failed or missed (log $d/go.log)"; return; }
	for run in "$d/py/run-01/$s" "$d/go/$s"; do
		extra=$(comm -13 <(requests "$rec/session.jsonl") <(requests "$run/session.jsonl") | wc -l | tr -d ' ')
		unsent=$(comm -23 <(requests "$rec/session.jsonl") <(requests "$run/session.jsonl") | wc -l | tr -d ' ')
		[ "$extra" = 0 ] && { [ "$sends" = some ] || [ "$unsent" = 0 ]; } ||
			{ result "$s" fail "${run#"$d"/}: $extra requests not in the recording, $unsent recorded ones not sent"; return; }
	done

	"$hsrun" compare --out "$d/compare.json" "$d/py/run-01/$s" "$d/go/$s" >"$d/compare.log" 2>&1
	[ "$(jq -r '"\(.misses // 0) \(.errors // [] | length)"' "$d/compare.json" 2>/dev/null)" = '0 0' ] ||
		{ result "$s" fail "compare failed, or misses or errors in a compared run (log $d/compare.log)"; return; }
	verdict=$(jq -r --arg s "$s" --argjson rules "$rules" '
		[.pairs[0].diffs // [] | .[] | . as $d | $d.lines[] | . as $l
		 | [$rules[] | . as $r | select(($s | test($r.scenario)) and $r.what == $d.what and ($d.step | test($r.step)) and ($l | test($r.line))) | $r.id]]
		| "\(map(select(. == [])) | length) \(length) \(flatten | unique | join(","))"' "$d/compare.json")
	read -r bad total ids <<<"${verdict:-x x}"
	[ "$bad" = 0 ] ||
		{ result "$s" fail "$bad of $total difference lines unaccepted (log $d/compare.log): $(jq -c '[.pairs[0].diffs[] | "\(.what) \(.step)"] | unique' "$d/compare.json")"; return; }

	run=$d/go/$s/final-dump
	counts=$(jq -s 'group_by(.endpoint) | map({key: .[0].endpoint, value: length}) | from_entries | {requests: .}' "$d/go/$s/session.jsonl")
	for t in documents chunks memory_units entities unit_entities memory_links async_operations; do
		counts=$(jq -c --arg t "$t" --argjson n "$(rows "$run" "$t")" '. + {($t): $n}' <<<"$counts")
	done
	result "$s" pass "python control identical; go equal${ids:+ except accepted $ids}; $unsent recorded requests not sent; $counts" "$counts"
	[ "$keep" -eq 1 ] || /bin/rm -rf "$d/py" "$d/go"
}

failed=0
results=()
while read -r s file corpus sends; do
	[ -z "$only" ] || [[ ",$only," == *",$s,"* || ",$only," == *",${s%%-*},"* ]] || continue
	gate "$s" "$file" "$corpus" "$sends" </dev/null || failed=$((failed + 1))
	results+=("$out/$s/result.json")
done <<<"$table"

jq -s '{scenarios: length, passed: (map(select(.status == "pass")) | length),
	failed: (map(select(.status == "fail")) | map(.scenario)), results: .}' "${results[@]}" >"$out/summary.json"
echo "phase2-private: $(jq -r '"\(.passed)/\(.scenarios) scenarios green, \(.failed | length) failed"' "$out/summary.json") (summary $out/summary.json)"
[ "$failed" -eq 0 ]
