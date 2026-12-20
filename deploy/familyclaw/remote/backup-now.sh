#!/bin/sh
# Installs the staged backup script and takes the pre-deploy dump. Args: STAMP.
# In go-only with Go stopped (no postmaster, unit not active), pg0 is started for the dump and stopped after it.
stamp=$1
install -m 0755 "/root/hindsight-df/$stamp/remote/backup.sh" /usr/local/sbin/hindsight-backup
pg0cli() { runuser -u openclaw -- env HOME=/home/openclaw "$GO_PG0" "$1" --name hindsight >/dev/null; }
started=
if [ "$(topology)" = go-only ] && [ -z "$(postmasters)" ] && ! systemctl is-active --quiet hindsight-go.service; then
	pg0cli start
	started=1
	echo "go-only with Go stopped: pg0 started for the dump"
fi
f=$(/usr/local/sbin/hindsight-backup "pre-$stamp") || {
	[ -z "$started" ] || pg0cli stop
	exit 1
}
if [ -n "$started" ]; then
	pg0cli stop
	wait_no_postmaster 60
fi
echo "backup $f ($(du -h "$f" | cut -f1)), pg_restore --list ok"
