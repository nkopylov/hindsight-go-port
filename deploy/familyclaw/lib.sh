# shellcheck shell=sh disable=SC2034,SC2154
# Sourced by install.sh, rollback.sh, status.sh and pin.sh (the caller sets kit to this directory).
# FAMILYCLAW_HOST: ssh alias (default familyclaw), or docker:<container> for the systemd container test.
# DF_GOARCH: target architecture of the build (default amd64; familyclaw is x86_64).
root=$(cd "$kit/../.." && pwd)
# shellcheck source=scripts/harness/familyclaw-lib.sh
. "$root/scripts/harness/familyclaw-lib.sh"
GOARCH_TARGET=${DF_GOARCH:-amd64}
GO_WORKER_ID=familyclaw-go
dry=

# remote_exec CMD: runs CMD (a shell command line) on the server as root; stdin passes through.
remote_exec() {
	case $FC_HOST in
	docker:*) docker exec -i "${FC_HOST#docker:}" sh -c "$1" ;;
	*) fc_ssh "$1" ;;
	esac
}

# on_server TITLE SCRIPT [ARG...]: runs remote/common.sh + remote/SCRIPT on the server with ARGs (plain
# tokens). In dry-run mode prints the command and the script instead.
on_server() {
	title=$1
	script=$kit/remote/$2
	shift 2
	if [ -n "$dry" ]; then
		printf '\n### %s\n$ ssh %s sh -s -- %s  <<< remote/common.sh + remote/%s\n' "$title" "$FC_HOST" "$*" "$(basename "$script")"
		sed -e '/^#!/d' -e 's/^/  | /' "$script"
		return 0
	fi
	echo "familyclaw: $title" >&2
	cat "$kit/remote/common.sh" "$script" | remote_exec "sh -s -- $*"
}

# send_tar TITLE DIR DEST: copies the contents of local DIR into DEST on the server (root, mode kept).
send_tar() {
	untar="rm -rf $3 && mkdir -p $3 && tar --no-same-owner -C $3 -xf -"
	if [ -n "$dry" ]; then
		printf '\n### %s\n$ tar -C %s -cf - . | ssh %s "%s"\n' "$1" "$2" "$FC_HOST" "$untar"
		(cd "$2" && find . -type f | sort | sed 's/^/  | /')
		return 0
	fi
	echo "familyclaw: $1" >&2
	COPYFILE_DISABLE=1 tar -C "$2" -cf - . | remote_exec "$untar"
}
