#!/bin/sh
# Deploy canary (G6.D3, P6.2, DF4.1) in bank hs-canary through hsfront: Hermes-shaped async retains until the Go
# worker has run at least one retain and one consolidation of the bank and an observation exists, then an
# observation,world recall of the last note must find it, then a mental model about that note is refreshed until the
# Go worker has run a refresh that wrote content, then the bank is deleted once its queue is empty. The workers race
# for each row, so a try that Python wins is repeated (a new document, another refresh). Args: [TRIES] (default 8,
# for each of the two loops). CANARY_PG_PORT (default 5432) and CANARY_FRONT (default http://127.0.0.1:8888) are for
# the local rehearsal.
tries=${1:-8}
bank=hs-canary
front=${CANARY_FRONT:-http://127.0.0.1:8888}
go_worker=familyclaw-go
ro() {
	PGPASSWORD=hindsight PGOPTIONS='-c default_transaction_read_only=on' "$PG_BIN/psql" -X -q -At -h 127.0.0.1 \
		-p "${CANARY_PG_PORT:-5432}" -U hindsight -d hindsight -c "$1"
}
idle() { # until the bank has no pending or processing operation, at most $1 s
	n=0
	until [ "$(ro "SELECT count(*) FROM async_operations WHERE bank_id = '$bank' AND status IN ('pending', 'processing')")" = 0 ]; do
		n=$((n + 1))
		[ "$n" -lt "$1" ] || return 1
		sleep 1
	done
}
shift_phase() { # the workers poll every 0.5 s: without a changing pause before each submit the same one wins every try
	sleep "0.$(($1 * 13 % 50 + 10))"
}
by() { # by TYPE WORKER: completed operations of TYPE in the bank by WORKER (go) or anyone else (python)
	if [ "$2" = go ]; then cond="worker_id = '$go_worker'"; else cond="worker_id <> '$go_worker'"; fi
	ro "SELECT count(*) FROM async_operations WHERE bank_id = '$bank' AND operation_type = '$1' AND status = 'completed' AND $cond"
}
[ "$(ro "SELECT count(*) FROM banks WHERE bank_id = '$bank'")" = 0 ] || {
	echo "canary: bank $bank exists; delete it first (curl -X DELETE $front/v1/default/banks/$bank)" >&2
	exit 1
}
stamp=$(date -u +%Y%m%dT%H%M%SZ)
i=0
while [ "$i" -lt "$tries" ]; do
	i=$((i + 1))
	shift_phase "$i"
	doc=canary-$stamp-$i
	msgs=$(printf '[{"role":"user","content":"User: canary %s: the deploy check on familyclaw stored this note number %s.","timestamp":"%s"},{"role":"assistant","content":"Assistant: noted.","timestamp":"%s"}]' \
		"$stamp" "$i" "$(date -u +%FT%TZ)" "$(date -u +%FT%TZ)" | sed 's/"/\\"/g')
	body=$(printf '{"items":[{"content":"%s","metadata":{"session_id":"%s","platform":"canary"},"context":"conversation between Hermes Agent and the User","update_mode":"append","document_id":"%s","tags":["session:%s"],"observation_scopes":"shared"}],"async":true}' \
		"$msgs" "$doc" "$doc" "$doc")
	op=$(curl -s --max-time 60 -X POST -H 'Content-Type: application/json' -H 'User-Agent: hindsight-canary' -d "$body" \
		"$front/v1/default/banks/$bank/memories" | sed -n 's/.*"operation_id": *"\([^"]*\)".*/\1/p')
	[ -n "$op" ] || {
		echo "canary: retain $i was not accepted" >&2
		exit 1
	}
	idle 300 || {
		echo "canary: bank $bank did not drain within 300 s after retain $i" >&2
		exit 1
	}
	st=$(ro "SELECT status FROM async_operations WHERE operation_id = '$op'")
	[ "$st" = completed ] || {
		echo "canary: retain $i ended $st" >&2
		exit 1
	}
	if [ "$(by retain go)" -ge 1 ] && [ "$(by consolidation go)" -ge 1 ]; then
		break
	fi
done
echo "canary_tries	$i"
echo "canary_retains	go $(by retain go), python $(by retain python)"
echo "canary_consolidations	go $(by consolidation go), python $(by consolidation python)"
obs=$(ro "SELECT count(*) FROM memory_units WHERE bank_id = '$bank' AND fact_type = 'observation'")
echo "canary_observations	$obs"
recall=$(curl -s --max-time 60 -X POST -H 'Content-Type: application/json' \
	-d "{\"query\":\"canary $stamp: the deploy check on familyclaw stored this note number $i.\",\"types\":[\"observation\",\"world\"],\"budget\":\"mid\",\"max_tokens\":4096}" \
	"$front/v1/default/banks/$bank/memories/recall")
rall=$(printf '%s' "$recall" | grep -o '"type": *"\(observation\|world\)"' | wc -l | tr -d ' ')
robs=$(printf '%s' "$recall" | grep -o '"type": *"observation"' | wc -l | tr -d ' ')
echo "canary_recall	$rall results, $robs observations"
models=$front/v1/default/banks/$bank/mental-models
path=
body=$(printf '{"id":"canary","name":"Deploy canary","source_query":"canary %s: the deploy check on familyclaw stored this note number %s.","max_tokens":512}' "$stamp" "$i")
j=0
while [ "$j" -lt "$tries" ] && [ "$(by refresh_mental_model go)" = 0 ]; do
	j=$((j + 1))
	shift_phase "$j"
	op=$(curl -s --max-time 60 -X POST -H 'Content-Type: application/json' -H 'User-Agent: hindsight-canary' -d "$body" \
		"$models$path" | sed -n 's/.*"operation_id": *"\([^"]*\)".*/\1/p')
	[ -n "$op" ] || {
		echo "canary: refresh $j was not accepted" >&2
		exit 1
	}
	idle 300 || {
		echo "canary: bank $bank did not drain within 300 s after refresh $j" >&2
		exit 1
	}
	path=/canary/refresh
	body='{}'
done
echo "canary_refreshes	go $(by refresh_mental_model go), python $(by refresh_mental_model python), tries $j"
written=$(ro "SELECT count(*) FROM async_operations WHERE bank_id = '$bank' AND operation_type = 'refresh_mental_model' AND status = 'completed' AND worker_id = '$go_worker' AND result_metadata->>'populated_content' = 'true'")
chars=$(ro "SELECT length(content) FROM mental_models WHERE bank_id = '$bank' AND id = 'canary'")
echo "canary_model	$chars characters"
fails=0
[ "$(by retain go)" -ge 1 ] || { echo "canary: no retain ran on the Go worker in $i tries" >&2; fails=1; }
[ "$(by consolidation go)" -ge 1 ] || { echo "canary: no consolidation ran on the Go worker in $i tries" >&2; fails=1; }
[ "$written" -ge 1 ] || { echo "canary: no mental-model refresh that wrote content ran on the Go worker in $j tries" >&2; fails=1; }
[ "$obs" -ge 1 ] && [ "$rall" -ge 1 ] || { echo "canary: no observation stored, or the recall found nothing" >&2; fails=1; }
idle 300 || { echo "canary: bank $bank did not drain before the delete" >&2; exit 1; }
code=$(curl -s -o /dev/null -w '%{http_code}' --max-time 60 -X DELETE "$front/v1/default/banks/$bank")
echo "canary_delete	$code"
[ "$code" = 200 ] || fails=1
[ "$fails" = 0 ]
