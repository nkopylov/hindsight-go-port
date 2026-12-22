#!/bin/sh
# Installed as /usr/local/sbin/hindsight-invariants, run by the units of the same name as openclaw.
#   run    the read-only check of the production database into results/<time>-prod.json; last.json points at it and
#          is absent while a check runs or when it left no report
#   alert  (OnFailure=) alerts/<date>-prod.json: how the service ended, and last.json
# Both keep their 60 newest files. INVARIANTS_WAIT (default 2m): how long to wait for Postgres.
set -eu
dir=${STATE_DIRECTORY:-/var/lib/hindsight-invariants}
url=postgresql://hindsight:hindsight@127.0.0.1:5432/hindsight
keep=60
umask 077
prune() {
	find "$dir/$1" -name '*-prod.json' | sort -r | tail -n +$((keep + 1)) | while read -r old; do
		rm -f -- "$old"
	done
}
case ${1:-} in
run)
	mkdir -p "$dir/results"
	rm -f "$dir/last.json"
	f=results/$(date -u +%Y%m%dT%H%M%SZ)-prod.json
	rm -f "$dir/$f"
	rc=0
	/usr/local/sbin/hsinvariants --url "$url" --wait "${INVARIANTS_WAIT:-2m}" --out "$dir/$f" || rc=$?
	if [ -f "$dir/$f" ]; then ln -s "$f" "$dir/last.json"; fi
	prune results
	exit "$rc"
	;;
alert)
	mkdir -p "$dir/alerts"
	f=$dir/alerts/$(date -u +%F)-prod.json
	{
		printf '{"db": "prod", "at": "%s", "service_result": "%s", "exit_status": "%s", "report":\n' \
			"$(date -u +%FT%TZ)" "${MONITOR_SERVICE_RESULT:-}" "${MONITOR_EXIT_STATUS:-}"
		if [ -f "$dir/last.json" ]; then cat "$dir/last.json"; else echo null; fi
		echo '}'
	} >"$f.part"
	mv "$f.part" "$f"
	prune alerts
	;;
*)
	echo "usage: hindsight-invariants run|alert" >&2
	exit 2
	;;
esac
