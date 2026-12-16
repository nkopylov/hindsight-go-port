#!/usr/bin/env bash
# Phase-2 gates (plan phase 2 §5, P2.39). Without --full: G2-prod; with --full: G2-full. Each gate is one existing
# gate command, judged by its exit status and its summary:
#   build        gofmt is clean on every tracked Go file; go vet compiles every package and test under each build-tag
#                set the repository uses (none, oracle, integration, oracle+integration, driver, hsstress)
#   G2.1         scripts/gate/phase2-goldens.sh: prompt and schema generators --check, Go Golden|ManifestLock tests
#   G2.1-anthropic, G2.1-gemini   scripts/gate/anthropic.sh and gemini.sh: goldens, fake and scripted (--full only)
#   G2.2         scripts/gate/phase2-fuzz.sh --execs N (--fuzz-execs, default 100000; plan: 1e6 once before closure)
#   G2.3         scripts/gate/phase2-mock.sh [--full]
#   G2.4         scripts/gate/phase2-replay.sh [--full]
#   G2.4-private scripts/gate/phase2-private.sh (--private, MAC-ONLY: the family corpus, P2.37)
#   G2.6         scripts/gate/phase2-prod.sh, 5 Python and 5 Go runs
#   G2.5         every scenario run of G2.3, G2.4, G2.4-private and G2.6 in this pass passed, and each holds the
#                invariants step that fails it on a violation; judged after the other gates
#
#   scripts/gate/phase2.sh [--full] [--twice] [--private] [--only build,G2.1,...] [--fuzz-execs N] [--jobs 1|2]
#                          [--out DIR] [--keep]
#
# --twice runs every gate a second time and compares the two summaries. HS_NO_CACHE=1 turns the result caches off
# (acceptance runs). --jobs 2 runs two lanes at once; G2.6 runs alone after them, as its runs are timed on the real
# clock. One phase2.sh per checkout at a time: G2.2 and G2.4 write the
# fixed directories out/phase2-fuzz, out/phase2-goldens and out/replay.
# Output: DIR/pass-<n>/<gate>.{log,json,detail} and <gate>/ (default DIR runs/phase2/gate), DIR/summary.json.
# Exit 0 only if every selected gate is green in every pass, the summaries are equal and HEAD did not move.
set -uo pipefail
root=$(cd "$(dirname "$0")/../.." && pwd)
cd "$root" || exit 1

only='' passes=1 private=0 full=0 execs=100000 jobs=1 out=runs/phase2/gate keep=0
while [ $# -gt 0 ]; do
	case $1 in
	--full) full=1 ;;
	--twice) passes=2 ;;
	--private) private=1 ;;
	--only) only=",$2,"; shift ;;
	--fuzz-execs) execs=$2; shift ;;
	--jobs) jobs=$2; shift ;;
	--out) out=$2; shift ;;
	--keep) keep=1 ;;
	*) echo "phase2: unknown argument $1" >&2; exit 2 ;;
	esac
	shift
done
case $jobs in 1 | 2) ;; *) echo "phase2: --jobs is 1 or 2" >&2; exit 2 ;; esac
lane1=(build G2.1 G2.4 G2.3)
lane2=(G2.2)
[ "$full" -eq 0 ] || { lane1+=(G2.1-gemini); lane2+=(G2.1-anthropic); }
[ "$private" -eq 0 ] || lane2+=(G2.4-private)
order=(build G2.1 G2.1-anthropic G2.1-gemini G2.2 G2.3 G2.4 G2.4-private G2.6 G2.5)
/bin/rm -rf "$out"
mkdir -p "$out"
out=$(cd "$out" && pwd)
HS_BIN_DIR=$(scripts/harness/build.sh 2>"$out/build.log") || { echo "phase2: go build failed (log $out/build.log)" >&2; exit 1; }
export HS_BIN_DIR
fullflag=() keepflag=()
[ "$full" -eq 0 ] || fullflag=(--full)
[ "$keep" -eq 0 ] || keepflag=(--keep)

# Each gate function runs in a subshell with its own directory $d, writes its verdict line to $d.detail and returns
# non-zero when it is red. The detail must be the same in every green pass.
detail() { echo "$*" >"$d.detail"; }

g_build() {
	local tags rc=0 unformatted
	# shellcheck disable=SC2046 # tracked paths have no spaces
	unformatted=$(gofmt -l $(git ls-files '*.go'))
	[ -z "$unformatted" ] || { echo "phase2: not gofmt-clean: $unformatted"; rc=1; }
	for tags in '' oracle integration 'oracle integration' driver hsstress; do
		go vet -tags "$tags" ./... >"$d/vet-${tags// /+}.log" 2>&1 || { echo "phase2: go vet -tags '$tags' failed (log $d/vet-${tags// /+}.log)"; rc=1; }
	done
	[ $rc -eq 0 ] || return 1
	detail "gofmt clean on $(git ls-files '*.go' | wc -l | tr -d ' ') files; go vet green under 6 tag sets"
}

g_G2.1() {
	scripts/gate/phase2-goldens.sh || return 1
	cp out/phase2-goldens/summary.json "$d/"
	detail "$(jq -r '"\(.checks - (.failed | length))/\(.checks) checks green (prompts, schemas, go)"' "$d/summary.json")"
}

provider() {
	scripts/gate/"$1".sh --out "$d/$1" || return 1
	detail "$(jq -r '"\(.total - .failed)/\(.total) checks and scenarios green"' "$d/$1/summary.json")"
}
g_G2.1-anthropic() { provider anthropic; }
g_G2.1-gemini() { provider gemini; }

g_G2.2() {
	scripts/gate/phase2-fuzz.sh --execs "$execs" || return 1
	cp out/phase2-fuzz/summary.json "$d/"
	detail "$(jq -r '"\(.runs)/\(.runs) green: \([.results[] | select(.step == "oracle")] | length) oracle runs, \([.results[] | select(.step | startswith("FuzzDiff"))] | length) FuzzDiff targets, rapid; \(.execs) executions per target"' "$d/summary.json")"
}

scenarios_detail() {
	jq -r '"\(.passed)/\(.scenarios) scenarios green, \(.pending // [] | length) pending"' "$1"
}

g_G2.3() {
	scripts/gate/phase2-mock.sh ${fullflag[@]+"${fullflag[@]}"} --out "$d/mock" ${keepflag[@]+"${keepflag[@]}"} || return 1
	cp "$d/mock/summary.json" "$d/"
	jq -e '.pending == []' "$d/summary.json" >/dev/null || [ "$full" -eq 0 ] || { echo "phase2: G2.3 has pending scenarios under --full"; return 1; }
	detail "$(scenarios_detail "$d/summary.json")"
}

g_G2.4() {
	scripts/gate/phase2-replay.sh ${fullflag[@]+"${fullflag[@]}"} ${keepflag[@]+"${keepflag[@]}"} || return 1
	cp out/replay/summary.json "$d/"
	jq -e '.pending == []' "$d/summary.json" >/dev/null || [ "$full" -eq 0 ] || { echo "phase2: G2.4 has pending scenarios under --full"; return 1; }
	detail "$(scenarios_detail "$d/summary.json")"
}

g_G2.4-private() {
	scripts/gate/phase2-private.sh --out "$d/private" ${keepflag[@]+"${keepflag[@]}"} || return 1
	cp "$d/private/summary.json" "$d/"
	detail "$(scenarios_detail "$d/summary.json")"
}

g_G2.6() {
	scripts/gate/phase2-prod.sh --out "$d/prod" ${keepflag[@]+"${keepflag[@]}"} || return 1
	cp "$d/prod/summary.json" "$d/"
	detail "$(jq -r '"\(.passed) scenarios green over \(.runs) Python and \(.runs) Go runs"' "$d/summary.json")"
}

g_G2.5() {
	local g n=0 total=0
	for g in G2.3 G2.4 G2.4-private G2.6; do
		[ -f "$pass/$g.json" ] || continue
		[ "$(jq -r .status "$pass/$g.json")" = pass ] || { echo "phase2: $g is not green"; return 1; }
		n=$((n + 1))
		total=$((total + $(jq '.passed' "$pass/$g/summary.json")))
	done
	[ $n -gt 0 ] || { echo "phase2: G2.5 needs G2.3, G2.4 or G2.6 in the same pass"; return 1; }
	detail "$total scenario runs over $n gates ended their invariants steps with 0 violations"
}

run_gate() {
	local g=$1 start st status
	[ -z "$only" ] || [[ $only == *",$g,"* ]] || return 0
	d=$pass/$g
	mkdir -p "$d"
	start=$(date +%s)
	echo "phase2: pass $n: $g started $(date '+%H:%M:%S')"
	("g_$g") >"$d.log" 2>&1
	st=$?
	status=pass
	if [ $st -ne 0 ] || [ ! -s "$d.detail" ]; then
		status=fail
		echo "failed (log $d.log)" >"$d.detail"
	fi
	jq -n --arg g "$g" --arg s $status --arg d "$(cat "$d.detail")" --argjson sec $(($(date +%s) - start)) \
		'{gate: $g, status: $s, detail: $d, seconds: $sec}' >"$d.json"
	printf 'phase2: pass %s: %-14s %s  %s (%ss)\n' "$n" "$g" $status "$(cat "$d.detail")" $(($(date +%s) - start))
}
lane() { for g in "$@"; do run_gate "$g"; done; }

commit=$(git rev-parse HEAD)
dirty=$(git status --porcelain --untracked-files=no | wc -l | tr -d ' ')
cache=on
[ "${HS_NO_CACHE:-0}" != 1 ] || cache=off
echo "phase2: $commit ($dirty modified tracked files), $([ "$full" -eq 1 ] && echo G2-full || echo G2-prod), passes $passes, jobs $jobs, caches $cache, output $out"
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
	run_gate G2.6
	run_gate G2.5
	results=()
	for g in "${order[@]}"; do [ ! -f "$pass/$g.json" ] || results+=("$pass/$g.json"); done
	[ ${#results[@]} -gt 0 ] || { echo "phase2: no gate selected" >&2; exit 2; }
	jq -s --arg s "$started" --arg e "$(date -u +%Y-%m-%dT%H:%M:%SZ)" \
		'{started: $s, ended: $e, seconds: (map({(.gate): .seconds}) | add), gates: map(del(.seconds))}' "${results[@]}" >"$pass/summary.json"
	runs+=("$pass/summary.json")
done
jq -s --arg c "$commit" --arg c2 "$(git rev-parse HEAD)" --argjson dirty "$dirty" --arg cache "$cache" --arg only "$only" \
	--argjson dirty2 "$(git status --porcelain --untracked-files=no | wc -l | tr -d ' ')" \
	--argjson full "$([ "$full" -eq 1 ] && echo true || echo false)" \
	--argjson private "$([ "$private" -eq 1 ] && echo true || echo false)" --argjson execs "$execs" \
	'{gate: "phase2", commit: $c, commit_at_end: $c2, modified_tracked_files: $dirty, modified_tracked_files_at_end: $dirty2,
	  caches: $cache, full: $full, private: $private, fuzz_execs: $execs, only: (if $only == "" then null else $only end),
	  passes: ., failed: ([.[].gates[] | select(.status != "pass") | .gate] | unique), equal: (map(.gates) | unique | length == 1)}' \
	"${runs[@]}" >"$out/summary.json"
echo "phase2: $(jq -r '"\(.passes | length) pass(es) of \(.passes[0].gates | length) gates, failed: \(if .failed == [] then "none" else .failed | join(" ") end); summaries equal: \(.equal)"' "$out/summary.json") (summary $out/summary.json)"
jq -e '.failed == [] and .equal and .commit == .commit_at_end' "$out/summary.json" >/dev/null
