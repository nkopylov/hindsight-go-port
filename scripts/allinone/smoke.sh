#!/usr/bin/env bash
# Tests the all-in-one image with the fake model: start, retain, recall, reflect, web UI, stop, restart.
#   scripts/allinone/smoke.sh [IMAGE]     without IMAGE it builds one from source
# ARCH=amd64|arm64 selects another platform than Docker's own.
set -euo pipefail
cd "$(dirname "$0")/../.."

arch=${ARCH:-$(docker version -f '{{.Server.Arch}}')}
name=hs-allinone-smoke-$$
work=$(mktemp -d)
image=${1:-$name}
cleanup() {
	docker rm -f "$name" "$name-llm" >/dev/null 2>&1 || true
	docker volume rm "$name" >/dev/null 2>&1 || true
	docker network rm "$name" >/dev/null 2>&1 || true
	[ "$image" != "$name" ] || docker rmi "$image" >/dev/null 2>&1 || true
	rm -r "$work"
}
trap cleanup EXIT
fail() {
	echo "FAIL: $*" >&2
	docker logs "$name" 2>&1 | tail -40 >&2
	exit 1
}

export CGO_ENABLED=0 GOOS=linux GOARCH=$arch
go build -trimpath -ldflags '-s -w' -o "$work/" ./cmd/hsfakellm
if [ $# -eq 0 ]; then
	mkdir -p "$work/ctx/linux/$arch" "$work/ctx/scripts/allinone"
	go build -trimpath -ldflags '-s -w' -o "$work/ctx/linux/$arch/" ./cmd/hindsight-api ./cmd/hindsight-admin ./cmd/hshealth
	cp LICENSE NOTICE.md "$work/ctx/"
	cp scripts/allinone/start.sh "$work/ctx/scripts/allinone/"
	docker build -q --platform "linux/$arch" -f allinone.Dockerfile -t "$image" "$work/ctx"
fi

docker network create "$name" >/dev/null
docker run -d --name "$name-llm" --platform "linux/$arch" --network "$name" --no-healthcheck \
	-v "$work/hsfakellm:/hsfakellm:ro" "$image" /hsfakellm -host 0.0.0.0 -port 18080 -reflect >/dev/null
docker run -d --name "$name" --platform "linux/$arch" --network "$name" -p 127.0.0.1::8888 -p 127.0.0.1::9999 \
	-v "$name:/home/hindsight/.pg0" -e HINDSIGHT_API_LLM_API_KEY=x \
	-e "HINDSIGHT_API_LLM_BASE_URL=http://$name-llm:18080/v1" \
	-e "HINDSIGHT_API_EMBEDDINGS_OPENAI_BASE_URL=http://$name-llm:18080/v1" "$image" >/dev/null

wait_healthy() {
	for _ in $(seq 120); do
		[ "$(docker inspect -f '{{.State.Health.Status}}' "$name")" != healthy ] || break
		[ "$(docker inspect -f '{{.State.Running}}' "$name")" = true ] || fail "the container stopped"
		sleep 1
	done
	api=http://$(docker port "$name" 8888) ui=http://$(docker port "$name" 9999)
	curl -fsS "$api/health" >/dev/null || fail "not healthy"
}
post() { curl -fsS "$api/v1/default/banks/smoke/$1" -H 'Content-Type: application/json' -d "$2" || fail "$1"; }
expect() { grep -q "$1" <<<"$2" || fail "$3: no $1 in $2"; }

wait_healthy
post memories '{"items":[{"content":"Alice moved to Berlin and works as a nurse."}]}' >/dev/null
expect Berlin "$(post memories/recall '{"query":"Where does Alice live?"}')" recall
expect Berlin "$(post reflect '{"query":"Where does Alice live?"}')" reflect
expect '"smoke"' "$(curl -fsS "$ui/api/banks")" "the UI's bank list"
expect '<title>' "$(curl -fsSL "$ui/en/dashboard")" "the UI's page"
[ "$(docker exec "$name" id -u)" = 1000 ] || fail "runs as another user than UID 1000"

docker stop "$name" >/dev/null
[ "$(docker inspect -f '{{.State.ExitCode}}' "$name")" = 0 ] || fail "stop: exit code is not 0"
expect 'Embedded PostgreSQL stopped' "$(docker logs "$name" 2>&1)" stop

docker start "$name" >/dev/null
wait_healthy
expect Berlin "$(post memories/recall '{"query":"Where does Alice live?"}')" "recall after a restart"
echo "ok: $image linux/$arch, $(docker image inspect -f '{{.Size}}' "$image" | awk '{printf "%.0f MB", $1 / 1e6}')"
