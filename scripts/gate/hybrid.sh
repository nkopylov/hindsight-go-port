#!/usr/bin/env bash
# G6.D1 hybrid parity (DF.4, plan phase 6 §0.6): every corpus/retain scenario plus the Hermes session
# corpus/dogfood/D01-hermes-hybrid-session under hybrid-gate (in-process hsfakellm, auto-consolidation on, nothing held).
# Per scenario:
#   1. two pure-Python runs: run 1 records against hsfakellm, run 2 replays it; they must be identical;
#   2. one hybrid run (hsfront -> Go with the ported-only claim, 501 -> Python, both workers on one DB)
#      replaying run 1's fixtures: 0 misses;
#   3. the Python-vs-hybrid compare, whose differences must all be rows of scripts/gate/hybrid.accepted.tsv
#      (the startup pseudo-step must hold exactly twice Python's probes: two servers boot);
#   4. the Go worker claimed only the types of its claim (hsrun's hybrid-workers.json): worker.PortedOnly, or with
#      --go-claim executable every type it executes, consolidation included (a -tags hsstress build);
#      when that claim includes consolidation, the Go worker must complete at least one across the gate;
#   5. hsfront routing agrees with docs/routes.tsv both ways: every request on a stub-501 route fell back to
#      Python after a Go 501, a partial route may fall back only after a Go 501, any other route never does.
# Before the scenarios: routes.tsv is current (routesgen --check) and its stub-501 rows are exactly the routes
# the Go server registers no handler for (TestRouteTableMatchesRegistration).
# Scenarios of scripts/gate/phase2-mock.pending.tsv are reported as pending.
#
#   scripts/gate/hybrid.sh [--only R01,D01,...] [--go-claim ported|executable] [--out DIR] [--keep]
#
# Output in DIR (default out/hybrid): <scenario>/{py,hy,control.json,compare.json,result.json} and summary.json.
set -uo pipefail

root=$(cd "$(dirname "$0")/../.." && pwd)
cd "$root" || exit 1
# shellcheck source=scripts/harness/runcache-lib.sh
. scripts/harness/runcache-lib.sh # Python results from the INF.2 cache, hybrid runs (INF.4) only with HS_CACHE_HYBRID=1; HS_NO_CACHE=1 off, HS_CACHE_VERIFY=N rechecks N

only=''
keep=0
claim=ported
out=out/hybrid
while [ $# -gt 0 ]; do
	case "$1" in
	--only) only=$2; shift ;;
	--go-claim) claim=$2; shift ;;
	--out) out=$2; shift ;;
	--keep) keep=1 ;;
	*) echo "hybrid: unknown argument $1" >&2; exit 2 ;;
	esac
	shift
done

profile=hybrid-gate
heavy=scripts/harness/heavy.sh
accepted=scripts/gate/hybrid.accepted.tsv
pending=scripts/gate/phase2-mock.pending.tsv
mkdir -p "$out"

tags=()
case $claim in
ported) ;;
executable) tags=(--tags hsstress) ;;
*) echo "hybrid: --go-claim is ported or executable" >&2; exit 2 ;;
esac
if ! bin=$(scripts/harness/build.sh 2>"$out/build.log") ||
	! apibin=$(scripts/harness/build.sh ${tags[@]+"${tags[@]}"} 2>>"$out/build.log"); then
	echo "hybrid: go build failed (log $out/build.log)" >&2
	exit 1
fi
hsrun=$bin/hsrun

if ! go run ./tools/routesgen --check >"$out/routes.log" 2>&1 ||
	! "$heavy" -- go test -tags integration -count=1 -run '^TestRouteTableMatchesRegistration$' ./internal/httpapi/handlers >>"$out/routes.log" 2>&1; then
	echo "hybrid: docs/routes.tsv disagrees with the Go router's registered handlers (log $out/routes.log)" >&2
	exit 1
fi

rules=$(grep -v '^#' "$accepted" | jq -R -s -c '
	split("\n") | map(select(length > 0) | split("\t") | {id: .[0], what: .[1], step: .[2], line: .[3]})')
for id in $(jq -r '.[].id' <<<"$rules" | sort -u); do
	grep -qF "| $id |" docs/deviations.md || { echo "hybrid: $accepted cites $id, not in docs/deviations.md" >&2; exit 1; }
done

# route status by "METHOD template" ({x:path} written {x}, as hsfront labels routes)
routes=$(awk -F'\t' 'NR > 1 {n = split($2, m, ", "); for (i = 1; i <= n; i++) {p = $3; gsub(/:path}/, "}", p); print m[i] " " p "\t" $10}}' docs/routes.tsv |
	jq -R -s -c 'split("\n") | map(select(length > 0) | split("\t") | {(.[0]): .[1]}) | add')

scenarios=()
if [ -n "$only" ]; then
	IFS=, read -r -a want <<<"$only"
	for w in "${want[@]}"; do
		f=$(find corpus/retain corpus/dogfood -maxdepth 1 \( -name "$w.yaml" -o -name "$w-*.yaml" \) | sort | head -1)
		[ -n "$f" ] || { echo "hybrid: no scenario $w in corpus/retain or corpus/dogfood" >&2; exit 2; }
		scenarios+=("$(basename "$f" .yaml)")
	done
else
	for f in corpus/retain/*.yaml; do scenarios+=("$(basename "$f" .yaml)"); done
	scenarios+=(D01-hermes-hybrid-session)
fi

runcache_pick "${scenarios[@]}"
# result <scenario> <pass|fail|pending> <detail> [stats JSON]
result() {
	mkdir -p "$out/$1"
	jq -n --arg s "$1" --arg st "$2" --arg d "$3" --argjson x "${4:-null}" \
		'{scenario: $s, status: $st, detail: $d, stats: $x}' >"$out/$1/result.json"
	printf 'hybrid: %-34s %s  %s\n' "$1" "$2" "$3"
}

# unaccepted <compare.json>: difference lines no rule accepts, plus startup lines that are not "n vs 2n".
unaccepted() {
	jq -r --argjson rules "$rules" '
		.pairs[0].diffs // [] | .[] | . as $d | $d.lines[] | . as $l
		| select(
			([$rules[] | . as $r | select($r.what == $d.what and ($d.step | test($r.step)) and ($l | test($r.line)))] | length == 0)
			or ($d.step == "startup" and ($l | capture(": (?<a>[0-9]+) vs (?<b>[0-9]+)$") | (.b | tonumber) != 2 * (.a | tonumber))))
		| "\($d.step) [\($d.what)] \($l)"' "$1"
}

accepted_ids() {
	jq -r --argjson rules "$rules" '
		[.pairs[0].diffs // [] | .[] | . as $d | $d.lines[] | . as $l
		 | $rules[] | . as $r | select($r.what == $d.what and ($d.step | test($r.step)) and ($l | test($r.line))) | $r.id]
		| unique | join(",")' "$1"
}

# routing <hsfront.jsonl>: requests on the wrong side, one per line: a fallback without a Go 501 or on a route
# neither stub-501 nor partial, a stub-501 route Go answered, a request hsfront answered itself.
routing() {
	jq -r --argjson routes "$routes" '
		($routes["\(.method) \(.route)"] // "unknown") as $st
		| select((.side == "python" and (.go_status != 501 or ($st != "stub-501" and $st != "partial")))
			or (.side == "go" and $st == "stub-501")
			or (.side != "python" and .side != "go"))
		| "\(.method) \(.route) (\($st)): side \(.side), status \(.status), go_status \(.go_status)"' "$1"
}

gate() {
	local s=$1 d=$out/$1 bad ids py hy wrong stats
	/bin/rm -rf "$d"
	mkdir -p "$d"
	if awk -F'\t' -v s="$s" '!/^#/ && $1 == s {f = 1} END {exit !f}' "$pending"; then
		result "$s" pending "pending in $pending"
		return 0
	fi
	runcache_flags "$s"
	if ! "$heavy" -- "$hsrun" repeat --server python --runs 2 --profile "$profile" --drop-pgdata --scenario "$s" --out "$d/py" "${rc_flags[@]}" >"$d/py.log" 2>&1; then
		result "$s" fail "python control: runs differ or failed (log $d/py.log)"
		return 1
	fi
	py=$d/py/run-01/$s
	"$hsrun" compare --out "$d/control.json" "$py" "$d/py/run-02/$s" >"$d/control.log" 2>&1
	if [ "$(jq -r '.identical' "$d/control.json" 2>/dev/null)" != true ]; then
		result "$s" fail "python control: run-01 and run-02 differ (log $d/control.log)"
		return 1
	fi
	runcache_hybrid_flags "$s"
	if ! "$heavy" -- "$hsrun" run --server hybrid --hybrid-go-claim "$claim" --go-bin "$apibin/hindsight-api" --front-bin "$bin/hsfront" --profile "$profile" \
		--mode replay --recordings "$d/py/fixtures" --drop-pgdata --scenario "$s" --out "$d/hy" ${rc_flags[@]+"${rc_flags[@]}"} >"$d/hy.log" 2>&1; then
		result "$s" fail "hybrid run failed or missed (log $d/hy.log)"
		return 1
	fi
	hy=$d/hy/$s
	"$hsrun" compare --out "$d/compare.json" "$py" "$hy" >"$d/compare.log" 2>&1
	if [ ! -s "$d/compare.json" ] || ! bad=$(unaccepted "$d/compare.json") || ! ids=$(accepted_ids "$d/compare.json"); then
		result "$s" fail "compare failed (log $d/compare.log)"
		return 1
	fi
	if [ -n "$bad" ]; then
		result "$s" fail "$(wc -l <<<"$bad" | tr -d ' ') unaccepted difference lines (log $d/compare.log): $(head -c 600 <<<"$bad")"
		return 1
	fi
	wrong=$(jq -r '.go_claims as $c | .rows[] | select(.worker == "go" and (.operation_type as $t | $c | index($t) | not)) | "\(.operation_type)/\(.status) x\(.n)"' "$hy/hybrid-workers.json")
	if [ -n "$wrong" ]; then
		result "$s" fail "the Go worker claimed unported types: $wrong"
		return 1
	fi
	wrong=$(routing "$hy/hsfront.jsonl")
	if [ -n "$wrong" ]; then
		result "$s" fail "$(wc -l <<<"$wrong" | tr -d ' ') requests on the wrong side: $(head -c 600 <<<"$wrong")"
		return 1
	fi
	stats=$(jq -s -c --slurpfile w "$hy/hybrid-workers.json" '{
		requests: length, fallback: map(select(.side == "python")) | length,
		fallback_routes: (map(select(.side == "python") | "\(.method) \(.route)") | unique),
		go_retains: ([$w[0].rows[] | select(.worker == "go" and .operation_type == "retain") | .n] | add // 0),
		python_retains: ([$w[0].rows[] | select(.worker == "python" and .operation_type == "retain") | .n] | add // 0),
		consolidations: ([$w[0].rows[] | select(.worker != "none" and .operation_type == "consolidation" and .status == "completed") | .n] | add // 0),
		go_consolidations: ([$w[0].rows[] | select(.worker == "go" and .operation_type == "consolidation" and .status == "completed") | .n] | add // 0),
		failed: ([$w[0].rows[] | select(.status == "failed") | .n] | add // 0), go_claims: $w[0].go_claims}' "$hy/hsfront.jsonl")
	result "$s" pass "python control identical; hybrid equal${ids:+ except accepted $ids}; $(jq -r '"retains go \(.go_retains)/python \(.python_retains), \(.consolidations) consolidation(s) (go \(.go_consolidations)), \(.fallback)/\(.requests) requests to python, \(.failed) failed op(s)"' <<<"$stats")" "$stats"
	[ "$keep" -eq 1 ] || /bin/rm -rf "$d/py" "$d/hy"
}

failed=0
for s in "${scenarios[@]}"; do
	gate "$s" || failed=$((failed + 1))
done

results=()
for s in "${scenarios[@]}"; do results+=("$out/$s/result.json"); done
jq -s --arg p "$profile" --arg c "$claim" '{profile: $p, go_claim: $c, scenarios: length, passed: (map(select(.status == "pass")) | length),
	failed: (map(select(.status == "fail")) | map(.scenario)),
	pending: (map(select(.status == "pending")) | map(.scenario)),
	totals: (map(.stats // {}) | {go_retains: (map(.go_retains // 0) | add), python_retains: (map(.python_retains // 0) | add),
		consolidations: (map(.consolidations // 0) | add), go_consolidations: (map(.go_consolidations // 0) | add), fallback: (map(.fallback // 0) | add), requests: (map(.requests // 0) | add),
		fallback_routes: (map(.fallback_routes // []) | add // [] | unique)}),
	results: .}' "${results[@]}" >"$out/summary.json"
echo "hybrid: $(jq -r '"\(.passed)/\(.scenarios) scenarios green, \(.failed | length) failed, \(.pending | length) pending; retains go \(.totals.go_retains)/python \(.totals.python_retains), \(.totals.consolidations) consolidations (go \(.totals.go_consolidations)), \(.totals.fallback)/\(.totals.requests) requests to python"' "$out/summary.json") (summary $out/summary.json)"
if [ "$failed" -eq 0 ] && [ "$(jq -r '.totals.go_retains > 0 and .totals.consolidations > 0' "$out/summary.json")" != true ]; then
	echo "hybrid: no retain ran on the Go worker or no consolidation ran: the gate did not exercise the hybrid" >&2
	exit 1
fi
if [ "$failed" -eq 0 ] && [ "$(jq -r 'any(.results[]; (.stats.go_claims // []) | index("consolidation") != null)' "$out/summary.json")" = true ] &&
	[ "$(jq -r '.totals.go_consolidations > 0' "$out/summary.json")" != true ]; then
	echo "hybrid: the Go worker claims consolidation but completed none: the gate did not exercise it" >&2
	exit 1
fi
[ "$failed" -eq 0 ]
