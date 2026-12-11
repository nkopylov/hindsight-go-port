#!/usr/bin/env bash
# G2.4 + G2.5 replay gate (plan phase 2 §5, P2.36): every scenario of recordings/retain-gate.tsv
# (corpus/retain and corpus/retain-faults recorded against hsfakellm, the phase-0 synthetic and LoCoMo
# scenarios recorded live) replayed from the committed fixtures under the row's replay profile. Per
# scenario: two Python replays that must be identical (dump, responses, requests and per-step SQL), one
# Go replay, and the Python-vs-Go compare, whose differences must all be accepted rows of
# scripts/gate/phase2-replay.accepted.tsv. A replay miss or extra call fails the run itself, and so does
# an invariant violation (the invariants step of each scenario). Scenarios listed in
# scripts/gate/phase2-replay.pending.tsv are outside G2-prod and are reported as pending; --full runs them.
#
#   scripts/gate/phase2-replay.sh [--full] [--only R01,S13-long-document,...] [--keep]
#
# Binaries come from scripts/harness/build.sh (HS_BIN_DIR passes explicit ones).
# Output in out/replay/: <scenario>/{py,go,control.json,compare.json,result.json} and summary.json.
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
while [ $# -gt 0 ]; do
	case "$1" in
	--only) only=$2; shift ;;
	--keep) keep=1 ;;
	--full) full=1 ;;
	*) echo "phase2-replay: unknown argument $1" >&2; exit 2 ;;
	esac
	shift
done

registry=recordings/retain-gate.tsv
heavy=scripts/harness/heavy.sh
accepted=scripts/gate/phase2-replay.accepted.tsv
pending=scripts/gate/phase2-replay.pending.tsv
out=out/replay
mkdir -p "$out"

if ! python3 -I scripts/harness/retain_recordings.py --check >"$out/registry.log" 2>&1; then
	echo "phase2-replay: $registry is stale or a recording is missing (log $out/registry.log)" >&2
	exit 1
fi
if ! bin=$(scripts/harness/build.sh 2>"$out/build.log"); then
	echo "phase2-replay: go build failed (log $out/build.log)" >&2
	exit 1
fi
hsrun=$bin/hsrun
if ! "$hsrun" doctor >"$out/doctor.log" 2>&1; then
	echo "phase2-replay: hsrun doctor failed (log $out/doctor.log)" >&2
	exit 1
fi

rules=$(grep -v '^#' "$accepted" | jq -R -s -c '
	split("\n") | map(select(length > 0) | split("\t") | {id: .[0], scenario: .[1], what: .[2], step: .[3], line: .[4]})')
for id in $(jq -r '.[].id' <<<"$rules" | sort -u); do
	grep -qF "| $id |" docs/deviations.md || { echo "phase2-replay: $accepted cites $id, not in docs/deviations.md" >&2; exit 1; }
done

scenarios=()
if [ -n "$only" ]; then
	IFS=, read -r -a want <<<"$only"
	for w in "${want[@]}"; do
		s=$(awk -F'\t' -v w="$w" 'NR > 1 && ($1 == w || index($1, w "-") == 1) {print $1; exit}' "$registry")
		[ -n "$s" ] || { echo "phase2-replay: no scenario $w in $registry" >&2; exit 2; }
		scenarios+=("$s")
	done
else
	while IFS= read -r s; do scenarios+=("$s"); done < <(awk -F'\t' 'NR > 1 {print $1}' "$registry")
fi

runcache_pick "${scenarios[@]}"
replay_profile() {
	awk -F'\t' -v s="$1" 'NR > 1 && $1 == s {print $5}' "$registry"
}

# pending_task <scenario>: the task a pending scenario waits for, empty when it runs.
pending_task() {
	[ "$full" -eq 0 ] || return 0
	awk -F'\t' -v s="$1" '!/^#/ && $1 == s {print $2}' "$pending"
}

# result <scenario> <pass|fail|pending> <detail>
result() {
	mkdir -p "$out/$1"
	jq -n --arg s "$1" --arg st "$2" --arg d "$3" '{scenario: $s, status: $st, detail: $d}' >"$out/$1/result.json"
	printf 'phase2-replay: %-34s %s  %s\n' "$1" "$2" "$3"
}

# unaccepted <scenario> <compare.json>: the difference lines no rule accepts, one per line as "step [what] line".
unaccepted() {
	jq -r --arg s "$1" --argjson rules "$rules" '
		.pairs[0].diffs // [] | .[] | . as $d | $d.lines[] | . as $l
		| select([$rules[] | . as $r | select(($s | test($r.scenario)) and $r.what == $d.what and ($d.step | test($r.step)) and ($l | test($r.line)))] | length == 0)
		| "\($d.step) [\($d.what)] \($l)"' "$2"
}

# accepted_ids <scenario> <compare.json>: the deviation ids that accepted a line.
accepted_ids() {
	jq -r --arg s "$1" --argjson rules "$rules" '
		[.pairs[0].diffs // [] | .[] | . as $d | $d.lines[] | . as $l
		 | $rules[] | . as $r | select(($s | test($r.scenario)) and $r.what == $d.what and ($d.step | test($r.step)) and ($l | test($r.line))) | $r.id]
		| unique | join(",")' "$2"
}

gate() {
	local s=$1 d=$out/$1 bad ids task profile
	/bin/rm -rf "$d"
	mkdir -p "$d"
	task=$(pending_task "$s")
	if [ -n "$task" ]; then
		result "$s" pending "outside G2-prod until $task ($pending)"
		return 0
	fi
	profile=$(replay_profile "$s")
	runcache_flags "$s"
	if ! "$heavy" -- "$hsrun" repeat --server python --runs 2 --profile "$profile" --mode replay --recordings recordings --drop-pgdata --scenario "$s" --out "$d/py" "${rc_flags[@]}" >"$d/py.log" 2>&1; then
		result "$s" fail "python control: runs differ, missed or failed (log $d/py.log)"
		return 1
	fi
	"$hsrun" compare --out "$d/control.json" "$d/py/run-01/$s" "$d/py/run-02/$s" >"$d/control.log" 2>&1
	if [ "$(jq -r '.identical' "$d/control.json" 2>/dev/null)" != true ]; then
		result "$s" fail "python control: run-01 and run-02 differ (log $d/control.log)"
		return 1
	fi
	if ! "$heavy" -- "$hsrun" run --server go --go-bin "$bin/hindsight-api" --profile "$profile" --mode replay --recordings recordings --drop-pgdata --scenario "$s" --out "$d/go" "${rc_flags[@]}" >"$d/go.log" 2>&1; then
		result "$s" fail "go run failed or missed (log $d/go.log)"
		return 1
	fi
	"$hsrun" compare --out "$d/compare.json" "$d/py/run-01/$s" "$d/go/$s" >"$d/compare.log" 2>&1
	if [ ! -s "$d/compare.json" ]; then
		result "$s" fail "compare failed (log $d/compare.log)"
		return 1
	fi
	if [ "$(jq -r '"\(.misses // 0) \(.errors // [] | length)"' "$d/compare.json")" != '0 0' ]; then
		result "$s" fail "replay misses or errors in a compared run (log $d/compare.log)"
		return 1
	fi
	if ! bad=$(unaccepted "$s" "$d/compare.json") || ! ids=$(accepted_ids "$s" "$d/compare.json"); then
		result "$s" fail "cannot read $d/compare.json"
		return 1
	fi
	if [ -n "$bad" ]; then
		result "$s" fail "$(wc -l <<<"$bad" | tr -d ' ') unaccepted difference lines (log $d/compare.log): $(head -c 600 <<<"$bad")"
		return 1
	fi
	result "$s" pass "$profile; python control identical; go equal${ids:+ except accepted $ids}"
	[ "$keep" -eq 1 ] || /bin/rm -rf "$d/py" "$d/go"
}

failed=0
for s in "${scenarios[@]}"; do
	gate "$s" || failed=$((failed + 1))
done

results=()
for s in "${scenarios[@]}"; do results+=("$out/$s/result.json"); done
jq -s '{scenarios: length, passed: (map(select(.status == "pass")) | length),
	failed: (map(select(.status == "fail")) | map(.scenario)),
	pending: (map(select(.status == "pending")) | map(.scenario)), results: .}' "${results[@]}" >"$out/summary.json"
echo "phase2-replay: $(jq -r '"\(.passed)/\(.scenarios) scenarios green, \(.failed | length) failed, \(.pending | length) pending"' "$out/summary.json") (summary $out/summary.json)"
[ "$failed" -eq 0 ]
