#!/bin/sh
# G1.4 (plan phase 1 P1.33, MAC-ONLY): a copy of the production familyclaw database opens under Go as is.
# Usage: scripts/gate/familyclaw-copy.sh [--fetch] [--dump FILE] [--keep]
#   --fetch      first take a fresh read-only pg_dump -Fc from familyclaw into corpus/private/ (or $FC_FETCH_DUMP)
#   --dump FILE  archive to use (default: the newest corpus/private/familyclaw-*.dump)
#   --keep       keep runs/fc-copy (private: logs and answers hold production data) after a green run
# hsrun pair (profile p1-fc, H1-06) restores the archive into two PG 18.7 clusters, Python on side A,
# Go on side B; this script re-runs itself with --inner as the pair command. Only counts are printed.
set -eu
root=$(cd "$(dirname "$0")/../.." && pwd)
cd "$root"
pgbin=${HS_PG_BIN:-$HOME/.pg0/installation/18.7.0/bin}
out=$root/runs/fc-copy
work=$out/work
bin=$out/bin
t0=2026-01-01T00:00:00Z

fetch() {
	# shellcheck source=scripts/harness/familyclaw-lib.sh
	. "$root/scripts/harness/familyclaw-lib.sh"
	f=${FC_FETCH_DUMP:-$root/corpus/private/familyclaw-$(date -u +%F).dump}
	mkdir -p "$root/corpus/private"
	fc_ssh "cd /tmp && sudo -u openclaw env $FC_PGENV $FC_PG_BIN/pg_dump -Fc $FC_PGCONN" >"$f.part"
	"$pgbin/pg_restore" -l "$f.part" >/dev/null
	mv "$f.part" "$f"
	port=$(python3 -I -c 'import socket; s = socket.socket(); s.bind(("127.0.0.1", 0)); print(s.getsockname()[1])')
	fc_tunnel_open "$port"
	"$bin/schemadump" --url "$(fc_url "$port")" --fingerprint --with-banks >"${f%.dump}.fingerprint" || {
		fc_tunnel_close
		return 1
	}
	fc_tunnel_close
	echo "familyclaw-copy: fetched $(basename "$f") ($(wc -c <"$f" | tr -d ' ') bytes) and the production catalog fingerprint"
}

fails=0
check() { # check NAME OK DETAIL
	if [ "$2" = ok ]; then
		echo "PASS $1: $3"
	else
		echo "FAIL $1: $3"
		fails=$((fails + 1))
	fi
}

dburl() { if [ "$1" = A ]; then echo "$HSRUN_A_DATABASE_URL"; else echo "$HSRUN_B_DATABASE_URL"; fi; }

q() { "$pgbin/psql" -X -q -At -F '	' -v ON_ERROR_STOP=1 -d "$HSRUN_A_DATABASE_URL" -c "$1"; }

# entry ID PATH [EXTRA_JSON]: one corpus line
entry() { jq -cn --arg id "$1" --arg p "$2" --argjson x "$3" '{id: $id, method: "GET", path: $p} + $x'; }

enc() { jq -rn --arg s "$1" '$s|@uri'; }

# variants TEMPLATE: query strings besides the bare route
variants() {
	case $1 in
	*/memories/list) echo "?limit=1000 ?type=world ?type=experience ?type=observation" ;;
	*/graph) echo "?limit=1000 ?type=world ?type=observation" ;;
	*/documents | */entities) echo "?limit=1000" ;;
	*/operations) echo "?limit=1000 ?status=completed" ;;
	*/tags) echo "?limit=1000 ?source=memories ?source=mental_models" ;;
	*/stats/memories-timeseries) echo "?period=1d ?period=30d" ;;
	*/llm-requests) echo "?group=true ?limit=1000" ;;
	*/llm-requests/stats) echo "?period=30d&split_by=model" ;;
	esac
}

options() {
	case $1 in
	/health | /health/ready) echo '{"ignore":["db_acquire_ms","db_pool_*"]}' ;;
	/health/live) echo '{"ignore":["uptime_seconds"]}' ;;
	/metrics) echo '{"no_body":true,"note":"DV-11"}' ;;
	*) echo '{}' ;;
	esac
}

# corpus: every phase-1 GET route of docs/routes.tsv, path parameters filled from the copy
corpus() {
	n=0
	awk -F'\t' 'NR > 1 && $9 == "1" && $2 ~ /GET/ {print $3}' docs/routes.tsv >"$work/routes.txt"
	while read -r tpl; do
		case $tpl in
		*'{memory_id}'*) rows=$(q "SELECT bank_id, id FROM (SELECT bank_id, id, fact_type, row_number() OVER (PARTITION BY fact_type ORDER BY created_at, id) rn FROM memory_units) s ORDER BY rn, fact_type LIMIT 20") ;;
		*'{entity_id}'*) rows=$(q "SELECT bank_id, id FROM entities ORDER BY bank_id, id") ;;
		*'{document_id:path}'*) rows=$(q "SELECT bank_id, id FROM documents ORDER BY bank_id, id") ;;
		*'{operation_id}'*) rows=$(q "SELECT bank_id, operation_id FROM async_operations ORDER BY bank_id, created_at, operation_id") ;;
		*'{log_id}'*) rows=$(q "SELECT bank_id, id::text FROM audit_log UNION ALL SELECT bank_id, '00000000-0000-0000-0000-000000000000' FROM banks ORDER BY 1, 2") ;;
		*'{chunk_id:path}'*) rows=$(q "SELECT '-', chunk_id FROM chunks ORDER BY chunk_id") ;;
		*'{bank_id}'*) rows=$(q "SELECT bank_id, '-' FROM banks ORDER BY bank_id") ;;
		*'{'*)
			echo "familyclaw-copy: no ids for route $tpl" >&2
			return 1
			;;
		*) rows='-	-' ;;
		esac
		while IFS='	' read -r bank id; do
			[ -n "$bank" ] || continue
			p=$tpl
			[ "$bank" = - ] || p=$(printf '%s' "$p" | sed "s|{bank_id}|$(enc "$bank")|")
			[ "$id" = - ] || p=$(printf '%s' "$p" | sed -E "s|\{[a-z_]+(:path)?\}|$(enc "$id")|")
			n=$((n + 1))
			entry "fc-$n" "$p" "$(options "$p")"
			for v in $(variants "$tpl"); do
				n=$((n + 1))
				entry "fc-$n-q" "$p$v" '{}'
			done
		done <<EOF
$rows
EOF
	done <"$work/routes.txt"
}

inner() {
	[ "$HSRUN_A_KIND" = python ] && [ "$HSRUN_B_KIND" = go ] || {
		echo "familyclaw-copy: want sides python,go" >&2
		exit 2
	}
	alog=$HSRUN_PAIR_DIR/a-python/postgres.log
	blog=$HSRUN_PAIR_DIR/b-go/postgres.log
	mkdir -p "$work/corpus"
	echo "familyclaw-copy: rows: banks $(q 'SELECT count(*) FROM banks'), memory_units $(q 'SELECT count(*) FROM memory_units'), documents $(q 'SELECT count(*) FROM documents'), chunks $(q 'SELECT count(*) FROM chunks'), entities $(q 'SELECT count(*) FROM entities'), async_operations $(q 'SELECT count(*) FROM async_operations'), llm_requests $(q 'SELECT count(*) FROM llm_requests')"
	corpus >"$work/corpus/familyclaw.jsonl"
	echo "familyclaw-copy: corpus $(wc -l <"$work/corpus/familyclaw.jsonl" | tr -d ' ') requests, $(grep -c '/operations/' "$work/corpus/familyclaw.jsonl") on async_operations rows"

	for s in A B; do
		"$bin/hsdump" dump --db "$(dburl $s)" --t0 "$t0" --out "$work/hsdump-$s-before"
	done
	set +e
	"$bin/httpdiff" -corpus "$work/corpus/familyclaw.jsonl" -times rank -out "$work/httpdiff" >"$work/httpdiff.txt" 2>&1
	rc=$?
	set -e
	[ $rc = 0 ] && r=ok || r=fail
	check httpdiff "$r" "$(grep -E '^httpdiff: [0-9]+ requests' "$work/httpdiff.txt" || tail -1 "$work/httpdiff.txt")"

	for s in A B; do
		"$bin/hsdump" dump --db "$(dburl $s)" --t0 "$t0" --out "$work/hsdump-$s-after"
		if "$bin/hsdump" diff "$work/hsdump-$s-before" "$work/hsdump-$s-after" >"$work/hsdump-$s.diff" 2>&1; then
			check "hsdump-$s" ok "before and after the walk equal"
		else
			check "hsdump-$s" fail "$(wc -l <"$work/hsdump-$s.diff" | tr -d ' ') diff lines ($work/hsdump-$s.diff)"
		fi
	done
	if "$bin/hsdump" diff "$work/hsdump-A-after" "$work/hsdump-B-after" >"$work/hsdump-AB.diff" 2>&1; then
		check hsdump-AB ok "the Python and Go copies are equal after the walk"
	else
		check hsdump-AB fail "$(wc -l <"$work/hsdump-AB.diff" | tr -d ' ') diff lines ($work/hsdump-AB.diff)"
	fi

	# the copy as restored, without Go: a second restore of the archive into the Go side's cluster
	before=$(printf '%s' "$HSRUN_B_DATABASE_URL" | sed 's|/hindsight$|/fc_before|')
	"$pgbin/psql" -X -q -v ON_ERROR_STOP=1 -d "$HSRUN_B_DATABASE_URL" -c 'CREATE DATABASE fc_before'
	"$pgbin/pg_restore" --no-owner --no-privileges --exit-on-error -d "$before" "$FC_DUMP"
	"$bin/schemadump" --url "$before" >"$work/schema-before.sql"
	"$bin/schemadump" --url "$HSRUN_B_DATABASE_URL" >"$work/schema-after.sql"
	if cmp -s "$work/schema-before.sql" "$work/schema-after.sql"; then
		check schema ok "canonical schema dump of the Go copy equals the restored archive's ($(wc -l <"$work/schema-after.sql" | tr -d ' ') lines)"
	else
		check schema fail "$(diff "$work/schema-before.sql" "$work/schema-after.sql" | grep -c '^[<>]') lines differ"
	fi

	grep -q 'Schema startup: \[verify\]' "$HSRUN_PAIR_DIR/b-go/go.log" && r=ok || r=fail
	check verify "$r" "Go startup took the verify path (no bootstrap) and passed"
	prodfp=${FC_DUMP%.dump}.fingerprint
	if [ -f "$prodfp" ] && cmp -s testdata/schema/familyclaw.fingerprint "$prodfp"; then
		check fingerprint ok "production catalog fingerprint ($(basename "$prodfp")) equals testdata/schema/familyclaw.fingerprint"
	else
		check fingerprint fail "$(basename "$prodfp") missing (run with --fetch) or differs from testdata/schema/familyclaw.fingerprint"
	fi

	ddl='(statement|execute [^:]*): +(CREATE|ALTER|DROP|COMMENT|GRANT)'
	stmts=$(grep -Ec '(statement|execute [^:]*): ' "$blog" || true)
	nddl=$(grep -Eic "$ddl" "$blog" || true)
	[ "$stmts" -gt 0 ] && [ "$nddl" = 0 ] && r=ok || r=fail
	check ddl "$r" "$nddl DDL statements among $stmts logged statements of the Go server"
	pyddl=$(grep -Eic "$ddl" "$alog" || true)
	echo "info: $pyddl DDL statements logged by the Python server"

	guc() { sed -n "s/.*'hindsight\.embedding_model', \$[0-9]* = '\([^']*\)'.*/\1/p" "$1" | sort -u; }
	ga=$(guc "$alog")
	gb=$(guc "$blog")
	[ -n "$gb" ] && [ "$ga" = "$gb" ] && [ "$(printf '%s\n' "$gb" | wc -l | tr -d ' ')" = 1 ] && r=ok || r=fail
	check embedding_model "$r" "Go '$gb', Python '$ga'"

	echo "familyclaw-copy: $fails failed"
	[ "$fails" = 0 ]
}

if [ "${1:-}" = --inner ]; then
	inner
	exit
fi

dump=
keep=
dofetch=
while [ $# -gt 0 ]; do
	case $1 in
	--fetch) dofetch=1 ;;
	--dump)
		dump=$2
		shift
		;;
	--keep) keep=1 ;;
	*)
		echo "usage: $0 [--fetch] [--dump FILE] [--keep]" >&2
		exit 2
		;;
	esac
	shift
done
/bin/rm -rf "$out"
mkdir -p "$work" "$bin"
go build -o "$bin/" ./cmd/hsrun ./cmd/hsdump ./cmd/schemadump ./tools/httpdiff
[ -z "$dofetch" ] || fetch
if [ -z "$dump" ]; then
	for f in "$root"/corpus/private/familyclaw-*.dump; do
		dump=$f
	done
fi
[ -f "$dump" ] || {
	echo "familyclaw-copy: no archive (run with --fetch)" >&2
	exit 2
}
echo "familyclaw-copy: archive $(basename "$dump")"
FC_DUMP=$(cd "$(dirname "$dump")" && pwd)/$(basename "$dump")
export FC_DUMP

set +e
"$bin/hsrun" pair --profile p1-fc --seed "$dump" --out "$out/pair" -- "$root/scripts/gate/familyclaw-copy.sh" --inner
rc=$?
set -e
if [ $rc = 0 ] && [ -z "$keep" ]; then
	/bin/rm -rf "$out"
fi
echo "familyclaw-copy: exit $rc"
exit $rc
