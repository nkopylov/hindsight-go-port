#!/bin/bash
# Runs the server and the web UI (allinone.Dockerfile). A SIGTERM, or the end of either, stops both;
# the server starts and stops the embedded Postgres itself.
set -u

data="$HOME/.pg0"
if [[ ${HINDSIGHT_API_DATABASE_URL:-pg0} == pg0* && ! -w $data ]]; then
	echo "$data is not writable by UID $(id -u). Use a named volume (-v hindsight-data:$data)," \
		"or give the host directory to UID 1000 (sudo chown -R 1000:1000 DIRECTORY)." >&2
	exit 1
fi

stopping=
trap 'stopping=1' TERM INT

hindsight-api &
api=$!

export HINDSIGHT_CP_DATAPLANE_API_URL="${HINDSIGHT_CP_DATAPLANE_API_URL:-http://127.0.0.1:${HINDSIGHT_API_PORT:-8888}${HINDSIGHT_API_BASE_PATH:-}}"
HOSTNAME=0.0.0.0 PORT="${HINDSIGHT_CP_PORT:-9999}" node /app/control-plane/server.js &
ui=$!

wait -n
code=$?
trap '' TERM INT
kill -TERM "$api" "$ui" 2>/dev/null
wait "$api"
api_code=$?
wait "$ui"
[[ -n $stopping ]] && code=$api_code
exit "$code"
