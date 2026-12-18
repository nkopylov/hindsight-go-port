#!/usr/bin/env bash
# G4.5 + G4.6 replay gate for the queue and consolidation sets (plan phase 4 §5, P4.28, P4.29): every scenario of
# scripts/gates/phase4-replay.tsv (corpus/phase4/queue recorded against hsfakellm by P4.1 and P4.28,
# corpus/phase4/consolidation and corpus/phase4/plus-consolidation recorded against hsfakellm by P4.3, the phase-0
# synthetic and LoCoMo scenarios recorded live with consolidation on) replayed from the committed fixtures under the
# row's profile. Per scenario: two Python replays that must be
# identical (dump, responses, requests and per-step SQL), one Go replay (its own worker runs every task type,
# consolidation included), and the Python-vs-Go compare, whose differences must all be accepted rows of
# scripts/gates/phase4-replay.accepted.tsv. A replay miss or extra call fails the run itself, and so does an
# invariant violation (G4.6: after every step that ends quiescent, --invariants-each-step; a row with "final" in
# its invariants column only where the scenario itself checks them, H-57). Scenarios of
# scripts/gates/phase4-replay.pending.tsv are reported as pending; --full runs them. A scenario listed for this
# platform in scripts/gates/phase4-replay.platform.tsv is first recorded again with Python against the in-process
# hsfakellm, from a copy of its fixtures, and every run replays that copy.
#
#   scripts/gates/phase4-replay.sh [--full] [--sets queue,maintenance,webhooks,consolidation,plus-consolidation,synthetic,locomo]
#                                  [--only C01,S13-long-document,...] [--out DIR] [--keep]
#
# Binaries come from scripts/harness/build.sh (HS_BIN_DIR passes explicit ones), every hsrun run takes a
# scripts/harness/heavy.sh token, and the Python and Go runs use the result cache (HS_NO_CACHE=1 off,
# HS_CACHE_VERIFY=N rechecks N scenarios fresh).
# Output in DIR (default out/phase4-replay): <scenario>/{py,go,control.json,compare.json,verify-first.json,result.json} and
# summary.json. Run directories are removed after a green scenario unless --keep. Exit 0 only when every
# selected scenario is green. Two invocations may run at once with different --out.
set -uo pipefail

root=$(cd "$(dirname "$0")/../.." && pwd)
cd "$root" || exit 1
# shellcheck source=scripts/harness/runcache-lib.sh
. scripts/harness/runcache-lib.sh

only='' sets='' keep=0 full=0 out=out/phase4-replay
while [ $# -gt 0 ]; do
	case "$1" in
	--only) only=$2; shift ;;
	--sets) sets=",$2,"; shift ;;
	--out) out=$2; shift ;;
	--keep) keep=1 ;;
	--full) full=1 ;;
	*) echo "phase4-replay: unknown argument $1" >&2; exit 2 ;;
	esac
	shift
done

registry=scripts/gates/phase4-replay.tsv
accepted=scripts/gates/phase4-replay.accepted.tsv
pending=scripts/gates/phase4-replay.pending.tsv
platform=scripts/gates/phase4-replay.platform.tsv
os=$(uname -s | tr '[:upper:]' '[:lower:]')
heavy=scripts/harness/heavy.sh
mkdir -p "$out"

if ! bin=$(scripts/harness/build.sh 2>"$out/build.log"); then
	echo "phase4-replay: go build failed (log $out/build.log)" >&2
	exit 1
fi
hsrun=$bin/hsrun
if ! "$hsrun" doctor >"$out/doctor.log" 2>&1; then
	echo "phase4-replay: hsrun doctor failed (log $out/doctor.log)" >&2
	exit 1
fi

rules=$(grep -v '^#' "$accepted" | jq -R -s -c '
	split("\n") | map(select(length > 0) | split("\t") | {id: .[0], scenario: .[1], what: .[2], step: .[3], line: .[4]})')
for id in $(jq -r '.[].id' <<<"$rules" | sort -u); do
	grep -qF "| $id |" docs/deviations.md || { echo "phase4-replay: $accepted cites $id, not in docs/deviations.md" >&2; exit 1; }
done

scenarios=()
if [ -n "$only" ]; then
	IFS=, read -r -a want <<<"$only"
	for w in "${want[@]}"; do
		s=$(awk -F'\t' -v w="$w" '!/^#/ && ($1 == w || index($1, w "-") == 1) {print $1; exit}' "$registry")
		[ -n "$s" ] || { echo "phase4-replay: no scenario $w in $registry" >&2; exit 2; }
		scenarios+=("$s")
	done
else
	while IFS= read -r s; do scenarios+=("$s"); done < <(awk -F'\t' -v sets="$sets" '!/^#/ && NF >= 3 && (sets == "" || index(sets, "," $2 ",")) {print $1}' "$registry")
fi
[ "${#scenarios[@]}" -gt 0 ] || { echo "phase4-replay: no scenario selected" >&2; exit 2; }

profile_of() {
	awk -F'\t' -v s="$1" '!/^#/ && $1 == s {print $3}' "$registry"
}

invariants_of() {
	awk -F'\t' -v s="$1" '!/^#/ && $1 == s {print $4}' "$registry"
}

# pending_task <scenario>: the task a pending scenario waits for, empty when it runs.
pending_task() {
	[ "$full" -eq 0 ] || return 0
	awk -F'\t' -v s="$1" '!/^#/ && $1 == s {print $2}' "$pending"
}

runnable=()
for s in "${scenarios[@]}"; do
	[ -n "$(pending_task "$s")" ] || runnable+=("$s")
done
runcache_pick ${runnable[@]+"${runnable[@]}"}

# result <scenario> <pass|fail|pending> <detail>
result() {
	mkdir -p "$out/$1"
	jq -n --arg s "$1" --arg st "$2" --arg d "$3" '{scenario: $s, status: $st, detail: $d}' >"$out/$1/result.json"
	printf 'phase4-replay: %-36s %s  %s\n' "$1" "$2" "$3"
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

# verify_first <dir> <scenario>: writes <dir>/verify-first.json (the non-empty verify-first results of every
# checked step, per run) and prints "<name> <side>=<steps>,..." for the result line, empty when there are none.
verify_first() {
	local f side rows=()
	for f in "$1"/py/run-0[12]/"$2"/steps/*/invariants.json "$1"/go/"$2"/steps/*/invariants.json; do
		[ -f "$f" ] || continue
		case $f in "$1"/go/*) side=go ;; *) side=py${f#"$1"/py/run-0}; side=${side%%/*} ;; esac
		rows+=("$(jq -c --arg side "$side" --arg step "$(basename "$(dirname "$f")")" \
			'.results[] | select(.severity == "verify-first" and .rows > 0) | {side: $side, step: $step, name, rows, sample}' "$f")")
	done
	printf '%s\n' ${rows[@]+"${rows[@]}"} | jq -s 'map(select(. != null))' >"$1/verify-first.json"
	jq -r 'group_by(.name) | map("\(.[0].name) " + (group_by(.side) | map("\(.[0].side)=\(length)") | join(","))) | join("; ")' "$1/verify-first.json"
}

gate() {
	local s=$1 d=$out/$1 bad ids task profile
	/bin/rm -rf "$d"
	mkdir -p "$d"
	task=$(pending_task "$s")
	if [ -n "$task" ]; then
		result "$s" pending "not run until $task lands ($pending)"
		return 0
	fi
	profile=$(profile_of "$s")
	local inv=(--invariants-each-step)
	[ "$(invariants_of "$s")" != final ] || inv=()
	local rec=recordings row corpus
	row=$(awk -F'\t' -v s="$s" -v o="$os" '!/^#/ && $1 == s && $2 == o {print $3}' "$platform")
	if [ -n "$row" ]; then
		rec=$d/recordings
		corpus=$(sed -n 's/^corpus: *//p' "$(find corpus -path corpus/private -prune -o -name "$s.yaml" -print | head -1)")
		mkdir -p "$rec/$corpus"
		cp -R "recordings/$corpus/_startup" "recordings/$corpus/$s" "$rec/$corpus/"
		if ! "$heavy" -- "$hsrun" run --server python --profile "$profile" --mode replay-or-record --upstream fake \
			--recordings "$rec" --drop-pgdata --scenario "$s" --out "$d/record" >"$d/record.log" 2>&1; then
			result "$s" fail "the $os recording against hsfakellm failed (log $d/record.log)"
			return 1
		fi
	fi
	runcache_flags "$s"
	if ! "$heavy" -- "$hsrun" repeat --server python --runs 2 ${inv[@]+"${inv[@]}"} --profile "$profile" --mode replay --recordings "$rec" --drop-pgdata --scenario "$s" --out "$d/py" "${rc_flags[@]}" >"$d/py.log" 2>&1; then
		result "$s" fail "python control: runs differ, missed or failed (log $d/py.log)"
		return 1
	fi
	"$hsrun" compare --out "$d/control.json" "$d/py/run-01/$s" "$d/py/run-02/$s" >"$d/control.log" 2>&1
	if [ "$(jq -r '.identical' "$d/control.json" 2>/dev/null)" != true ]; then
		result "$s" fail "python control: run-01 and run-02 differ (log $d/control.log)"
		return 1
	fi
	if ! "$heavy" -- "$hsrun" run --server go --go-bin "$bin/hindsight-api" ${inv[@]+"${inv[@]}"} --profile "$profile" --mode replay --recordings "$rec" --drop-pgdata --scenario "$s" --out "$d/go" "${rc_flags[@]}" >"$d/go.log" 2>&1; then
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
	checked=$(find "$d/go/$s/steps" -name invariants.json | wc -l | tr -d ' ')
	warned=$(verify_first "$d" "$s")
	result "$s" pass "$profile${row:+; recorded again on $os ($row)}; python control identical; go equal${ids:+ except accepted $ids}; invariants after $checked steps${warned:+; verify-first rows: $warned}"
	[ "$keep" -eq 1 ] || /bin/rm -rf "$d/py" "$d/go" "$d/record" "$d/recordings"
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
echo "phase4-replay: $(jq -r '"\(.passed)/\(.scenarios) scenarios green, \(.failed | length) failed, \(.pending | length) pending"' "$out/summary.json") (summary $out/summary.json)"
[ "$failed" -eq 0 ]
