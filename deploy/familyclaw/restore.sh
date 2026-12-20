#!/bin/sh
# Restores a pg_dump -Fc archive of /root/backups/hindsight into an empty pg0 instance on familyclaw, in the current
# topology (remote/restore.sh). The old instance directory is kept as instances/hindsight.pre-restore-<time>.
# Everything written after the archive was taken is lost.
# --release R points ~openclaw/.hindsight-go/current at releases/R before the services start: the way back from a
# release that migrated the schema (D-3: the pre-deploy dump plus the previous release).
# Usage: deploy/familyclaw/restore.sh [--dry-run] --yes [--release R] DUMP|latest
set -eu
kit=$(cd "$(dirname "$0")" && pwd)
# shellcheck source=deploy/familyclaw/lib.sh
. "$kit/lib.sh"
yes=
dump=
release=
while [ $# -gt 0 ]; do
	case $1 in
	--dry-run) dry=1 ;;
	--yes) yes=1 ;;
	--release)
		release=${2:?--release needs a release name}
		shift
		;;
	-*)
		echo "usage: $0 [--dry-run] --yes [--release R] DUMP|latest" >&2
		exit 2
		;;
	*) dump=$1 ;;
	esac
	shift
done
if [ -z "$dump" ] || { [ -z "$yes" ] && [ -z "$dry" ]; }; then
	echo "usage: $0 [--dry-run] --yes [--release R] DUMP|latest  (DUMP: a file name in /root/backups/hindsight)" >&2
	exit 2
fi
case $dump in */* | *[!A-Za-z0-9._-]*)
	echo "restore: DUMP is a file name in /root/backups/hindsight" >&2
	exit 2
	;;
esac
case $release in */* | .* | *[!A-Za-z0-9._-]*)
	echo "restore: --release is a directory name in ~openclaw/.hindsight-go/releases" >&2
	exit 2
	;;
esac
if [ "$dump" = latest ]; then
	if [ -n "$dry" ]; then
		dump='<newest>'
	else
		dump=$(remote_exec "ls -1t /root/backups/hindsight/hindsight-*.dump | head -n 1")
		dump=${dump##*/}
	fi
fi
on_server_detached "restore $dump into an empty instance${release:+ with release $release}" restore.sh "/root/backups/hindsight/$dump" ${release:+"$release"}
