# Result cache flags for the gates (INF.2 Python, INF.4 Go and hybrid), sourced. The cached runs of a
# gate pass "${rc_flags[@]}" after "runcache_flags <scenario>" (python and go runs) or
# "runcache_hybrid_flags <scenario>" (hybrid runs):
#   --cache $HS_RUNCACHE_DIR (default ~/.cache/hindsight-go-port/runcache); HS_NO_CACHE=1 turns it off
#   in hsrun; HS_CACHE_VERIFY=N picks N random scenarios of the gate (runcache_pick) whose cached
#   result is checked against a fresh run (--cache-verify 1).
#   Hybrid runs are cached only with HS_CACHE_HYBRID=1: which worker claims a task is a race that
#   every fresh run samples again, so the default keeps resampling it.
# shellcheck shell=bash

runcache_dir=${HS_RUNCACHE_DIR:-$HOME/.cache/hindsight-go-port/runcache}
runcache_verify=,

# runcache_pick <scenario...>
runcache_pick() {
	local n=${HS_CACHE_VERIFY:-0}
	[ "$n" -gt 0 ] 2>/dev/null || return 0
	runcache_verify=,$(printf '%s\n' "$@" | awk 'BEGIN {srand()} {print rand() "\t" $0}' | sort -n | head -n "$n" | cut -f2 | paste -sd, -),
}

# runcache_flags <scenario>: sets rc_flags.
runcache_flags() {
	rc_flags=(--cache "$runcache_dir")
	if [[ $runcache_verify == *",$1,"* ]]; then
		rc_flags+=(--cache-verify 1)
	fi
}

# runcache_hybrid_flags <scenario>: sets rc_flags, empty unless HS_CACHE_HYBRID=1.
runcache_hybrid_flags() {
	rc_flags=()
	if [ "${HS_CACHE_HYBRID:-0}" = 1 ]; then
		runcache_flags "$1"
	fi
}
