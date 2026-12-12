#!/usr/bin/env bash
# G2.3 mock gate (plan phase 2 §5): every corpus/retain scenario under exact-retain-mock (MockLLM in
# process, devstub lexical embeddings), no keys. Per scenario: two Python runs that must be identical
# (dump, responses, requests and per-step SQL), one Go run, and the Python-vs-Go compare, whose
# differences must all be accepted rows of scripts/gate/phase2-mock.accepted.tsv. Invariant
# violations fail the run itself (the invariants step of each scenario). Scenarios listed in
# scripts/gate/phase2-mock.pending.tsv are outside G2-prod and are reported as pending; --full runs them.
#
#   scripts/gate/phase2-mock.sh [--full] [--only R01,R13-append-x1-ru,...] [--out DIR] [--keep]
#
# Binaries come from scripts/harness/build.sh (HS_BIN_DIR passes explicit ones).
# Output in out/mock/ (or --out): <scenario>/{py,go,control.json,compare.json,result.json} and summary.json.
# Run directories are removed after a green scenario unless --keep. Exit 0 only when every scenario
# run is green.
set -uo pipefail

root=$(cd "$(dirname "$0")/../.." && pwd)
cd "$root" || exit 1
# shellcheck source=scripts/harness/runcache-lib.sh
. scripts/harness/runcache-lib.sh # Python (INF.2) and Go (INF.4) results from the cache; HS_NO_CACHE=1 off, HS_CACHE_VERIFY=N rechecks N

only=''
keep=0
full=0
out=out/mock
while [ $# -gt 0 ]; do
	case "$1" in
	--only) only=$2; shift ;;
	--out) out=$2; shift ;;
	--keep) keep=1 ;;
	--full) full=1 ;;
	*) echo "phase2-mock: unknown argument $1" >&2; exit 2 ;;
	esac
	shift
done

profile=exact-retain-mock
heavy=scripts/harness/heavy.sh
accepted=scripts/gate/phase2-mock.accepted.tsv
pending=scripts/gate/phase2-mock.pending.tsv
mkdir -p "$out"

if ! bin=$(scripts/harness/build.sh 2>"$out/build.log"); then
	echo "phase2-mock: go build failed (log $out/build.log)" >&2
	exit 1
fi
hsrun=$bin/hsrun
if ! "$hsrun" doctor >"$out/doctor.log" 2>&1; then
	echo "phase2-mock: hsrun doctor failed (log $out/doctor.log)" >&2
	exit 1
fi

rules=$(grep -v '^#' "$accepted" | jq -R -s -c '
	split("\n") | map(select(length > 0) | split("\t") | {id: .[0], what: .[1], step: .[2], line: .[3]})')
for id in $(jq -r '.[].id' <<<"$rules" | sort -u); do
	grep -qF "| $id |" docs/deviations.md || { echo "phase2-mock: $accepted cites $id, not in docs/deviations.md" >&2; exit 1; }
done

scenarios=()
if [ -n "$only" ]; then
	IFS=, read -r -a want <<<"$only"
	for w in "${want[@]}"; do
		f=$(find corpus/retain -maxdepth 1 \( -name "$w.yaml" -o -name "$w-*.yaml" \) | sort | head -1)
		[ -n "$f" ] || { echo "phase2-mock: no scenario $w in corpus/retain" >&2; exit 2; }
		scenarios+=("$(basename "$f" .yaml)")
	done
else
	for f in corpus/retain/*.yaml; do scenarios+=("$(basename "$f" .yaml)"); done
fi

runcache_pick "${scenarios[@]}"
# pending_task <scenario>: the task a pending scenario waits for, empty when it runs.
pending_task() {
	[ "$full" -eq 0 ] || return 0
	awk -F'\t' -v s="$1" '!/^#/ && $1 == s {print $2}' "$pending"
}

# result <scenario> <pass|fail|pending> <detail>
result() {
	mkdir -p "$out/$1"
	jq -n --arg s "$1" --arg st "$2" --arg d "$3" '{scenario: $s, status: $st, detail: $d}' >"$out/$1/result.json"
	printf 'phase2-mock: %-34s %s  %s\n' "$1" "$2" "$3"
}

# unaccepted <compare.json>: the difference lines no rule accepts, one per line as "step [what] line".
unaccepted() {
	jq -r --argjson rules "$rules" '
		.pairs[0].diffs // [] | .[] | . as $d | $d.lines[] | . as $l
		| select([$rules[] | . as $r | select($r.what == $d.what and ($d.step | test($r.step)) and ($l | test($r.line)))] | length == 0)
		| "\($d.step) [\($d.what)] \($l)"' "$1"
}

# accepted_ids <compare.json>: the deviation ids that accepted a line.
accepted_ids() {
	jq -r --argjson rules "$rules" '
		[.pairs[0].diffs // [] | .[] | . as $d | $d.lines[] | . as $l
		 | $rules[] | . as $r | select($r.what == $d.what and ($d.step | test($r.step)) and ($l | test($r.line))) | $r.id]
		| unique | join(",")' "$1"
}

gate() {
	local s=$1 d=$out/$1 bad ids task
	/bin/rm -rf "$d"
	mkdir -p "$d"
	task=$(pending_task "$s")
	if [ -n "$task" ]; then
		result "$s" pending "outside G2-prod until $task ($pending)"
		return 0
	fi
	runcache_flags "$s"
	if ! "$heavy" -- "$hsrun" repeat --server python --runs 2 --profile "$profile" --drop-pgdata --scenario "$s" --out "$d/py" "${rc_flags[@]}" >"$d/py.log" 2>&1; then
		result "$s" fail "python control: runs differ or failed (log $d/py.log)"
		return 1
	fi
	"$hsrun" compare --out "$d/control.json" "$d/py/run-01/$s" "$d/py/run-02/$s" >"$d/control.log" 2>&1
	if [ "$(jq -r '.identical' "$d/control.json" 2>/dev/null)" != true ]; then
		result "$s" fail "python control: run-01 and run-02 differ (log $d/control.log)"
		return 1
	fi
	if ! "$heavy" -- "$hsrun" run --server go --go-bin "$bin/hindsight-api" --profile "$profile" --drop-pgdata --scenario "$s" --out "$d/go" "${rc_flags[@]}" >"$d/go.log" 2>&1; then
		result "$s" fail "go run failed (log $d/go.log)"
		return 1
	fi
	"$hsrun" compare --out "$d/compare.json" "$d/py/run-01/$s" "$d/go/$s" >"$d/compare.log" 2>&1
	if [ ! -s "$d/compare.json" ]; then
		result "$s" fail "compare failed (log $d/compare.log)"
		return 1
	fi
	if ! bad=$(unaccepted "$d/compare.json") || ! ids=$(accepted_ids "$d/compare.json"); then
		result "$s" fail "cannot read $d/compare.json"
		return 1
	fi
	if [ -n "$bad" ]; then
		result "$s" fail "$(wc -l <<<"$bad" | tr -d ' ') unaccepted difference lines (log $d/compare.log): $(head -c 600 <<<"$bad")"
		return 1
	fi
	result "$s" pass "python control identical; go equal${ids:+ except accepted $ids}"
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
	pending: (map(select(.status == "pending")) | map(.scenario)), results: .}' "${results[@]}" >"$out/summary.json"
echo "phase2-mock: $(jq -r '"\(.passed)/\(.scenarios) scenarios green, \(.failed | length) failed, \(.pending | length) pending"' "$out/summary.json") (summary $out/summary.json)"
[ "$failed" -eq 0 ]
