# shellcheck shell=bash
# Sourced by familyclaw-export.sh and nightly-familyclaw.sh. Read-only access to prod familyclaw (17 preamble).
# FAMILYCLAW_HOST: ssh alias (default familyclaw). FAMILYCLAW_SSH_AGENT: agent socket; default $SSH_AUTH_SOCK,
# the launchd agent, because ~/.ssh/config points Host * at the 1Password agent, which a batch shell cannot use.

FC_HOST=${FAMILYCLAW_HOST:-familyclaw}
FC_AGENT=${FAMILYCLAW_SSH_AGENT:-${SSH_AUTH_SOCK:-}}
FC_PG_BIN=/home/openclaw/.pg0/installation/18.7.0/bin
FC_VENV=/home/openclaw/.hindsight-server/venv
FC_PGENV='PGPASSWORD=hindsight PGOPTIONS="-c default_transaction_read_only=on"'
FC_PGCONN='-h 127.0.0.1 -p 5432 -U hindsight -d hindsight'

fc_ssh() {
	ssh -o BatchMode=yes -o ConnectTimeout=20 -o ServerAliveInterval=15 -o IdentityAgent="$FC_AGENT" "$FC_HOST" "$@"
}

# fc_psql [psql args] < file.sql
fc_psql() {
	fc_ssh "$FC_PGENV $FC_PG_BIN/psql -X -q -v ON_ERROR_STOP=1 $FC_PGCONN $*"
}

# fc_venv_py [args] < script.py: the prod hindsight interpreter, isolated, no .pyc writes.
fc_venv_py() {
	fc_ssh "cd /tmp && sudo -u openclaw env -i PYTHONDONTWRITEBYTECODE=1 $FC_VENV/bin/python3 -I - $*"
}

# fc_tunnel_open PORT: forwards 127.0.0.1:PORT to prod Postgres; sets FC_TUNNEL_PID.
fc_tunnel_open() {
	ssh -o BatchMode=yes -o ConnectTimeout=20 -o ExitOnForwardFailure=yes -o ServerAliveInterval=15 \
		-o IdentityAgent="$FC_AGENT" -N -L "127.0.0.1:$1:127.0.0.1:5432" "$FC_HOST" &
	FC_TUNNEL_PID=$!
	i=0
	while ! nc -z 127.0.0.1 "$1" 2>/dev/null; do
		i=$((i + 1))
		if [ "$i" -gt 60 ] || ! kill -0 "$FC_TUNNEL_PID" 2>/dev/null; then
			return 1
		fi
		sleep 0.5
	done
}

fc_tunnel_close() {
	if [ -n "${FC_TUNNEL_PID:-}" ]; then
		kill "$FC_TUNNEL_PID" 2>/dev/null || true
		wait "$FC_TUNNEL_PID" 2>/dev/null || true
		FC_TUNNEL_PID=
	fi
}

# libpq URL of the tunnelled prod database; every session is read-only.
fc_url() {
	echo "postgres://hindsight:hindsight@127.0.0.1:$1/hindsight?sslmode=disable&default_transaction_read_only=on"
}
