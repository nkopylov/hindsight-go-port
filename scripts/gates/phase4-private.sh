#!/usr/bin/env bash
# G4.10 (plan phase 4 §5, P4.33, MAC-ONLY): the private family corpus with consolidation on, and the phase-4
# invariants on a copy of the familyclaw database. Prints counts only: the archive, the scenario, the fixtures
# and every run directory are private.
#   1. corpus/private/family/F04-family-consolidation.yaml is rebuilt from the archive
#      (harness/familyclaw/rebuild_scenario.py: bank family's prod retain operations in created_at order) with
#      fixture corpus private/family/phase4;
#   2. Python records the fixtures it misses against the in-process hsfakellm (exact-queue-consol, D13);
#   3. G4.5: two Python replays identical, one Go replay (its worker runs consolidation), the Python-vs-Go
#      differences all accepted rows of scripts/gates/phase4-replay.accepted.tsv, 0 misses; G4.6: the scenario's
#      invariants step; documents and chunks of both final dumps equal the archive's (check_rebuild.py);
#   4. the archive restored as is into a scratch cluster: hsrun invariants --vector-indexes (after-quiescence
#      when no operation is pending or processing) with 0 FAIL, except links_semantic_self_once (17 F4, FC-1).
#
#   scripts/gates/phase4-private.sh [--fetch] [--dump FILE] [--keep] [--out DIR]
#     --fetch  take a fresh read-only copy first (scripts/gate/familyclaw-copy.sh --fetch) and delete it at the end
set -uo pipefail

root=$(cd "$(dirname "$0")/../.." && pwd)
cd "$root" || exit 1

dump='' fetch=0 keep=0 out=$root/runs/phase4-private
while [ $# -gt 0 ]; do
	case "$1" in
	--fetch) fetch=1 ;;
	--dump) dump=$2; shift ;;
	--keep) keep=1 ;;
	--out) out=$(mkdir -p "$2" && cd "$2" && pwd); shift ;;
	*) echo "phase4-private: unknown argument $1" >&2; exit 2 ;;
	esac
	shift
done

scenario=F04-family-consolidation
scenfile=corpus/private/family/$scenario.yaml
fixtures=private/family/phase4
profile=exact-queue-consol
accepted=scripts/gates/phase4-replay.accepted.tsv
pgbin=${HS_PG_BIN:-$HOME/.pg0/installation/18.7.0/bin}
py=$root/.venv-ref/bin/python
bin=$out/bin
fetched='' pgdata=''

cleanup() {
	[ -z "$pgdata" ] || "$pgbin/pg_ctl" -D "$pgdata" -m immediate stop >/dev/null 2>&1
	[ -z "$fetched" ] || /bin/rm -f "$fetched" "${fetched%.dump}.fingerprint"
	[ "$keep" -eq 1 ] || /bin/rm -rf "$out"
}
trap cleanup EXIT

fails=0
check() { # check NAME CONDITION DETAIL
	if eval "$2"; then echo "PASS $1: $3"; else
		echo "FAIL $1: $3"
		fails=$((fails + 1))
	fi
}

/bin/rm -rf "$out"
mkdir -p "$bin"
go build -o "$bin/" ./cmd/hsrun ./cmd/hindsight-api >"$out/build.log" 2>&1 || { echo "phase4-private: go build failed (log $out/build.log)" >&2; exit 1; }
hsrun=$bin/hsrun
if [ "$fetch" -eq 1 ]; then
	before=$(ls corpus/private/familyclaw-*.dump 2>/dev/null)
	# G1.4 runs on the fresh copy too; its result is informational here
	scripts/gate/familyclaw-copy.sh --fetch >"$out/fetch.log" 2>&1
	grep -q '^familyclaw-copy: fetched' "$out/fetch.log" || { echo "phase4-private: fetch failed (log $out/fetch.log)" >&2; exit 1; }
	for f in corpus/private/familyclaw-*.dump; do
		grep -qxF "$f" <<<"$before" || fetched=$root/$f
	done
	grep -E '^familyclaw-copy: (fetched|rows|[0-9]+ failed)' "$out/fetch.log"
fi
if [ -z "$dump" ]; then
	for f in corpus/private/familyclaw-*.dump; do dump=$f; done
fi
[ -f "$dump" ] || { echo "phase4-private: no archive (use --fetch)" >&2; exit 2; }
echo "phase4-private: archive $(basename "$dump")"

# 1. scenario
"$py" -I harness/familyclaw/rebuild_scenario.py --dump "$dump" --out "$scenfile" --name "$scenario" --corpus "$fixtures" || exit 1

# 2. Python records what the fixtures miss
"$hsrun" run --server python --profile "$profile" --mode replay-or-record --recordings recordings --drop-pgdata \
	--scenario "$scenfile" --out "$out/rec" >"$out/rec.log" 2>&1
rc=$?
check record '[ $rc = 0 ]' "Python run against hsfakellm, fixtures under recordings/$fixtures (log $out/rec.log)"

# 3. G4.5 / G4.6
"$hsrun" repeat --server python --runs 2 --profile "$profile" --mode replay --recordings recordings --drop-pgdata \
	--scenario "$scenfile" --out "$out/py" >"$out/py.log" 2>&1
rc=$?
check python-replay '[ $rc = 0 ]' "two Python replays, 0 misses, invariants step green (log $out/py.log)"
"$hsrun" compare --out "$out/control.json" "$out/py/run-01/$scenario" "$out/py/run-02/$scenario" >"$out/control.log" 2>&1
check python-control '[ "$(jq -r .identical "$out/control.json" 2>/dev/null)" = true ]' "Python run-01 and run-02 identical"
"$hsrun" run --server go --go-bin "$bin/hindsight-api" --profile "$profile" --mode replay --recordings recordings \
	--drop-pgdata --scenario "$scenfile" --out "$out/go" >"$out/go.log" 2>&1
rc=$?
check go-replay '[ $rc = 0 ]' "Go replay, 0 misses, invariants step green (log $out/go.log)"
"$hsrun" compare --out "$out/compare.json" "$out/py/run-01/$scenario" "$out/go/$scenario" >"$out/compare.log" 2>&1
check compare-misses '[ "$(jq -r "\"\(.misses // 0) \(.errors // [] | length)\"" "$out/compare.json" 2>/dev/null)" = "0 0" ]' \
	"no replay miss or error in the compared runs"
rules=$(grep -v '^#' "$accepted" | jq -R -s -c '
	split("\n") | map(select(length > 0) | split("\t") | {id: .[0], scenario: .[1], what: .[2], step: .[3], line: .[4]})')
verdict=$(jq -r --arg s "$scenario" --argjson rules "$rules" '
	[.pairs[0].diffs // [] | .[] | . as $d | $d.lines[] | . as $l
	 | {ids: [$rules[] | . as $r | select(($s | test($r.scenario)) and $r.what == $d.what and ($d.step | test($r.step)) and ($l | test($r.line))) | $r.id]}]
	| "\(map(select(.ids == [])) | length) \(length) \([.[].ids[]] | unique | join(","))"' "$out/compare.json" 2>/dev/null)
read -r bad total ids <<<"${verdict:-x x}"
check compare '[ "$bad" = 0 ]' "Python vs Go: $total difference lines, ${bad} unaccepted${ids:+, accepted $ids}"
gd=$out/go/$scenario/final-dump
ops=$(jq -s -r '"\(map(select(.operation_type == "consolidation" and .status == "completed")) | length) \(map(select(.status != "completed")) | length)"' "$gd/async_operations.jsonl" 2>/dev/null)
units=$(jq -s -r '"\(map(select(.fact_type == "observation")) | length) \(map(select(.fact_type != "observation" and .consolidated_at == null)) | length)"' "$gd/memory_units.jsonl" 2>/dev/null)
read -r ncons nopen <<<"${ops:-0 x}"
read -r nobs nuncons <<<"${units:-0 x}"
check consolidation '[ "$ncons" -gt 0 ] && [ "$nopen" = 0 ] && [ "$nobs" -gt 0 ] && [ "$nuncons" = 0 ]' \
	"Go final dump: $ncons consolidations completed, $nopen operations not completed, $nobs observations, $nuncons facts without consolidated_at"
"$py" -I harness/familyclaw/check_rebuild.py --dump "$dump" --scenario "$scenfile" \
	--run "$out/py/run-01/$scenario/final-dump" --run "$out/go/$scenario/final-dump" >"$out/rebuild.json" 2>&1
rc=$?
check rebuild '[ $rc = 0 ]' "documents, chunks and retain_params of both final dumps equal the archive's: $(jq -c '[.[] | objects | select(has("documents")) | {documents, chunks}] | unique' "$out/rebuild.json" 2>/dev/null)"

# 4. invariants on the restored archive
pgdata=$out/pgdata
port=$("$py" -I -c 'import socket; s = socket.socket(); s.bind(("127.0.0.1", 0)); print(s.getsockname()[1])')
url="postgresql://hindsight@127.0.0.1:$port/hindsight"
"$pgbin/initdb" -D "$pgdata" -U hindsight --auth=trust -E UTF8 --locale=en_US.UTF-8 >"$out/initdb.log" 2>&1 &&
	"$pgbin/pg_ctl" -D "$pgdata" -o "-p $port -c listen_addresses=127.0.0.1 -c unix_socket_directories=''" -l "$out/pg.log" -w start >/dev/null &&
	"$pgbin/createdb" -h 127.0.0.1 -p "$port" -U hindsight hindsight &&
	"$pgbin/pg_restore" --no-owner --no-privileges --exit-on-error -d "$url" "$dump"
# shellcheck disable=SC2034 # read by the check expression
rc=$?
check restore '[ $rc = 0 ]' "archive restored into a scratch PG 18.7 cluster (log $out/pg.log)"
active=$("$pgbin/psql" -X -At -d "$url" -c "SELECT count(*) FROM async_operations WHERE status IN ('pending', 'processing')" 2>/dev/null)
phase=''
[ "$active" = 0 ] && phase='--phase after-quiescence'
# shellcheck disable=SC2086
"$hsrun" invariants --url "$url" --vector-indexes $phase --json "$out/invariants.json" >"$out/invariants.txt" 2>&1
inv=$(jq -r '[.results[] | select((.skipped // "") == "" and .rows > 0)] as $nz
	| "\(.results | length) \([.results[] | select((.skipped // "") != "")] | length) \($nz | map(select(.name != "links_semantic_self_once")) | length) \($nz | map(select(.name == "links_semantic_self_once") | .rows) | add // 0)"' \
	"$out/invariants.json" 2>/dev/null)
read -r ninv nskip nbad nself <<<"${inv:-x x x x}"
check invariants '[ "$nbad" = 0 ]' "$ninv invariants on the copy (${phase:-default phase}, $active active operations, $nskip skipped): $nbad with rows, links_semantic_self_once rows $nself (allowed, FC-1)"
"$pgbin/pg_ctl" -D "$pgdata" -m fast stop >/dev/null 2>&1 && pgdata=''

echo "phase4-private: $fails failed"
[ "$fails" = 0 ]
