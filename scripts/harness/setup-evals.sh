#!/usr/bin/env bash
# Exports hindsight-system-evals and the Python client at v1.3.0 to .ref-v1.3.0 and syncs the suite's venv
# from its own uv.lock (plan P0.25: the evals are the client, run from the tag, not the reference).
set -euo pipefail

root=$(cd "$(dirname "$0")/../.." && pwd)
cd "$root"

TAG=v1.3.0
log() { printf '==> %s\n' "$*" >&2; }

mkdir -p .ref-v1.3.0
if [ ! -d .ref-v1.3.0/hindsight-clients/python ]; then
	log "client from $TAG"
	git -C reference archive "$TAG" hindsight-clients/python | tar -x -C .ref-v1.3.0
fi
log "hindsight-system-evals from $TAG"
rm -rf .ref-v1.3.0/hindsight-system-evals
git -C reference archive "$TAG" hindsight-system-evals | tar -x -C .ref-v1.3.0
log "suite venv"
(cd .ref-v1.3.0/hindsight-system-evals && uv sync --frozen --no-config)
log "done"
