#!/bin/sh
# Installed as /usr/local/sbin/hindsight-backup (root). Usage: hindsight-backup [daily|pre-<release>]
# pg_dump -Fc of the pg0 database into /root/backups/hindsight, checked with pg_restore --list; keeps the
# 14 newest dumps of each kind (daily, pre-*). Prints the path of the new dump.
set -eu
label=${1:-daily}
case $label in
daily | pre-*) ;;
*)
	echo "hindsight-backup: label must be daily or pre-<release>" >&2
	exit 2
	;;
esac
dir=/root/backups/hindsight
pgbin=/home/openclaw/.pg0/installation/18.7.0/bin
keep=14
umask 077
mkdir -p "$dir"
f=$dir/hindsight-$(date -u +%Y%m%dT%H%M%SZ)-$label.dump
PGPASSWORD=hindsight "$pgbin/pg_dump" -Fc -h 127.0.0.1 -p 5432 -U hindsight -d hindsight -f "$f.part"
"$pgbin/pg_restore" --list "$f.part" >/dev/null
mv "$f.part" "$f"

prune() {
	# shellcheck disable=SC2012,SC2086
	ls -1t "$dir"/$1 2>/dev/null | tail -n +$((keep + 1)) | while read -r old; do
		rm -f -- "$old"
	done
}
prune 'hindsight-*-daily.dump'
prune 'hindsight-*-pre-*.dump'
echo "$f"
