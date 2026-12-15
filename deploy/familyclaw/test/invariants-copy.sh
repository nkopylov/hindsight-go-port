#!/bin/sh
# P6.9 on a read-only copy of the family database: hsinvariants, as the nightly unit runs it, on the archive restored
# into a scratch PG 18.7 cluster, then on two broken copies. Prints only names and counts.
# Usage: deploy/familyclaw/test/invariants-copy.sh --fetch | --dump FILE
#   --fetch  take a fresh copy with scripts/gate/familyclaw-copy.sh --fetch (G1.4 runs on it too) and delete it at the end
set -eu
root=$(cd "$(dirname "$0")/../../.." && pwd)
cd "$root"
pgbin=${HS_PG_BIN:-$HOME/.pg0/installation/18.7.0/bin}
out=$root/runs/p69-copy
dump=
fetched=
pgdata=
case ${1:-} in
--fetch) ;;
--dump) dump=${2:?} ;;
*)
	echo "usage: $0 --fetch | --dump FILE" >&2
	exit 2
	;;
esac
cleanup() {
	[ -z "$pgdata" ] || "$pgbin/pg_ctl" -D "$pgdata" -m immediate stop >/dev/null 2>&1 || true
	[ -z "$fetched" ] || /bin/rm -f "$fetched" "${fetched%.dump}.fingerprint"
	/bin/rm -rf "$out"
}
trap cleanup EXIT
/bin/rm -rf "$out"
mkdir -p "$out"
if [ -z "$dump" ]; then
	fetched=$root/corpus/private/familyclaw-p69-$(date -u +%Y%m%dT%H%M%SZ).dump
	FC_FETCH_DUMP=$fetched scripts/gate/familyclaw-copy.sh --fetch --dump "$fetched" >"$out/fetch.log" 2>&1 || true
	grep -E '^familyclaw-copy: (fetched|rows|[0-9]+ failed)' "$out/fetch.log" || true
	[ -s "$fetched" ] || {
		echo "invariants-copy: fetch failed" >&2
		exit 1
	}
	dump=$fetched
fi
go build -o "$out/" ./cmd/hsinvariants

fails=0
check() {
	if eval "$2"; then echo "PASS $1"; else
		echo "FAIL $1"
		fails=$((fails + 1))
	fi
}
port=$(python3 -I -c 'import socket; s = socket.socket(); s.bind(("127.0.0.1", 0)); print(s.getsockname()[1])')
pgdata=$out/pgdata
"$pgbin/initdb" -D "$pgdata" -U hindsight --auth=trust -E UTF8 --locale=en_US.UTF-8 >"$out/initdb.log" 2>&1
"$pgbin/pg_ctl" -D "$pgdata" -o "-p $port -c listen_addresses=127.0.0.1 -c unix_socket_directories=''" -l "$out/pg.log" -w start >/dev/null
url="postgresql://hindsight@127.0.0.1:$port"
"$pgbin/createdb" -h 127.0.0.1 -p "$port" -U hindsight hindsight
"$pgbin/pg_restore" --no-owner --no-privileges --exit-on-error -d "$url/hindsight" "$dump"
q() { "$pgbin/psql" -X -q -At -v ON_ERROR_STOP=1 -d "$url/$1" -c "$2"; }
echo "invariants-copy: memory_units $(q hindsight 'SELECT count(*) FROM memory_units'), async_operations $(q hindsight 'SELECT count(*) FROM async_operations'), active $(q hindsight "SELECT count(*) FROM async_operations WHERE status IN ('pending', 'processing')")"
# copy NAME SQL: a copy of the restored database with SQL applied
copy() {
	q postgres "CREATE DATABASE $1 TEMPLATE hindsight"
	q "$1" "$2"
}
copy broken_queue "INSERT INTO async_operations (operation_id, bank_id, operation_type, status, task_payload)
	SELECT gen_random_uuid(), bank_id, 'retain', 'processing', '{}' FROM banks ORDER BY bank_id LIMIT 1"
copy broken_links "SET session_replication_role = replica;
	INSERT INTO memory_links (from_unit_id, to_unit_id, link_type, entity_id, weight, bank_id)
	SELECT l.from_unit_id, l.to_unit_id, 'semantic', e.id, 1.0, l.bank_id
	FROM memory_links l JOIN entities e ON e.bank_id = l.bank_id
	WHERE l.from_unit_id = l.to_unit_id AND l.link_type = 'semantic' ORDER BY l.from_unit_id, e.id LIMIT 1"
# inv DB: runs the check; sets rc and summary
inv() {
	rc=0
	"$out/hsinvariants" --url "$url/$1" --out "$out/$1.json" >/dev/null 2>"$out/$1.err" || rc=$?
	summary=$(jq -r .summary "$out/$1.json")
	echo "  $1: exit $rc, $summary"
}
inv hindsight
check "copy as restored: exit 0" "[ $rc = 0 ] && jq -e '.ok and .error == null' '$out/hindsight.json' >/dev/null"
jq -r '.results[] | select(.rows > 0 or .skipped != null) | "  \(.name): \(.rows) rows \(.severity) \(.skipped // "")"' "$out/hindsight.json"
inv broken_queue
check "a processing row without a worker: exit 1, queue_i1 1 row, the quiescent set skipped" \
	"[ $rc = 1 ] && jq -e '[.results[] | select(.rows > 0 and .severity == \"gate\") | .name] == [\"queue_i1_processing_owned\"] and (.quiescent | not)' '$out/broken_queue.json' >/dev/null"
inv broken_links
check "two semantic self-links of one unit: exit 1, links_semantic_self_max_one 1 row" \
	"[ $rc = 1 ] && jq -e '[.results[] | select(.rows > 0 and .severity == \"gate\") | {(.name): .rows}] | add == {\"links_semantic_self_max_one\": 1}' '$out/broken_links.json' >/dev/null"
check "every session was read-only (no writes in the server log)" "! grep -q 'read-only transaction' '$out/pg.log'"
echo "invariants-copy: $fails failed"
[ "$fails" = 0 ]
