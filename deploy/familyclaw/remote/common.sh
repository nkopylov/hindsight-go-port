# shellcheck shell=sh disable=SC2034
# Prepended to every remote script (run as root on familyclaw with sh -s).
set -eu
GO_HOME=/home/openclaw/.hindsight-go
UNITS=/etc/systemd/system
DROPIN=$UNITS/hindsight.service.d
PY_ENV=/home/openclaw/.hindsight-server/env
PG_BIN=/home/openclaw/.pg0/installation/18.7.0/bin

# wait_http URL SECONDS: until URL answers 2xx.
wait_http() {
	n=0
	until curl -sf -o /dev/null --max-time 5 "$1"; do
		n=$((n + 2))
		if [ "$n" -ge "$2" ]; then
			echo "timeout after ${2}s waiting for $1" >&2
			return 1
		fi
		sleep 2
	done
}

# unit_exists UNIT
unit_exists() { systemctl cat "$1" >/dev/null 2>&1; }
