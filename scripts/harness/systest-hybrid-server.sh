#!/usr/bin/env bash
# HINDSIGHT_SYSTEST_SERVER_CMD for the hybrid topology (plan phase 6 §0, D14): Python and the Go server on
# ports of their own, hsfront on HINDSIGHT_API_PORT (Go first, 501 -> Python). The Go side gets its own
# worker id and claims only ported operation types, as on prod.
#   HINDSIGHT_SYSTEST_SERVER_CMD="scripts/harness/systest-hybrid-server.sh" scripts/harness/run-systest.sh ...
# Needs runs/cache/bin/{hindsight-api,hsfront} (built by the caller) and .venv-ref.
set -euo pipefail
root=$(cd "$(dirname "$0")/../.." && pwd)
front_port=$HINDSIGHT_API_PORT
free_port() { "$root/.venv-ref/bin/python" -I -c 'import socket; s=socket.socket(); s.bind(("127.0.0.1",0)); print(s.getsockname()[1])'; }
py_port=$(free_port)
go_port=$(free_port)

# DV-04: the port runs with the knowledge-bank feature off, as prod does.
export HINDSIGHT_API_ENABLE_KB=false

pids=()
cleanup() { kill "${pids[@]}" 2>/dev/null || true; wait 2>/dev/null || true; }
trap cleanup EXIT
trap 'exit 0' TERM INT

wait_healthy() {
  for _ in $(seq 240); do
    curl -fs "http://127.0.0.1:$1/health" >/dev/null 2>&1 && return 0
    sleep 0.25
  done
  echo "port $1 not healthy" >&2; tail -40 "$2" >&2
  return 1
}

HINDSIGHT_API_PORT=$py_port "$root/.venv-ref/bin/python" -m hindsight_api.main > python.log 2>&1 &
pids+=($!)
wait_healthy "$py_port" python.log

# Python owns the embedded pg0 instance; the Go side connects to it directly.
go_db=$HINDSIGHT_API_DATABASE_URL
case $go_db in
  pg0://*:*) go_db="postgresql://hindsight:hindsight@127.0.0.1:${go_db##*:}/hindsight" ;;
esac
# The shared systest pg0 instance keeps knowledge-bank columns pinned by earlier KB-on runs; with KB off and
# no passages they go back to the unsized column a fresh 1.3.0 schema has, which the Go schema check expects.
psql "$go_db" -qAt -v ON_ERROR_STOP=1 >/dev/null <<'SQL'
DO $$
BEGIN
  IF NOT EXISTS (SELECT 1 FROM public.kb_passages) AND NOT EXISTS (SELECT 1 FROM public.kb_passage_vectors) THEN
    ALTER TABLE public.kb_passages ALTER COLUMN embedding TYPE vector;
    ALTER TABLE public.kb_passage_vectors ALTER COLUMN embedding TYPE vector;
  END IF;
END $$;
SQL
HINDSIGHT_API_RERANKER_PROVIDER=rrf HINDSIGHT_API_DATABASE_URL=$go_db HINDSIGHT_API_PORT=$go_port HINDSIGHT_API_WORKER_ID=systest-hybrid-go HINDSIGHT_GO_WORKER_CLAIM_PORTED_ONLY=true \
  "$root/runs/cache/bin/hindsight-api" > go.log 2>&1 &
pids+=($!)
wait_healthy "$go_port" go.log

"$root/runs/cache/bin/hsfront" -listen "127.0.0.1:$front_port" -go "http://127.0.0.1:$go_port" \
  -python "http://127.0.0.1:$py_port" -log hsfront.jsonl > hsfront.log 2>&1 &
pids+=($!)
wait "${pids[@]}"
