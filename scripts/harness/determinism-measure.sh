#!/bin/sh
# P0.20: H6/H7 replays of the pilot recordings, then the classified reports runs/h6/report.json and
# runs/h7/report.json. Replay only: no upstream, no key.
#   determinism-measure.sh h6|h7|report VARIANT=PYTHON ...
# VARIANT=PYTHON names a reference interpreter, e.g. unpatched=runs/pilot/venv-ref/bin/python
# patched=.venv-ref/bin/python. Variants run in parallel. A variant named "patched" is reported as
# running with RP-3.
set -eu
root=$(cd "$(dirname "$0")/../.." && pwd)
cd "$root"
unset OPENROUTER_API_KEY || true
hsrun=${HSRUN_BIN:-runs/p020/bin/hsrun}
recs=${P020_RECORDINGS:-recordings/pilot}
all=S10,S11,S12,S13,S14,S15a,S15b,S16,S17,S18,S19,S20,S21a,S21b,S21c,S21d,S21e,S21f,S21g,S21h,S21i,S21j,S21k,S21l,S21m,S21n,S21o,S21p,S21q,S30,L01
what=$1
shift

# 620 scenario runs keep ~55 MB of pgdata each; the comparison needs only run.json, steps and dumps.
prune() {
	for f in "runs/$1"/*/run-*/*/run.json; do
		[ -d "${f%/run.json}/pgdata" ] && /bin/rm -rf "${f%/run.json}/pgdata"
	done
	return 0
}

case $what in
h6 | h7)
	pids=""
	for v in "$@"; do
		name=${v%%=*}
		py=${v#*=}
		if [ "$what" = h6 ]; then
			HSRUN_REF_PY=$root/$py "$hsrun" repeat --runs 10 --profile exact --mode replay --llm-reply-delay 150ms \
				--recordings "$recs" --scenario "$all" --out "runs/h6/$name" >"runs/h6-$name.log" 2>&1 &
		else
			HSRUN_REF_PY=$root/$py "$hsrun" repeat --runs 5 --profile exact --mode replay --llm-reply-delay 0 \
				--recordings "$recs" --scenario S13,S14 --out "runs/h7/$name" >"runs/h7-$name.log" 2>&1 &
		fi
		pids="$pids $!"
	done
	while :; do
		alive=0
		for p in $pids; do kill -0 "$p" 2>/dev/null && alive=1; done
		prune "$what"
		[ $alive = 1 ] || break
		sleep 30
	done
	;;
report)
	for h in h6 h7; do
		args=""
		for v in "$@"; do
			name=${v%%=*}
			[ -f "runs/$h/$name/report.json" ] && args="$args $name=runs/$h/$name"
		done
		[ -n "$args" ] || continue
		# shellcheck disable=SC2086
		python3 -I scripts/harness/determinism_report.py --out "runs/$h/report.json" --recordings "$recs" \
			--patched patched $args
	done
	;;
*)
	echo "usage: $0 h6|h7|report VARIANT=PYTHON ..." >&2
	exit 2
	;;
esac
