#!/usr/bin/env bash
# Rehearsal of the consolidation switch (plan phase 6 P6.2) on a copy of the familyclaw database, no keys,
# no paid calls. Two runs of one Hermes-shaped session (async append retains, each followed by an
# observation,world recall) on two restores of the archive, chat and embeddings from hsfakellm:
#   control  pure Python 1.3.0 on :8888 (pg0 started by Python); at the hold turn Python is restarted while a
#            consolidation it claimed waits on the held LLM call;
#   hybrid   the deployed topology: hsfront :8888 -> Go :8890 -> 501 -> Python :8889, Python owning pg0, env
#            files layered as on familyclaw. It starts on the OLD Go release (consolidation not claimed); at the
#            hold turn the deploy-equivalent restart runs in activate.sh order (stop hsfront, restart Python,
#            restart Go on the NEW release, start hsfront); then the session goes on, Go is pinned off
#            consolidation with HINDSIGHT_GO_WORKER_SKIP_TYPES (the worker.env layer) for two turns, and finally
#            rollback.sh's topology (pure Python on :8888, Go and hsfront stopped) serves the last turns.
# Checks: the held consolidation and the pending rows of the restart moment all end completed, no operation
# completes twice (harness._status_log), the new Go claims consolidation and completes at least one, the pin
# moves consolidation back to Python, rollback serves retain/recall on the resulting DB with no Go row left
# processing, and operations, facts and observations of the session equal the control's. Only counts are
# printed (the copy is private); runs/p62-handover is deleted unless --keep.
# Usage: deploy/familyclaw/test/handover.sh --dump FILE --old-bin DIR [--bank family] [--keep]
#   --old-bin DIR   hindsight-api of the release deployed before the switch (DIR/hindsight-api)
set -euo pipefail
kit=$(cd "$(dirname "$0")/.." && pwd)
root=$(cd "$kit/../.." && pwd)
cd "$root"
dump='' old='' bank=family keep=''
while [ $# -gt 0 ]; do
	case $1 in
	--dump) dump=$2; shift ;;
	--old-bin) old=$2; shift ;;
	--bank) bank=$2; shift ;;
	--keep) keep=1 ;;
	*) echo "usage: $0 --dump FILE --old-bin DIR [--bank family] [--keep]" >&2; exit 2 ;;
	esac
	shift
done
[ -f "$dump" ] && [ -x "$old/hindsight-api" ] || { echo "usage: $0 --dump FILE --old-bin DIR [--bank family] [--keep]" >&2; exit 2; }
dump=$(cd "$(dirname "$dump")" && pwd)/$(basename "$dump")
old=$(cd "$old" && pwd)
out=$root/runs/p62-handover
pgbin=${HS_PG_BIN:-$HOME/.pg0/installation/18.7.0/bin}
pg0cli=$root/.venv-ref/lib/python3.12/site-packages/pg0/bin/pg0
front=127.0.0.1:8888 pyh=127.0.0.1:8889 gosrv=127.0.0.1:8890
gw=familyclaw-go
pids=()

cleanup() {
	for p in "${pids[@]}"; do kill "$p" 2>/dev/null || true; done
	for p in "${pids[@]}"; do wait "$p" 2>/dev/null || true; done
	for i in p62-control p62-hybrid; do "$pg0cli" stop --name "$i" >/dev/null 2>&1 || true; done
	if [ -n "$keep" ]; then
		echo "handover: kept $out and pg0 instances p62-control, p62-hybrid (private data)"
	else
		for i in p62-control p62-hybrid; do "$pg0cli" drop --force --name "$i" >/dev/null 2>&1 || true; done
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
	echo "handover: $*" >&2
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
for p in 8888 8889 8890; do
	! lsof -nP -iTCP:$p -sTCP:LISTEN >/dev/null 2>&1 || die "port $p is busy"
done
/bin/rm -rf "$out"
mkdir -p "$out/new"
go build -o "$out/new/" ./cmd/hindsight-api ./cmd/hsfront ./cmd/hsfakellm
new=$out/new
freeport() { python3 -I -c 'import socket; s = socket.socket(); s.bind(("127.0.0.1", 0)); print(s.getsockname()[1])'; }

# start LOG ENVFILE... -- CMD [ARG...]: CMD with only the layered env files (later files win); sets lastpid
start() {
	local log=$1
	shift
	# shellcheck disable=SC2016
	env -i PATH="$PATH" HOME="$HOME" TZ=UTC sh -c 'while [ "$1" != -- ]; do set -a; . "$1"; set +a; shift; done; shift; exec "$@"' \
		sh "$@" >>"$log" 2>&1 &
	lastpid=$!
	pids+=("$lastpid")
}
# stop PID [SECONDS]: SIGTERM, then SIGKILL after SECONDS (systemd's TimeoutStopSec)
stop() {
	local n=0
	kill "$1" 2>/dev/null || return 0
	while kill -0 "$1" 2>/dev/null; do
		n=$((n + 1))
		if [ "$n" -ge "$((${2:-90} * 10))" ]; then
			kill -9 "$1" 2>/dev/null || true
			break
		fi
		sleep 0.1
	done
	wait "$1" 2>/dev/null || true
}

# setup NAME: restores the archive into pg0 instance NAME (stopped afterwards, Python starts it), hsfakellm
# with a hold on consolidation prompts; sets db, dir, fake, fakepid, env files
setup() {
	name=$1
	dir=$out/$name
	mkdir -p "$dir"
	pgport=$(freeport)
	db=postgresql://hindsight:hindsight@127.0.0.1:$pgport/hindsight
	"$pg0cli" drop --force --name "p62-$name" >/dev/null 2>&1 || true
	"$pg0cli" start --name "p62-$name" --port "$pgport" -u hindsight -P hindsight -n hindsight >"$dir/pg0.log" 2>&1 || die "pg0 start (log $dir/pg0.log)"
	"$pgbin/pg_restore" --no-owner --no-privileges --exit-on-error -d "$db" "$dump" >"$dir/restore.log" 2>&1 || die "pg_restore (log $dir/restore.log)"
	"$pgbin/psql" -X -q -v ON_ERROR_STOP=1 -d "$db" -f harness/sql/status_log_trigger.sql >/dev/null
	"$pg0cli" stop --name "p62-$name" >>"$dir/pg0.log" 2>&1
	hold=$dir/hold
	"$new/hsfakellm" -reflect -hold-file "$hold" -hold-match '### New facts' >"$dir/fakellm.log" 2>&1 &
	fakepid=$!
	pids+=("$fakepid")
	fake=
	for _ in $(seq 50); do
		fake=$(sed -n 's/^hsfakellm listening on //p' "$dir/fakellm.log")
		[ -n "$fake" ] && break
		sleep 0.1
	done
	[ -n "$fake" ] || die "hsfakellm did not start"
	cat >"$dir/rehearsal.env" <<EOF
HINDSIGHT_API_LLM_BASE_URL=$fake
HINDSIGHT_API_EMBEDDINGS_PROVIDER=openai
HINDSIGHT_API_EMBEDDINGS_OPENAI_MODEL=openai/text-embedding-3-small
HINDSIGHT_API_EMBEDDINGS_OPENAI_API_KEY=dummy
HINDSIGHT_API_EMBEDDINGS_OPENAI_BASE_URL=$fake
HINDSIGHT_API_DATABASE_URL=pg0://p62-$name:$pgport
EOF
	printf 'HINDSIGHT_API_DATABASE_URL=%s\n' "$db" >"$dir/go-rehearsal.env"
	printf 'HINDSIGHT_GO_WORKER_SKIP_TYPES=consolidation\n' >"$dir/worker-pin.env"
	pyenv=("$kit/test/container/python.env" "$dir/rehearsal.env")
}
q() { "$pgbin/psql" -X -q -At -F $'\t' -v ON_ERROR_STOP=1 -d "$db" -c "$1"; }

start_python() { # PORT_LAYER...: Python with the production env shape plus the given layers
	start "$dir/python.log" "${pyenv[@]}" "$@" -- "$root/.venv-ref/bin/hindsight-api"
	pypid=$lastpid
}
start_go() { # BIN EXTRA_LAYER...
	local bin=$1
	shift
	start "$dir/go.log" "${pyenv[@]}" "$kit/env/hindsight-go.env" "$dir/go-rehearsal.env" "$@" -- "$bin/hindsight-api"
	gopid=$lastpid
	wait_http "http://$gosrv/health" 120 || die "Go did not come up (log $dir/go.log)"
}
start_front() {
	start "$dir/hsfront.err" -- "$new/hsfront" -listen "$front" -go "http://$gosrv" -python "http://$pyh" -log "$dir/hsfront.jsonl"
	frontpid=$lastpid
	wait_http "http://$front/healthz" 30 || die "hsfront did not come up"
}

facts=("Mira's birthday is on March 14." "Mira prefers daisies to roses." "The family car is a blue Skoda Octavia."
	"Clara works as an architect in Munich." "Tomas goes swimming every Tuesday evening." "The kids' school starts at 8:00."
	"The dentist appointment is on December 18." "Grandma lives in Hamburg." "The flat has a balcony facing south."
	"Mira is allergic to cats." "The family plans a trip to Lake Garda in July." "Tomas's favourite tea is oolong."
	"The plumber comes on Friday at nine." "Clara's bike needs a new chain." "The cat sitter is called Lena."
	"Grandma's birthday is in October.")

# retain N: one Hermes turn into the session document, waits for its operation
retain() {
	local n=$1 op content body code status
	op=$(uuidgen | tr '[:upper:]' '[:lower:]')
	content=$(jq -cn --arg u "User: ${facts[$((n - 1))]}" --arg a "Assistant: noted." \
		'[{role: "user", content: $u, timestamp: "2026-12-11T10:00:00+01:00"}, {role: "assistant", content: $a, timestamp: "2026-12-11T10:00:00+01:00"}] | tojson')
	body=$(jq -cn --argjson c "$content" --arg op "$op" '{items: [{content: $c,
		metadata: {session_id: "p62-session", platform: "telegram"}, timestamp: "2026-12-11T10:00:00+01:00",
		context: "conversation between Hermes Agent and the User", update_mode: "append", document_id: "p62-session",
		tags: ["session:p62-session"], observation_scopes: "shared"}], async: true, operation_id: $op}')
	code=$(curl -s -o "$dir/retain-$n.json" -w '%{http_code}' -X POST -H 'Content-Type: application/json' \
		-H 'User-Agent: hindsight-hermes/1.2.4' -d "$body" "http://$front/v1/default/banks/$bank/memories")
	[ "$code" = 200 ] || die "turn $n: retain answered $code"
	for _ in $(seq 240); do
		status=$(curl -s "http://$front/v1/default/banks/$bank/operations/$op" | jq -r '.status')
		case $status in completed | failed) break ;; esac
		sleep 0.5
	done
	[ "$status" = completed ] || die "turn $n: retain ended $status"
}
quiet() { # waits until nothing is pending (due) or processing
	for _ in $(seq 600); do
		[ "$(q "SELECT count(*) FROM async_operations WHERE (status = 'processing' OR (status = 'pending' AND task_payload IS NOT NULL
			AND (next_retry_at IS NULL OR next_retry_at <= now())))")" = 0 ] && return 0
		sleep 0.5
	done
	die "queue did not settle"
}
recall() {
	local n=$1 code
	code=$(curl -s -o "$dir/recall-$n.json" -w '%{http_code}' -X POST -H 'Content-Type: application/json' \
		-d "$(jq -cn --arg qq "${facts[$((n - 1))]}" '{query: $qq, types: ["observation", "world"], budget: "mid", max_tokens: 4096}')" \
		"http://$front/v1/default/banks/$bank/memories/recall")
	echo "$code $(jq '.results | length' "$dir/recall-$n.json" 2>/dev/null || echo -)" >>"$dir/recalls.txt"
}
turn() {
	retain "$1" && quiet && recall "$1"
	if [ -n "${gopid:-}" ] && kill -0 "$gopid" 2>/dev/null; then ps -o rss= -p "$gopid" >>"$dir/go-rss.txt"; fi
}

# hold_turn N: the turn whose consolidation is held on the LLM call; then turn N+1 runs while it is held,
# so its consolidation waits pending; writes the queue at that moment to $dir/at-restart.txt
hold_turn() {
	local n=$1
	: >"$hold"
	retain "$n"
	for _ in $(seq 600); do
		[ -s "$hold.held" ] && [ "$(q "SELECT count(*) FROM async_operations WHERE operation_type = 'consolidation' AND status = 'processing'")" -ge 1 ] && break
		sleep 0.2
	done
	[ -s "$hold.held" ] || die "no consolidation reached the held LLM call"
	held_op=$(q "SELECT operation_id FROM async_operations WHERE operation_type = 'consolidation' AND status = 'processing' LIMIT 1")
	held_by=$(q "SELECT worker_id FROM async_operations WHERE operation_id = '$held_op'")
	retain "$((n + 1))"
	for _ in $(seq 120); do
		[ "$(q "SELECT count(*) FROM async_operations WHERE operation_type = 'consolidation' AND status = 'pending'")" -ge 1 ] && break
		sleep 0.5
	done
	q "SELECT operation_id, operation_type, status, coalesce(worker_id, '-') FROM async_operations WHERE status IN ('pending', 'processing')
		AND task_payload IS NOT NULL ORDER BY created_at" >"$dir/at-restart.txt"
}
release() { /bin/rm -f "$hold"; }

session_start=''
collect() { # writes the session's operations, facts and observations of the bank to $dir/*.txt
	q "SELECT operation_type || ':' || status || ':' || retry_count FROM async_operations
		WHERE bank_id = '$bank' AND created_at >= '$session_start' ORDER BY 1" >"$dir/ops.txt"
	q "SELECT coalesce(document_id, '-') || '|' || fact_type || '|' || md5(text) FROM memory_units
		WHERE bank_id = '$bank' AND fact_type IN ('world', 'experience') ORDER BY 1" >"$dir/facts.txt"
	q "SELECT md5(text) FROM memory_units WHERE bank_id = '$bank' AND fact_type = 'observation' ORDER BY 1" >"$dir/obs.txt"
	q "SELECT count(*) FROM (SELECT operation_id FROM harness._status_log WHERE new_status = 'completed' GROUP BY operation_id HAVING count(*) > 1) d" >"$dir/double.txt"
	q "SELECT count(*) FROM harness._status_log WHERE old_status IN ('completed', 'failed') AND new_status IS DISTINCT FROM old_status AND new_status IS NOT NULL" >"$dir/reopened.txt"
	"$pgbin/psql" -X -q -At -F $'\t' -v ON_ERROR_STOP=1 -v hours=24 -v go_worker=$gw -d "$db" -f "$kit/remote/status.sql" >"$dir/status.txt"
}
B=6 C=2 D=2 A=4

# --- control: pure Python on :8888
setup control
start_python
wait_http "http://$front/health" 300 || die "Python did not come up (log $dir/python.log)"
session_start=$(q "SELECT now()")
for n in $(seq 1 $A); do turn "$n"; done
hold_turn $((A + 1))
stop "$pypid"
release
start_python
wait_http "http://$front/health" 300 || die "Python did not come back (log $dir/python.log)"
quiet
recall $((A + 1))
recall $((A + 2))
first=$((A + 3))
for n in $(seq "$first" $((first + B + C + D - 1))); do turn "$n"; done
collect
stop "$pypid"
control=$dir
echo "handover: control done ($(wc -l <"$dir/ops.txt" | tr -d ' ') session operations; $(grep '^mental_models_refresh_after_consolidation' "$dir/status.txt" | tr '\t' ' '))"

# --- hybrid: the deployed topology, old release, then the switch
setup hybrid
start_python "$kit/units/hindsight.service.d/hybrid-port.env"
wait_http "http://$pyh/health" 300 || die "Python did not come up on $pyh (log $dir/python.log)"
start_go "$old"
start_front
check "old release: Go claims retain and graph_maintenance only" \
	"grep -q 'Worker claims only operation types retain, graph_maintenance (payloads' '$dir/go.log'"
session_start=$(q "SELECT now()")
for n in $(seq 1 $A); do turn "$n"; done
check "old release: every consolidation so far ran on Python" \
	"[ \"\$(q \"SELECT count(*) FROM async_operations WHERE operation_type = 'consolidation' AND worker_id = '$gw'\")\" = 0 ]"
hold_turn $((A + 1))
check "at the restart Python holds a claimed consolidation (worker $held_by)" "[ -n '$held_op' ] && [ '$held_by' != '$gw' ]"
check "at the restart a second consolidation is pending" "grep -q \$'\\tconsolidation\\tpending\\t' '$dir/at-restart.txt'"
# activate.sh order: stop hsfront, restart Python (stops and starts its pg0), restart Go on the new release, start hsfront
stop "$frontpid"
stop "$pypid"
release
start_python "$kit/units/hindsight.service.d/hybrid-port.env"
wait_http "http://$pyh/health" 300 || die "Python did not come back on $pyh (log $dir/python.log)"
stop "$gopid" 60
: >"$dir/go.log"
start_go "$new"
start_front
check "new release: Go claims consolidation" \
	"grep -q 'Worker claims only operation types retain, graph_maintenance, consolidation, refresh_mental_model, webhook_delivery (payloads' '$dir/go.log'"
quiet
recall $((A + 1))
recall $((A + 2))
switch_at=$(q "SELECT now()")
first=$((A + 3))
for n in $(seq "$first" $((first + B - 1))); do turn "$n"; done
while IFS=$'\t' read -r op _ _ _; do
	[ -n "$op" ] || continue
	st=$(q "SELECT status FROM async_operations WHERE operation_id = '$op'")
	case $st in completed) ;; cancelled) [ "$(q "SELECT operation_type FROM async_operations WHERE operation_id = '$op'")" = consolidation ] || st=bad ;; *) st=bad ;; esac
	echo "$st" >>"$dir/handed.txt"
done <"$dir/at-restart.txt"
check "every row pending or processing at the restart ended completed ($(wc -l <"$dir/at-restart.txt" | tr -d ' ') rows)" "! grep -qv '^completed$' '$dir/handed.txt'"
held_end=$(q "SELECT status || ' retry_count=' || retry_count || ' by=' || CASE WHEN worker_id = '$gw' THEN 'go' ELSE 'python' END FROM async_operations WHERE operation_id = '$held_op'")
echo "handover: the held consolidation ended $held_end"
check "the held consolidation completed once, after one recovery" "case '$held_end' in 'completed retry_count=1 '*) true ;; *) false ;; esac"
go_cons=$(q "SELECT count(*) FROM async_operations WHERE operation_type = 'consolidation' AND status = 'completed' AND worker_id = '$gw' AND completed_at > '$switch_at'")
py_cons=$(q "SELECT count(*) FROM async_operations WHERE operation_type = 'consolidation' AND status = 'completed' AND worker_id <> '$gw' AND completed_at > '$switch_at'")
echo "handover: consolidations after the switch: go $go_cons, python $py_cons"
check "after the switch Go completed consolidations" "[ '$go_cons' -ge 1 ]"
echo "handover: Go RSS after each turn of the hybrid, max $(sort -n "$dir/go-rss.txt" | tail -n 1 | awk '{printf "%.0f MB", $1 / 1024}') (macOS ps, indicative)"
check "recall after the switch is served by Go" "grep -F '/memories/recall\"' '$dir/hsfront.jsonl' | tail -n 1 | grep -q '\"side\":\"go\"'"
if [ "$(q "SELECT count(*) FROM banks WHERE bank_id = 'hs-canary'")" != 0 ]; then
	echo "handover: the copy has a leftover hs-canary bank ($(q "SELECT count(*) FROM memory_units WHERE bank_id = 'hs-canary'") units); deleted first, as the README pre-check says"
	curl -s -o /dev/null -X DELETE "http://$front/v1/default/banks/hs-canary"
	quiet
fi
{ cat "$kit/remote/common.sh"; echo "PG_BIN=$pgbin"; sed '/^#!/d' "$kit/remote/canary.sh"; } >"$dir/canary.sh"
check "canary.sh in hs-canary: Go retain, Go consolidation, observation, recall, Go refresh, bank deleted" \
	"CANARY_PG_PORT=$pgport CANARY_FRONT=http://$front sh '$dir/canary.sh' 8 >'$dir/canary.txt' 2>&1"
sed 's/^/  canary  /' "$dir/canary.txt"

# pin consolidation back to Python without a rollback: worker.env layer, restart Go only
stop "$gopid" 60
: >"$dir/go.log"
start_go "$new" "$dir/worker-pin.env"
check "pinned: Go claims every type but consolidation" \
	"grep -q 'Worker claims only operation types retain, graph_maintenance, refresh_mental_model, webhook_delivery (payloads' '$dir/go.log'"
pin_at=$(q "SELECT now()")
first=$((first + B))
for n in $(seq "$first" $((first + C - 1))); do turn "$n"; done
check "pinned: every consolidation ran on Python" \
	"[ \"\$(q \"SELECT count(*) FROM async_operations WHERE operation_type = 'consolidation' AND completed_at > '$pin_at' AND worker_id = '$gw'\")\" = 0 ] && [ \"\$(q \"SELECT count(*) FROM async_operations WHERE operation_type = 'consolidation' AND completed_at > '$pin_at'\")\" -ge 1 ]"

# rollback.sh: hsfront and Go stopped, the drop-in removed, Python restarted on :8888
stop "$frontpid"
stop "$gopid" 60
stop "$pypid"
start_python
wait_http "http://$front/health" 300 || die "Python did not come back on $front (log $dir/python.log)"
check "rollback: no row left processing by $gw" "[ \"\$(q \"SELECT count(*) FROM async_operations WHERE status = 'processing' AND worker_id = '$gw'\")\" = 0 ]"
rb_at=$(q "SELECT now()")
first=$((first + C))
for n in $(seq "$first" $((first + D - 1))); do turn "$n"; done
check "rollback: pure Python ran the retains and consolidations of the last turns" \
	"[ \"\$(q \"SELECT count(*) FROM async_operations WHERE completed_at > '$rb_at' AND worker_id = '$gw'\")\" = 0 ] && [ \"\$(q \"SELECT count(*) FROM async_operations WHERE operation_type = 'consolidation' AND completed_at > '$rb_at'\")\" -ge 1 ]"
collect
stop "$pypid"

check "every recall answered 200, with as many results as in the control ($(wc -l <"$dir/recalls.txt" | tr -d ' ') recalls)" \
	"! awk '\$1 != 200' '$control/recalls.txt' '$dir/recalls.txt' | grep -q . && cmp -s '$control/recalls.txt' '$dir/recalls.txt'"
check "no operation completed twice, none reopened (status log, both runs)" \
	"[ \"\$(cat '$control/double.txt' '$dir/double.txt' '$control/reopened.txt' '$dir/reopened.txt' | sort -u)\" = 0 ]"
check "status.sql: no failed operation in the window (both runs)" \
	"grep -q \$'^ops_failed_window\\t0\$' '$control/status.txt' && grep -q \$'^ops_failed_window\\t0\$' '$dir/status.txt'"
check "session operations equal the control ($(wc -l <"$dir/ops.txt" | tr -d ' '))" "cmp -s '$control/ops.txt' '$dir/ops.txt'"
check "facts of the bank equal the control ($(wc -l <"$dir/facts.txt" | tr -d ' '))" "cmp -s '$control/facts.txt' '$dir/facts.txt'"
check "observations of the bank equal the control ($(wc -l <"$dir/obs.txt" | tr -d ' '))" "cmp -s '$control/obs.txt' '$dir/obs.txt'"
echo "handover: $fails failed${keep:+ (kept $out)}"
[ "$fails" = 0 ]
