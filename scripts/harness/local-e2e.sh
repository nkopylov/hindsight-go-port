#!/usr/bin/env bash
# The reference 1.3.3 and the Go server, both with only an LLM configured, so on the default local
# embeddings and reranker; LLM answers from cmd/hsfakellm, one pgvector database each. Retains the
# same items on both and compares the vectors, then puts both servers on Python's database and on
# Go's, and compares their recalls (scripts/harness/local_e2e.py). Needs docker, .venv-ref (setup-ref.sh) and
# LOCAL_ML_SITE, a site-packages directory with torch and sentence-transformers of upstream's uv.lock.
#
# Env: OUT (default runs/local-e2e), HF_HOME (the models' cache), REF_PY (default .venv-ref/bin/python).
set -euo pipefail

root=$(cd "$(dirname "$0")/../.." && pwd)
cd "$root"
out=${OUT:-runs/local-e2e}
py=${REF_PY:-$root/.venv-ref/bin/python}
: "${LOCAL_ML_SITE:?the site-packages directory with sentence-transformers}"
pg=hslocal-e2e-pg
p_pg=18913 p_py=18914 p_go=18915 p_fake=18916
mkdir -p "$out/bin" "$out/cwd"
out=$(cd "$out" && pwd)
: > "$out/cwd/.env"
pids=()
servers=()
log() { printf '==> %s\n' "$*" >&2; }

# shellcheck disable=SC2329 # the EXIT trap calls it
cleanup() {
	for p in "${servers[@]}" "${pids[@]}"; do kill "$p" 2>/dev/null || true; done
	docker rm -f "$pg" >/dev/null 2>&1 || true
}
trap cleanup EXIT

wait_http() {
	for _ in $(seq 150); do
		curl -sf "$1" >/dev/null 2>&1 && return 0
		sleep 2
	done
	echo "not ready: $1" >&2
	return 1
}

log "postgres"
docker rm -f "$pg" >/dev/null 2>&1 || true
docker run -d --name "$pg" -p "127.0.0.1:$p_pg:5432" -e POSTGRES_PASSWORD=hs -e POSTGRES_USER=hs \
	pgvector/pgvector:0.8.7-pg18 >/dev/null
for _ in $(seq 60); do docker exec "$pg" pg_isready -U hs -h 127.0.0.1 >/dev/null 2>&1 && break; sleep 1; done
for db in py go; do docker exec "$pg" psql -qU hs -c "CREATE DATABASE $db" >/dev/null; done
dsn() { echo "postgresql://hs:hs@127.0.0.1:$p_pg/$1"; }

log "build"
go build -o "$out/bin/hindsight-api" ./cmd/hindsight-api
go build -o "$out/bin/hsfakellm" ./cmd/hsfakellm
"$out/bin/hsfakellm" -port "$p_fake" > "$out/fakellm.log" 2>&1 &
pids+=($!)

common=(
	PATH=/usr/bin:/bin HOME="$HOME" PYTHONDONTWRITEBYTECODE=1 HF_HOME="${HF_HOME:-$HOME/.cache/huggingface}"
	HINDSIGHT_API_HOST=127.0.0.1
	HINDSIGHT_API_LLM_PROVIDER=openai
	HINDSIGHT_API_LLM_MODEL=fake
	HINDSIGHT_API_LLM_API_KEY=dummy
	"HINDSIGHT_API_LLM_BASE_URL=http://127.0.0.1:$p_fake/v1"
	HINDSIGHT_API_ENABLE_AUTO_CONSOLIDATION=false
	HINDSIGHT_API_LLM_MAX_CONCURRENT=1
	HINDSIGHT_API_RETAIN_MAX_CONCURRENT=1
	HINDSIGHT_API_KB_EMBEDDINGS_PROVIDER=text
)
# start PYTHON_DB GO_DB
start() {
	log "Python on $1, Go on $2"
	(cd "$out/cwd" && exec env -i "${common[@]}" PYTHONPATH="$LOCAL_ML_SITE" HINDSIGHT_API_PORT=$p_py HINDSIGHT_API_WORKER_ID=py \
		HINDSIGHT_API_DATABASE_URL="$(dsn "$1")" "$py" -m hindsight_api.main > "$out/py-on-$1.log" 2>&1) &
	servers=($!)
	(cd "$out/cwd" && exec env -i "${common[@]}" HINDSIGHT_API_PORT=$p_go HINDSIGHT_API_WORKER_ID=go \
		HINDSIGHT_API_DATABASE_URL="$(dsn "$2")" "$out/bin/hindsight-api" > "$out/go-on-$2.log" 2>&1) &
	servers+=($!)
	wait_http "http://127.0.0.1:$p_py/health"
	wait_http "http://127.0.0.1:$p_go/health"
}
compare() {
	local mode=$1 name=$2
	shift 2
	"$py" scripts/harness/local_e2e.py "$mode" --py "http://127.0.0.1:$p_py" --go "http://127.0.0.1:$p_go" \
		--out "$out/$name.json" --db "$@" || status=1
	kill "${servers[@]}"
	wait "${servers[@]}" 2>/dev/null || true
}

status=0
start py go
compare seed seed "$(dsn py)" "$(dsn go)"
start py py
compare same both-on-py "$(dsn py)"
start go go
compare same both-on-go "$(dsn go)"
log "reports: $out/{seed,both-on-py,both-on-go}.json (exit $status)"
exit "$status"
