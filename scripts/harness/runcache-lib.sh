# Python result cache flags for the gates (INF.2), sourced. The Python runs of a gate pass
# "${rc_flags[@]}" after "runcache_flags <scenario>":
#   --cache $HS_RUNCACHE_DIR (default ~/.cache/hindsight-go-port/runcache); HS_NO_CACHE=1 turns it off
#   in hsrun; HS_CACHE_VERIFY=N picks N random scenarios of the gate (runcache_pick) whose cached
#   result is checked against a fresh run (--cache-verify 1).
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
