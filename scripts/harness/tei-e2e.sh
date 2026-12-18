#!/usr/bin/env bash
# The reference 1.3.0 and the Go server on the same two Text Embeddings Inference servers (embeddings
# BAAI/bge-small-en-v1.5, reranker hindsight-ai/hs-rerank-1), LLM answers from cmd/hsfakellm, one
# pgvector database each. Retains the same items on both, compares the stored vectors and the
# recall order (scripts/harness/tei_e2e.py). Needs docker and .venv-ref (setup-ref.sh).
#
# Env: TEI_IMAGE (default the original's cpu-1.9.3; on arm64 hosts cpu-arm64-1.9.4 runs natively),
# TEI_PLATFORM (default linux/amd64), OUT (default runs/tei-e2e), KEEP=1 leaves the containers up,
# TEI_EMBED_URL / TEI_RERANK_URL use running TEI servers instead of starting them.
set -euo pipefail

root=$(cd "$(dirname "$0")/../.." && pwd)
cd "$root"
out=${OUT:-runs/tei-e2e}
image=${TEI_IMAGE:-ghcr.io/huggingface/text-embeddings-inference:cpu-1.9.3}
platform=${TEI_PLATFORM:-linux/amd64}
prefix=hstei-e2e
p_embed=18901 p_rerank=18902 p_pg=18903 p_py=18904 p_go=18905 p_fake=18906
py=.venv-ref/bin/python
mkdir -p "$out/bin" "$out/py-cwd" "$out/go-cwd"
: > "$out/py-cwd/.env"
pids=()
containers=()
log() { printf '==> %s\n' "$*" >&2; }

# shellcheck disable=SC2329 # the EXIT trap calls it
cleanup() {
	for p in "${pids[@]}"; do kill "$p" 2>/dev/null || true; done
	if [ "${KEEP:-0}" != 1 ] && [ ${#containers[@]} -gt 0 ]; then
		docker rm -f "${containers[@]}" >/dev/null 2>&1 || true
	fi
}
trap cleanup EXIT

wait_http() {
	local url=$1 tries=${2:-300}
	for _ in $(seq "$tries"); do
		curl -sf "$url" >/dev/null 2>&1 && return 0
		sleep 2
	done
	echo "not ready: $url" >&2
	return 1
}

tei() {
	local name=$1 port=$2 model=$3
	docker rm -f "$prefix-$name" >/dev/null 2>&1 || true
	docker run -d --name "$prefix-$name" --platform "$platform" -p "127.0.0.1:$port:80" \
		-v "$prefix-cache:/data" "$image" --model-id "$model" --auto-truncate >/dev/null
	containers+=("$prefix-$name")
}

embed_url=${TEI_EMBED_URL:-}
rerank_url=${TEI_RERANK_URL:-}
if [ -z "$embed_url" ]; then
	log "TEI $image ($platform): BAAI/bge-small-en-v1.5"
	tei embed "$p_embed" BAAI/bge-small-en-v1.5
	embed_url=http://127.0.0.1:$p_embed
fi
if [ -z "$rerank_url" ]; then
	log "TEI $image ($platform): hindsight-ai/hs-rerank-1"
	tei rerank "$p_rerank" hindsight-ai/hs-rerank-1
	rerank_url=http://127.0.0.1:$p_rerank
fi

log "postgres"
docker rm -f "$prefix-pg" >/dev/null 2>&1 || true
docker run -d --name "$prefix-pg" -p "127.0.0.1:$p_pg:5432" -e POSTGRES_PASSWORD=hs -e POSTGRES_USER=hs \
	pgvector/pgvector:0.8.7-pg18 >/dev/null
containers+=("$prefix-pg")
for _ in $(seq 60); do docker exec "$prefix-pg" pg_isready -U hs -h 127.0.0.1 >/dev/null 2>&1 && break; sleep 1; done
for db in py go; do docker exec "$prefix-pg" psql -qU hs -c "CREATE DATABASE $db" >/dev/null; done
dsn() { echo "postgresql://hs:hs@127.0.0.1:$p_pg/$1"; }

log "build"
go build -o "$out/bin/hindsight-api" ./cmd/hindsight-api
go build -o "$out/bin/hsfakellm" ./cmd/hsfakellm
"$out/bin/hsfakellm" -port "$p_fake" > "$out/fakellm.log" 2>&1 &
pids+=($!)

log "waiting for TEI ($embed_url, $rerank_url)"
started=$(date +%s)
wait_http "$embed_url/health"
wait_http "$rerank_url/health"
log "TEI ready after $(($(date +%s) - started))s"

common=(
	PATH=/usr/bin:/bin HOME="$HOME"
	HINDSIGHT_API_HOST=127.0.0.1
	HINDSIGHT_API_LLM_PROVIDER=openai
	HINDSIGHT_API_LLM_MODEL=fake
	HINDSIGHT_API_LLM_API_KEY=dummy
	"HINDSIGHT_API_LLM_BASE_URL=http://127.0.0.1:$p_fake/v1"
	HINDSIGHT_API_EMBEDDINGS_PROVIDER=tei
	"HINDSIGHT_API_EMBEDDINGS_TEI_URL=$embed_url"
	HINDSIGHT_API_RERANKER_PROVIDER=tei
	"HINDSIGHT_API_RERANKER_TEI_URL=$rerank_url"
	HINDSIGHT_API_ENABLE_AUTO_CONSOLIDATION=false
	HINDSIGHT_API_LLM_MAX_CONCURRENT=1
	HINDSIGHT_API_RETAIN_MAX_CONCURRENT=1
	HINDSIGHT_API_EMBEDDINGS_MAX_CONCURRENT_REQUESTS=1
	HINDSIGHT_API_WORKER_MAX_SLOTS=1
	HINDSIGHT_API_WORKER_CONSOLIDATION_RESERVED_SLOTS=0
)
log "reference server :$p_py"
(cd "$out/py-cwd" && exec env -i "${common[@]}" HINDSIGHT_API_PORT=$p_py HINDSIGHT_API_DATABASE_URL="$(dsn py)" \
	"$root/$py" -m hindsight_api.main > ../py.log 2>&1) &
pids+=($!)
log "Go server :$p_go"
(cd "$out/go-cwd" && exec env -i "${common[@]}" HINDSIGHT_API_PORT=$p_go HINDSIGHT_API_DATABASE_URL="$(dsn go)" \
	"$root/$out/bin/hindsight-api" > ../go.log 2>&1) &
pids+=($!)
wait_http "http://127.0.0.1:$p_py/health" 120
wait_http "http://127.0.0.1:$p_go/health" 120

log "retain and recall on both"
status=0
"$py" -I scripts/harness/tei_e2e.py --py "http://127.0.0.1:$p_py" --go "http://127.0.0.1:$p_go" \
	--py-db "$(dsn py)" --go-db "$(dsn go)" --out "$out/report.json" || status=$?
log "report: $out/report.json (exit $status)"
exit "$status"
