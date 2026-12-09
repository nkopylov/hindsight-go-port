#!/bin/sh
# pg_dump / pg_restore / psql stand-in (installed under all three names) for the systemd container test.
case $(basename "$0") in
pg_dump)
	while [ $# -gt 0 ]; do
		[ "$1" = -f ] && out=$2
		shift
	done
	printf 'PGDMP stub\n' >"$out"
	;;
pg_restore)
	for f; do :; done
	head -c 5 "$f" | grep -q PGDMP
	;;
psql) echo 0 ;;
esac
