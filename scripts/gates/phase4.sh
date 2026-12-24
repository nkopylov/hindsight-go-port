#!/usr/bin/env bash
# Phase-4 gates (plan phase 4 §5, P4.34). --prod runs G4-prod, --full runs G4-full; each target is one existing
# gate command, judged by its exit status:
#   G4.1    render_sql_phase4.py --check + go test GoldenSQL (integration tag)
#   G4.2    scripts/gates/phase4-fuzz.sh (prod: without url-guard, webhook-signatures and observation-tree)
#   G4.3    go test -race -tags integration on the phase-4 packages (prod: without webhook delivery and routes and
#           the observation tree) + check_upstream_tsv.py
#   G4.4    tools/tla/run.sh --check-expected tla/expected.json (prod: --spec QueueTLA; full: ConsolidationTLA too)
#   P4.27   tools/repro/run_all.py (prod: --only queue, the P4.27q repros; full: the P4.27k repros too)
#   P4.16   scripts/p4/webhooks-httpdiff.sh, the webhook routes Python vs Go (full only)
#   P4.24   TestTreeVsPython, GET /observations/tree Python vs Go on one database (full only)
#   G4.5    scripts/gates/phase4-replay.sh with G4.6 after every quiescent step (prod: queue, consolidation,
#           plus-consolidation; full: every set, webhooks and maintenance included; the scenarios of
#           phase4-replay.pending.tsv are reported, not run)
#   G4.7    scripts/gates/systest.sh, 3 runs (prod: phase4-prod.txt; full: phase4-full.txt)
#   G4.8    scripts/gates/phase4-stress.sh (full only)
#   G4.9    scripts/gates/phase4-prod.sh, 5 runs per scenario
#   G4.10   scripts/gates/phase4-private.sh --fetch (MAC-ONLY: a fresh read-only familyclaw copy, deleted after)
# and the regressions of the earlier gates on the same commit:
#   R-hybrid         scripts/gate/hybrid.sh --go-claim executable: the Go worker claims every type it executes,
#                    consolidation included, and must complete at least one consolidation (plan phase 6 §0.4-§0.5)
#   R-hybrid-ported  scripts/gate/hybrid.sh: the deployed claim, worker.PortedOnly
#   R-phase2-mock    scripts/gate/phase2-mock.sh
#   R-phase2-replay  scripts/gate/phase2-replay.sh
#   R-p3             scripts/p3/gate.sh public
#
#   scripts/gates/phase4.sh --prod|--full [--quick] [--only G4.1,R-p3,...] [--jobs 1|2] [--out DIR] [--keep]
#
# Each heavy unit takes a scripts/harness/heavy.sh token (the regressions and G4.5 take theirs per scenario). The
# binaries are built once at the start with scripts/harness/build.sh (untagged, and -tags hsstress for R-hybrid) and
# every target runs those; HS_BIN_DIR and HS_BIN_DIR_HSSTRESS (default HS_BIN_DIR) pass explicit ones. The result
# caches (hsrun, TLC) are on; HS_NO_CACHE=1 turns them off for acceptance runs. --quick drops the nightly TLC cfgs
# (tools/tla/nightly.txt) for fix rounds; without it every cfg runs, whatever HS_TLC_SKIP_NIGHTLY says.
# --jobs 2 runs the targets in two lanes at once (the CPU limit of a shared host). R-phase2-mock and
# R-phase2-replay write fixed directories (out/mock, out/replay): run one phase4.sh at a time.
# Output in DIR (default out/phase4-<mode>): <target>.log, <target>.json ({target, status, detail, seconds}) and
# summary.json (commit at start and end, every target). Exit 0 only when every selected target is green.
set -uo pipefail

root=$(cd "$(dirname "$0")/../.." && pwd)
cd "$root" || exit 1

mode='' only='' jobs=1 out='' keep=0 quick=0
while [ $# -gt 0 ]; do
	case "$1" in
	--prod) mode=prod ;;
	--full) mode=full ;;
	--quick) quick=1 ;;
	--only) only=",$2,"; shift ;;
	--jobs) jobs=$2; shift ;;
	--out) out=$2; shift ;;
	--keep) keep=1 ;;
	*) echo "phase4: unknown argument $1" >&2; exit 2 ;;
	esac
	shift
done
[ -n "$mode" ] || { echo "usage: scripts/gates/phase4.sh --prod|--full [--quick] [--only T,...] [--jobs 1|2] [--out DIR] [--keep]" >&2; exit 2; }
case $jobs in 1 | 2) ;; *) echo "phase4: --jobs is 1 or 2" >&2; exit 2 ;; esac
out=${out:-out/phase4-$mode}
/bin/rm -rf "$out"
mkdir -p "$out"
out=$(cd "$out" && pwd)
heavy=scripts/harness/heavy.sh
[ "$quick" -eq 1 ] || unset HS_TLC_SKIP_NIGHTLY

# Two lanes of about equal length on this Mac (the TLC run and the replay set are the longest).
lane1=(G4.4 G4.3 G4.1 G4.2 P4.27 G4.10 R-p3 R-phase2-mock R-hybrid-ported)
lane2=(G4.5 G4.7 G4.9 R-hybrid R-phase2-replay)
[ "$mode" = prod ] || { lane1+=(P4.16 P4.24); lane2+=(G4.8); }

selected() { [ -z "$only" ] || [[ $only == *",$1,"* ]]; }

bin='' stressbin=''
for t in G4.5 G4.7 P4.16 P4.24 R-hybrid R-hybrid-ported R-phase2-mock R-phase2-replay R-p3; do
	selected "$t" || continue
	if ! bin=$(scripts/harness/build.sh 2>"$out/build.log") ||
		! stressbin=$(HS_BIN_DIR=${HS_BIN_DIR_HSSTRESS:-${HS_BIN_DIR:-}} scripts/harness/build.sh --tags hsstress 2>>"$out/build.log"); then
		echo "phase4: build failed (log $out/build.log)" >&2
		exit 1
	fi
	export HS_BIN_DIR=$bin
	break
done
keepflag=()
[ "$keep" -eq 0 ] || keepflag=(--keep)

# result <target> <pass|fail> <detail> <seconds>
result() {
	jq -n --arg t "$1" --arg s "$2" --arg d "$3" --argjson sec "$4" '{target: $t, status: $s, detail: $d, seconds: $sec}' >"$out/$1.json"
	printf 'phase4: %-16s %s  %s (%ss)\n' "$1" "$2" "$3" "$4"
}

# last <log>: the last non-empty line, for the detail of a gate that prints its verdict last.
last() { grep -v '^[[:space:]]*$' "$1" | tail -1 | cut -c1-400; }

t_G4.1() {
	local log=$out/G4.1-test.log
	python3 -I tools/goldens/render_sql_phase4.py --check || return 1
	"$heavy" -- go test -count=1 -p 4 -v -tags integration -run 'GoldenSQL' ./internal/queue/... ./internal/worker/... \
		./internal/maintenance/... ./internal/webhooks/... ./internal/store/pg/... ./internal/consolidation/... >"$log" 2>&1 || {
		cat "$log"
		return 1
	}
	echo "phase4: golden SQL files identical; $(grep -cE '^--- PASS: Test[A-Za-z]*GoldenSQL' "$log") GoldenSQL tests passed"
}

t_G4.2() {
	local scope=()
	[ "$mode" = full ] || scope=(--only "consolidation,consolidation-prompts,consolidation-reask,queue-slots,worker-outcomes,cron")
	"$heavy" -- scripts/gates/phase4-fuzz.sh ${scope[@]+"${scope[@]}"} || return 1
	echo "phase4: $(grep -c -- '^--- PASS: TestOracle' "$out/G4.2.log") oracle targets, $(grep -oE '[0-9]+ cases, 0 mismatches' "$out/G4.2.log" | awk '{n += $1} END {print n}') cases, $(grep -cE ' [1-9][0-9]* mismatches' "$out/G4.2.log") with mismatches"
}

t_G4.3() {
	local pkgs=(./internal/queue/... ./internal/worker/... ./internal/tasks/... ./internal/maintenance/...
		./internal/consolidation/... ./internal/observations/... ./internal/graphmaint/... ./internal/apiserver/...)
	if [ "$mode" = prod ]; then
		pkgs+=(./internal/webhooks/outbox)
	else
		pkgs+=(./internal/webhooks/... ./internal/observationtree/... ./internal/mentalmodels/autorefresh/...)
	fi
	"$heavy" -- go test -race -count=1 -p 4 -timeout 120m -tags integration "${pkgs[@]}" || return 1
	[ "$mode" = prod ] || "$heavy" -- go test -race -count=1 -v -tags integration \
		-run '^(TestWebhookHTTPAPI|TestWebhookSchemaIsolation|TestDeliveryResponseBodyGating)$' ./internal/httpapi/handlers || return 1
	python3 -I tools/port/check_upstream_tsv.py docs/port/upstream-tests-phase4.tsv || return 1
	echo "phase4: $(grep -c '^ok' "$out/G4.3.log") packages ok under -race; $(tail -1 "$out/G4.3.log")"
}

t_G4.4() {
	local scope=(--spec QueueTLA)
	[ "$mode" = prod ] || scope=(--all)
	[ "$quick" -eq 0 ] || scope+=(--skip-nightly)
	TLC_WORKERS=4 "$heavy" -- tools/tla/run.sh "${scope[@]}" --check-expected tla/expected.json --out "$out/tla" || return 1
}

t_P4.27() {
	local scope=(--only queue)
	[ "$mode" = prod ] || scope=()
	"$heavy" -- python3 -I tools/repro/run_all.py --json "$out/repro.json" ${scope[@]+"${scope[@]}"}
}

t_P4.16() { P4_WH_OUT=$out/webhooks-httpdiff "$heavy" -- scripts/p4/webhooks-httpdiff.sh python,go; }

t_P4.24() {
	"$heavy" -- "$bin/hsrun" pair --profile p1-ref --server python,go --go-bin "$bin/hindsight-api" --out "$out/tree" -- \
		go test -tags integration -count=1 -v -run '^TestTreeVsPython$' ./internal/observationtree || return 1
	grep -q -- '^--- PASS: TestTreeVsPython' "$out/P4.24.log" || { echo "phase4: TestTreeVsPython did not run"; return 1; }
	echo "phase4: $(grep -oE '[0-9]+ requests?, [0-9]+ differing' "$out/P4.24.log" | tail -1)"
}

t_G4.5() {
	local scope=()
	[ "$mode" = full ] || scope=(--sets "queue,consolidation,plus-consolidation")
	scripts/gates/phase4-replay.sh ${scope[@]+"${scope[@]}"} --out "$out/replay" ${keepflag[@]+"${keepflag[@]}"}
}

t_G4.7() {
	local list=harness/systest/phase4-prod.txt
	[ "$mode" = prod ] || list=harness/systest/phase4-full.txt
	HINDSIGHT_SYSTEST_SERVER_CMD=$bin/hindsight-api HINDSIGHT_SYSTEST_WORKER_CMD="$bin/hindsight-api worker" \
		"$heavy" -- scripts/gates/systest.sh --env-patch harness/systest/env-phase4.patch --list "$list" --runs 3 \
		--label "phase4-$mode-$(basename "$out")" || return 1
	echo "phase4: $(grep -c ' passed.* in [0-9.]*s' "$out/G4.7.log") runs; $(grep -oE '"(tests|passed_all_runs|baseline_passed_all_runs)": [0-9]+' "$out/G4.7.log" | tr -d '"' | paste -sd ' ' -); problems: none"
}

t_G4.8() { "$heavy" -- scripts/gates/phase4-stress.sh --jobs 2 --out "$out/stress" ${keepflag[@]+"${keepflag[@]}"}; }

t_G4.9() { "$heavy" -- scripts/gates/phase4-prod.sh --runs 5 --out "$out/prod4" ${keepflag[@]+"${keepflag[@]}"}; }

t_G4.10() {
	local st=0
	"$heavy" -- scripts/gates/phase4-private.sh --fetch --out "$out/private" ${keepflag[@]+"${keepflag[@]}"} || st=1
	# familyclaw-copy.sh keeps its private run directory when its own G1.4 checks fail
	[ "$keep" -eq 1 ] || /bin/rm -rf runs/fc-copy
	return $st
}

t_R-hybrid() {
	HS_BIN_DIR=$stressbin scripts/gate/hybrid.sh --go-claim executable --out "$out/hybrid" ${keepflag[@]+"${keepflag[@]}"} || return 1
	echo "phase4: $(jq -r '"Go worker claim \(.go_claim): \(.passed)/\(.scenarios) green, \(.totals.go_consolidations) of \(.totals.consolidations) consolidations completed by Go"' "$out/hybrid/summary.json")"
}

t_R-hybrid-ported() { scripts/gate/hybrid.sh --out "$out/hybrid-ported" ${keepflag[@]+"${keepflag[@]}"}; }

t_R-phase2-mock() { scripts/gate/phase2-mock.sh ${keepflag[@]+"${keepflag[@]}"}; }

t_R-phase2-replay() { scripts/gate/phase2-replay.sh ${keepflag[@]+"${keepflag[@]}"}; }

t_R-p3() { scripts/p3/gate.sh public --out "$out/p3"; }

run_target() {
	local t=$1 start st log=$out/$1.log
	selected "$t" || return 0
	start=$(date +%s)
	echo "phase4: $t started $(date '+%H:%M:%S')"
	("t_$t") >"$log" 2>&1
	st=$?
	if [ "$st" -eq 0 ]; then
		result "$t" pass "$(last "$log")" $(($(date +%s) - start))
	else
		result "$t" fail "exit $st: $(last "$log") (log $log)" $(($(date +%s) - start))
	fi
}

lane() { for t in "$@"; do run_target "$t"; done; }

commit=$(git rev-parse HEAD)
dirty=$(git status --porcelain --untracked-files=no | wc -l | tr -d ' ')
started=$(date -u +%Y-%m-%dT%H:%M:%SZ)
cache=on
[ "${HS_NO_CACHE:-0}" != 1 ] || cache=off
echo "phase4: --$mode$([ "$quick" -eq 0 ] || echo ' --quick') on $commit ($dirty modified tracked files), jobs $jobs, caches $cache, output $out"
if [ "$jobs" -eq 2 ]; then
	lane "${lane1[@]}" &
	p1=$!
	lane "${lane2[@]}" &
	p2=$!
	wait "$p1" "$p2"
else
	lane "${lane1[@]}" "${lane2[@]}"
fi

results=()
for t in "${lane1[@]}" "${lane2[@]}"; do
	[ -f "$out/$t.json" ] && results+=("$out/$t.json")
done
[ ${#results[@]} -gt 0 ] || { echo "phase4: no target selected" >&2; exit 2; }
jq -s --arg m "$mode" --argjson quick "$([ "$quick" -eq 1 ] && echo true || echo false)" --arg cache "$cache" \
	--arg bin "$bin" --arg sbin "$stressbin" --arg ch "${HS_CACHE_HYBRID:-0}" --arg c "$commit" --arg c2 "$(git rev-parse HEAD)" --argjson dirty "$dirty" --arg s "$started" \
	--arg e "$(date -u +%Y-%m-%dT%H:%M:%SZ)" '{mode: $m, quick: $quick, caches: $cache, cache_hybrid: ($ch == "1"), bin: $bin, bin_hsstress: $sbin, commit: $c, commit_at_end: $c2, modified_tracked_files: $dirty,
	started: $s, ended: $e, passed: (map(select(.status == "pass")) | length),
	failed: (map(select(.status == "fail")) | map(.target)), targets: .}' "${results[@]}" >"$out/summary.json"
echo "phase4: --$mode $(jq -r '"\(.passed)/\(.targets | length) targets green\(if (.failed | length) > 0 then ", failed: \(.failed | join(" "))" else "" end)\(if .quick then "; --quick: nightly TLC cfgs skipped, not an acceptance run" else "" end)"' "$out/summary.json") (summary $out/summary.json)"
[ "$(jq -r '.failed | length' "$out/summary.json")" = 0 ]
