#!/usr/bin/env bash
# Local rehearsal of the hybrid topology with the real binaries, no keys and no paid calls:
#   hsfront :8888 -> Go hindsight-api :8890 (worker: ported types only) -> 501 -> Python 1.3.0 (.venv-ref) :8889,
#   Python starts its pg0 instance; both talk to hsfakellm (chat and embeddings).
# Env files are layered as systemd does on familyclaw: the production env shape (test/container/python.env),
# a rehearsal layer (fake upstream, local pg0), then the kit's own hybrid-port.env (Python) or
# env/hindsight-go.env (Go). Checks: Hermes-shaped async retains until one is executed by the Go worker;
# that retain queues a consolidation row which either worker executes (observations appear; since P6.2 Go claims
# consolidation too); recall and MCP (39 tools) through :8888 are served by Go, reflect by Go or, on a 501, by Python; status.sql shows no failed
# operation. Then the rollback: hsfront and Go stopped, Python back on :8888 serves recall from the same DB.
# Usage: deploy/familyclaw/test/rehearse.sh [--keep]
set -euo pipefail
kit=$(cd "$(dirname "$0")/.." && pwd)
root=$(cd "$kit/../.." && pwd)
cd "$root"
keep=
[ "${1:-}" = --keep ] && keep=1
out=$root/runs/df3-rehearsal
bin=$out/bin
pgbin=${HS_PG_BIN:-$HOME/.pg0/installation/18.7.0/bin}
pg0cli=$root/.venv-ref/lib/python3.12/site-packages/pg0/bin/pg0
instance=df3-rehearsal
# HS_REHEARSE_PORT_BASE moves the three listeners (front, Python, Go) off 8888-8890 when another program holds them.
base=${HS_REHEARSE_PORT_BASE:-8888}
front=127.0.0.1:$base py=127.0.0.1:$((base + 1)) gosrv=127.0.0.1:$((base + 2))
bank=family
pids=()

cleanup() {
	for p in ${pids[@]+"${pids[@]}"}; do kill "$p" 2>/dev/null || true; done
	for p in ${pids[@]+"${pids[@]}"}; do wait "$p" 2>/dev/null || true; done
	if [ -n "$keep" ]; then
		echo "rehearse: kept $out and pg0 instance $instance (drop it: $pg0cli drop --force --name $instance)"
	else
		"$pg0cli" drop --force --name "$instance" >/dev/null 2>&1 || true
		/bin/rm -rf "$out"
	fi
}
trap cleanup EXIT

fails=0
check() {
	if eval "$2"; then echo "PASS $1"; else
		echo "FAIL $1"
		fails=$((fails + 1))
	fi
}
die() {
	echo "rehearse: $*" >&2
	exit 1
}
wait_http() { # URL SECONDS
	local n=0
	until curl -sf -o /dev/null --max-time 5 "$1"; do
		n=$((n + 1))
		[ "$n" -lt "$2" ] || return 1
		sleep 1
	done
}
for p in "$base" $((base + 1)) $((base + 2)); do
	! lsof -nP -iTCP:"$p" -sTCP:LISTEN >/dev/null 2>&1 || die "port $p is busy"
done
/bin/rm -rf "$out"
mkdir -p "$bin"
"$pg0cli" drop --force --name "$instance" >/dev/null 2>&1 || true
go build -o "$bin/" ./cmd/hindsight-api ./cmd/hsfront ./cmd/hsfakellm
pgport=$(python3 -I -c 'import socket; s = socket.socket(); s.bind(("127.0.0.1", 0)); print(s.getsockname()[1])')
db=postgresql://hindsight:hindsight@127.0.0.1:$pgport/hindsight
q() { "$pgbin/psql" -X -q -At -F $'\t' -v ON_ERROR_STOP=1 -d "$db" -c "$1"; }

"$bin/hsfakellm" -reflect >"$out/fakellm.log" 2>&1 &
pids+=($!)
for _ in $(seq 50); do
	fake=$(sed -n 's/^hsfakellm listening on //p' "$out/fakellm.log")
	[ -n "$fake" ] && break
	sleep 0.1
done
[ -n "$fake" ] || die "hsfakellm did not start"

cat >"$out/rehearsal.env" <<EOF
HINDSIGHT_API_LLM_BASE_URL=$fake
HINDSIGHT_API_EMBEDDINGS_PROVIDER=openai
HINDSIGHT_API_EMBEDDINGS_OPENAI_MODEL=openai/text-embedding-3-small
HINDSIGHT_API_EMBEDDINGS_OPENAI_API_KEY=dummy
HINDSIGHT_API_EMBEDDINGS_OPENAI_BASE_URL=$fake
HINDSIGHT_API_DATABASE_URL=pg0://$instance:$pgport
EOF
printf 'HINDSIGHT_API_DATABASE_URL=%s\n' "$db" >"$out/go-rehearsal.env"
printf 'HINDSIGHT_API_PORT=%s\n' "$base" >"$out/port-front.env"
printf 'HINDSIGHT_API_PORT=%s\n' $((base + 1)) >"$out/port-python.env"
printf 'HINDSIGHT_API_PORT=%s\n' $((base + 2)) >>"$out/go-rehearsal.env"

# start LOG ENVFILE... -- CMD [ARG...]: runs CMD with only the layered env files (later files win); sets lastpid
start() {
	local log=$1
	shift
	# shellcheck disable=SC2016
	env -i PATH="$PATH" HOME="$HOME" TZ=UTC sh -c 'while [ "$1" != -- ]; do set -a; . "$1"; set +a; shift; done; shift; exec "$@"' \
		sh "$@" >"$log" 2>&1 &
	lastpid=$!
	pids+=("$lastpid")
}
pyenv=("$kit/test/container/python.env" "$out/rehearsal.env")
start "$out/python.log" "${pyenv[@]}" "$kit/units/hindsight.service.d/hybrid-port.env" "$out/port-python.env" -- "$root/.venv-ref/bin/hindsight-api"
pypid=$lastpid
wait_http "http://$py/health" 240 || die "Python did not come up on $py (log $out/python.log)"
start "$out/go.log" "${pyenv[@]}" "$kit/env/hindsight-go.env" "$out/go-rehearsal.env" -- "$bin/hindsight-api"
gopid=$lastpid
wait_http "http://$gosrv/health" 120 || die "Go did not come up on $gosrv (log $out/go.log)"
start "$out/hsfront.err" -- "$bin/hsfront" -listen "$front" -go "http://$gosrv" -python "http://$py" -log "$out/hsfront.jsonl"
frontpid=$lastpid
wait_http "http://$front/healthz" 30 || die "hsfront did not come up on $front"

check "Python listens on its hybrid port (hybrid-port.env layered last)" "curl -sf -o /dev/null http://$py/health"
check "the pg0 instance started empty" "[ \"\$(q 'SELECT count(*) FROM async_operations')\" = 0 ]"
check "Go worker id and claim filter from env/hindsight-go.env" \
	"grep -q 'Worker id: familyclaw-go' '$out/go.log' && grep -q 'Worker claims only operation types' '$out/go.log'"
check "GET /v1/version through hsfront is 200" "[ \"\$(curl -s -o /dev/null -w '%{http_code}' http://$front/v1/version)\" = 200 ]"

facts=("Mira's birthday is on March 14." "Mira prefers daisies to roses." "The family car is a blue Skoda Octavia."
	"Clara works as an architect in Munich." "Tomas goes swimming every Tuesday evening." "The kids' school starts at 8:00."
	"The dentist appointment is on December 18." "Grandma lives in Hamburg." "The flat has a balcony facing south."
	"Mira is allergic to cats." "The family plans a trip to Lake Garda in July." "Tomas's favourite tea is oolong.")
n=0
for fact in "${facts[@]}"; do
	n=$((n + 1))
	# both workers poll every 500 ms; a random pause keeps the submit out of phase with either of them
	sleep "0.$((RANDOM % 10))"
	op=$(uuidgen | tr '[:upper:]' '[:lower:]')
	content=$(jq -cn --arg u "User: $fact" --arg a "Assistant: noted." \
		'[{role: "user", content: $u, timestamp: "2026-12-09T10:00:00+01:00"}, {role: "assistant", content: $a, timestamp: "2026-12-09T10:00:00+01:00"}] | tojson')
	body=$(jq -cn --argjson c "$content" --arg op "$op" --arg doc "rehearsal-session-$n" '{items: [{content: $c,
		metadata: {session_id: $doc, platform: "telegram"}, timestamp: "2026-12-09T10:00:00+01:00",
		context: "conversation between Hermes Agent and the User", update_mode: "append", document_id: $doc,
		tags: ["session:\($doc)"], observation_scopes: "shared"}], async: true, operation_id: $op}')
	code=$(curl -s -o "$out/retain-$n.json" -w '%{http_code}' -X POST -H 'Content-Type: application/json' \
		-H 'User-Agent: hindsight-hermes/1.2.4' -d "$body" "http://$front/v1/default/banks/$bank/memories")
	[ "$code" = 200 ] || die "retain $n answered $code: $(cat "$out/retain-$n.json")"
	status=
	for _ in $(seq 120); do
		status=$(curl -s "http://$front/v1/default/banks/$bank/operations/$op" | jq -r '.status')
		case $status in completed | failed) break ;; esac
		sleep 0.5
	done
	[ "$status" = completed ] || die "retain $n ended $status"
	for _ in $(seq 120); do
		[ "$(q "SELECT count(*) FROM async_operations WHERE operation_type = 'consolidation' AND status IN ('pending', 'processing')")" = 0 ] && break
		sleep 0.5
	done
done
split=$(q "SELECT CASE WHEN worker_id = 'familyclaw-go' THEN 'go' ELSE 'python' END, count(*) FROM async_operations WHERE operation_type = 'retain' AND worker_id IS NOT NULL GROUP BY 1 ORDER BY 1" | tr '\t\n' '= ')
echo "rehearse: retain executions by worker: $split"
go_retain=$(q "SELECT operation_id FROM async_operations WHERE operation_type = 'retain' AND worker_id = 'familyclaw-go' ORDER BY completed_at LIMIT 1")
check "a retain sent through hsfront was executed by the Go worker ($n retains sent: $split)" "[ -n '$go_retain' ]"
check "every retain completed" "[ \"\$(q \"SELECT count(*) FROM async_operations WHERE operation_type IN ('retain', 'batch_retain') AND status <> 'completed'\")\" = 0 ]"
if [ -n "$go_retain" ]; then
	check "that retain queued a consolidation row while it ran (Go retain path)" \
		"[ \"\$(q \"SELECT count(*) FROM async_operations c, async_operations r WHERE r.operation_id = '$go_retain' AND c.operation_type = 'consolidation' AND c.created_at BETWEEN r.claimed_at AND r.completed_at\")\" -ge 1 ]"
fi
cons=$(q "SELECT CASE WHEN worker_id = 'familyclaw-go' THEN 'go' ELSE 'python' END, count(*) FROM async_operations WHERE operation_type = 'consolidation' AND status = 'completed' GROUP BY 1 ORDER BY 1" | tr '\t\n' '= ')
echo "rehearse: consolidations completed by worker: $cons"
check "every consolidation completed" \
	"[ \"\$(q \"SELECT count(*) FROM async_operations WHERE operation_type = 'consolidation' AND status = 'completed'\")\" -ge 1 ] && [ \"\$(q \"SELECT count(*) FROM async_operations WHERE operation_type = 'consolidation' AND status NOT IN ('completed', 'cancelled')\")\" = 0 ]"
check "consolidation produced observations" "[ \"\$(q \"SELECT count(*) FROM memory_units WHERE bank_id = '$bank' AND fact_type = 'observation'\")\" -ge 1 ]"
check "the Go worker claimed only ported types" \
	"[ \"\$(q \"SELECT count(*) FROM async_operations WHERE worker_id = 'familyclaw-go' AND operation_type NOT IN ('retain', 'graph_maintenance', 'consolidation', 'refresh_mental_model', 'webhook_delivery')\")\" = 0 ]"

recall='{"query":"When is Mira'"'"'s birthday?","types":["observation","world"],"budget":"mid","max_tokens":4096}'
code=$(curl -s -o "$out/recall.json" -w '%{http_code}' -X POST -H 'Content-Type: application/json' -d "$recall" "http://$front/v1/default/banks/$bank/memories/recall")
check "recall through hsfront: 200 with results" "[ '$code' = 200 ] && [ \"\$(jq '.results | length' '$out/recall.json')\" -ge 1 ]"
check "recall was served by Go" "grep -F '/memories/recall\"' '$out/hsfront.jsonl' | tail -n 1 | grep -q '\"side\":\"go\"'"
mcp() { # BODY [SESSION]: one JSON-RPC message to /mcp/ through hsfront; prints the data lines, headers in $out/mcp.h
	curl -s -D "$out/mcp.h" -X POST -H 'Content-Type: application/json' -H 'Accept: application/json, text/event-stream' \
		${2:+-H "mcp-session-id: $2"} -d "$1" "http://$front/mcp/" | sed -n 's/^data: //p'
}
mcp '{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-03-26","capabilities":{},"clientInfo":{"name":"rehearse","version":"0"}}}' >"$out/mcp-init.json"
sid=$(tr -d '\r' <"$out/mcp.h" | sed -n 's/^[Mm]cp-[Ss]ession-[Ii]d: //p')
mcp '{"jsonrpc":"2.0","method":"notifications/initialized"}' "$sid" >/dev/null
mcp '{"jsonrpc":"2.0","id":2,"method":"tools/list","params":{}}' "$sid" >"$out/mcp-tools.json"
check "MCP through hsfront: served by Go with the 39 memory tools" \
	"[ \"\$(jq '.result.tools | length' '$out/mcp-tools.json')\" = 39 ] && [ \"\$(grep -c '\"path\":\"/mcp/' '$out/hsfront.jsonl')\" -ge 3 ] && ! grep '\"path\":\"/mcp/' '$out/hsfront.jsonl' | grep -qv '\"side\":\"go\"'"
code=$(curl -s -o "$out/reflect.json" -w '%{http_code}' -X POST -H 'Content-Type: application/json' \
	-d '{"query":"What flowers does Mira like?","budget":"low"}' "http://$front/v1/default/banks/$bank/reflect")
reflect_code=$code
echo "rehearse: reflect through hsfront answered $code"
check "reflect through hsfront: served by Go (phase 5), or replayed to Python after a Go 501" \
	"grep -F '/reflect\"' '$out/hsfront.jsonl' | tail -n 1 | grep -Eq '\"side\":\"go\".*\"status\":$code|\"side\":\"python\".*\"status\":$code,\"go_status\":501'"

{ cat "$kit/remote/common.sh"; echo "PG_BIN=$pgbin"; sed '/^#!/d' "$kit/remote/canary.sh"; } >"$out/canary.sh"
check "canary.sh in hs-canary: Go retain, Go consolidation, observation, recall, Go refresh, bank deleted" \
	"CANARY_PG_PORT=$pgport CANARY_FRONT=http://$front sh '$out/canary.sh' 12 >'$out/canary.txt' 2>&1"
sed 's/^/  canary  /' "$out/canary.txt"

"$pgbin/psql" -X -q -At -F $'\t' -v ON_ERROR_STOP=1 -v hours=24 -v go_worker=familyclaw-go -d "$db" -f "$kit/remote/status.sql" >"$out/status.txt"
sed 's/^/  status.sql  /' "$out/status.txt"
check "status.sql: no failed operation, nothing processing" \
	"grep -q \$'^ops_failed_window\\t0\$' '$out/status.txt' && ! grep -q '^ops_processing_' '$out/status.txt'"
jq -s -r -f "$kit/hsfront-summary.jq" "$out/hsfront.jsonl" | sed 's/^/  hsfront  /'

kill "$frontpid" "$gopid"
wait "$frontpid" 2>/dev/null || true
wait "$gopid" 2>/dev/null || true
kill "$pypid"
wait "$pypid" 2>/dev/null || true
start "$out/python-rollback.log" "${pyenv[@]}" "$out/port-front.env" -- "$root/.venv-ref/bin/hindsight-api"
wait_http "http://$front/health" 240 || die "Python did not come back on $front"
code=$(curl -s -o "$out/recall-python.json" -w '%{http_code}' -X POST -H 'Content-Type: application/json' -d "$recall" "http://$front/v1/default/banks/$bank/memories/recall")
check "rollback: Python alone on the front port serves recall from the hybrid's DB" "[ '$code' = 200 ] && [ \"\$(jq '.results | length' '$out/recall-python.json')\" -ge 1 ]"
code=$(curl -s -o "$out/reflect-python.json" -w '%{http_code}' -X POST -H 'Content-Type: application/json' \
	-d '{"query":"What flowers does Mira like?","budget":"low"}' "http://$front/v1/default/banks/$bank/reflect")
check "reflect through hsfront answered as Python alone does ($reflect_code)" \
	"[ '$code' = '$reflect_code' ] && jq -S 'del(.detail)' '$out/reflect.json' >'$out/r1' && jq -S 'del(.detail)' '$out/reflect-python.json' >'$out/r2' && cmp -s '$out/r1' '$out/r2'"
check "rollback: no processing rows left by the Go worker" \
	"[ \"\$(q \"SELECT count(*) FROM async_operations WHERE status = 'processing' AND worker_id = 'familyclaw-go'\")\" = 0 ]"

echo "rehearse: $fails failed${keep:+ (kept $out)}"
[ "$fails" = 0 ]
