#!/usr/bin/env bash
# Phase-3 gates (plan phase 3 §5): runs the §5.3 commands and checks their thresholds, the recall-compare
# ones on report.json. Exit 0 only when every selected gate is green.
#
#   scripts/p3/gate.sh public [--only G3-A,G3-D-E1,...] [--out DIR]
#   scripts/p3/gate.sh family [--only G3-D-E1,G3-E,...] [--out DIR]
#
# family (P3.22, MAC-ONLY): G3-D on E1 (per-bank HNSW dropped) and E2, G3-E with the hermes body on both,
# and the D7 impact counters, all on the private corpus in $HS_FAMILY_DIR (default corpus/private/recall:
# family.dump, queries.jsonl, fixtures/family). Its reference is Linux/glibc: run it through
# scripts/p3/gate-linux.sh.
#
# Output in DIR (default out/p3/gate-public/, runs/p3/gate-family/ for the private data; concurrent runs need their own): <gate>.log, <gate>.json
# ({gate, status, detail}), one directory per recall-compare run with its report.json, and summary.json
# with every gate and the milestones M3a/M3b (§5.2). G3-F and G3-H get a scratch Postgres 18 cluster
# (HS_PG_URL) under runs/p3-gate-pg.*.
set -uo pipefail

root=$(cd "$(dirname "$0")/../.." && pwd)
cd "$root" || exit 1
# shellcheck source=scripts/harness/runcache-lib.sh
. scripts/harness/runcache-lib.sh # Python results from the INF.2 cache; HS_NO_CACHE=1 off, HS_CACHE_VERIFY=N rechecks N

target=${1:-}
shift || true
only='' out=''
while [ $# -gt 0 ]; do
	case "$1" in
	--only) only=",$2,"; shift ;;
	--out) out=$2; shift ;;
	*) echo "gate: unknown argument $1" >&2; exit 2 ;;
	esac
	shift
done
case $target in
public) ;;
family) ;;
*) echo "usage: scripts/p3/gate.sh public|family [--only G3-A,...] [--out DIR]" >&2; exit 2 ;;
esac

default_out=out/p3/gate-$target
[ "$target" = family ] && default_out=runs/p3/gate-family
out=${out:-$default_out}
queries=testdata/recall/queries/public.jsonl
src_args=()
heavy=scripts/harness/heavy.sh
py=.venv-ref/bin/python
mkdir -p "$out"

selected() { [ -z "$only" ] || [[ $only == *",$1,"* ]]; }

# record <gate> <pass|fail> <detail>
record() {
	jq -n --arg g "$1" --arg s "$2" --arg d "$3" '{gate: $g, status: $s, detail: $d}' >"$out/$1.json"
	printf 'gate: %-14s %s  %s\n' "$1" "$2" "$3"
}

# gotest_check <log> <exit> <Test...>: the run passed, nothing skipped, and each named test passed.
gotest_check() {
	local log=$1 status=$2 t missing='' skipped
	shift 2
	skipped=$(grep -E '^ *--- SKIP' "$log" | awk '{print $3}' | tr '\n' ' ')
	for t in "$@"; do
		grep -qE "^--- PASS: $t " "$log" || missing="$missing $t"
	done
	if [ "$status" -ne 0 ] || [ -n "$skipped" ] || [ -n "$missing" ]; then
		echo "exit $status${skipped:+, skipped: $skipped}${missing:+, not passed:$missing}"
		return 1
	fi
}

gotest_gate() { # <gate> <tests that must pass> -- <command...>
	local g=$1 must=$2 status=0 detail
	shift 3
	"$heavy" -- "$@" >"$out/$g.log" 2>&1 || status=$?
	# shellcheck disable=SC2086
	if detail=$(gotest_check "$out/$g.log" "$status" $must); then
		record "$g" pass "$(grep -cE '^--- PASS' "$out/$g.log") top-level tests passed"
	else
		record "$g" fail "$detail (log $out/$g.log)"
	fi
}

pgbin() {
	local d
	for d in "${HSREF_PG_BIN:-}" "$HOME/.pg0/installation/18.7.0/bin" /usr/lib/postgresql/18/bin; do
		[ -n "$d" ] && [ -x "$d/postgres" ] && { echo "$d"; return; }
	done
	return 1
}

pgdir=''
start_pg() {
	[ -n "$pgdir" ] && return 0
	local b port
	b=$(pgbin) || { echo "gate: postgres 18 not found (HSREF_PG_BIN)" >&2; return 1; }
	mkdir -p runs
	pgdir=$(mktemp -d "$root/runs/p3-gate-pg.XXXXXX") || return 1
	port=$("$py" -I -c 'import socket; s = socket.socket(); s.bind(("127.0.0.1", 0)); print(s.getsockname()[1])')
	TZ=UTC "$b/initdb" -D "$pgdir/data" -U postgres --auth=trust --encoding=UTF8 --locale=en_US.UTF-8 --no-sync >"$pgdir.initdb.log" 2>&1 || return 1
	cp harness/pg/postgresql.exact.conf "$pgdir/data/harness-exact.conf"
	printf "\ninclude 'harness-exact.conf'\n" >>"$pgdir/data/postgresql.conf"
	TZ=UTC "$b/pg_ctl" -D "$pgdir/data" -l "$pgdir/postgres.log" -w \
		-o "-c port=$port -c listen_addresses=127.0.0.1 -c unix_socket_directories=" start >/dev/null || return 1
	export HS_PG_URL="postgres://postgres@127.0.0.1:$port/postgres"
	PGBIN=$b
}
stop_pg() {
	[ -n "$pgdir" ] || return 0
	"$PGBIN/pg_ctl" -D "$pgdir/data" -m immediate stop >/dev/null 2>&1
	/bin/rm -rf "$pgdir" "$pgdir.initdb.log"
}
trap stop_pg EXIT

build() { bin=$(scripts/harness/build.sh); }

# rows <jq filter on a row>: how many corpus rows the filter keeps
rows() { jq -c "select($1)" "$queries" | wc -l | tr -d ' '; }

# Python's statements come from the port only without parallel arms, which need a budget of 4 connections
# (DV-62 (f)). Runs with one_union compare the SQL; runs with --no-sql take the parallel arms.
one_union=(--set HINDSIGHT_API_RECALL_CONNECTION_BUDGET=3)

# compare <gate> <run> <want requests> <min requests> <recall-compare args...>
# Checks report.json: every gate counter 0, no moved statistics, no run error, the request count.
compare() {
	local g=$1 run=$2 want=$3 minimum=$4 status=0 rep detail
	shift 4
	rc_flags=()
	if [[ " $* " == *" --self "* ]]; then
		runcache_flags "$run"
		rc_flags[0]=--run-cache
	fi
	"$heavy" -- "$bin/hsrun" recall-compare --go-bin "$bin/hindsight-api" --queries "$queries" --out "$out/$run" "$@" \
		${src_args[@]+"${src_args[@]}"} ${rc_flags[@]+"${rc_flags[@]}"} \
		>"$out/$run.log" 2>&1 || status=$?
	rep=$out/$run/report.json
	if [ ! -s "$rep" ]; then
		record "$g" fail "no report.json, exit $status (log $out/$run.log)"
		return 1
	fi
	detail=$(jq -r --argjson want "$want" --argjson min "$minimum" '
		def zero(k): if (.[k] // 0) != 0 then "\(k)=\(.[k])" else empty end;
		[ (if .mode == "self" then (if .python_self_diff != 0 then "python_self_diff=\(.python_self_diff)" else empty end)
		   elif .mode == "go-self" then (if .go_self_diff != 0 then "go_self_diff=\(.go_self_diff)" else empty end)
		   else empty end),
		  zero("status_diff"), zero("order_diff"), zero("score_diff"), zero("field_diff"), zero("sqllog_diff"),
		  zero("temporal_diff"), zero("deviated_mismatch"), zero("llmtrace_diff"), zero("bytes_diff"),
		  (if (.stats_moved // []) != [] then "stats_moved=\(.stats_moved | join(","))" else empty end),
		  (if .extra.error then "error: \(.extra.error)" else empty end),
		  (if .requests != $want then "requests \(.requests) != \($want)" else empty end),
		  (if .requests < $min then "requests \(.requests) < \($min)" else empty end)
		] | join(", ")' "$rep")
	if [ "$status" -eq 0 ] && [ -z "$detail" ]; then
		record "$g" pass "$(jq -r '"\(.mode) \(.profile)/\(.snapshot): \(.requests) requests, deviated \(.deviated_requests), bytes_diff_raw \(.bytes_diff_raw), sql \(.sql_statements[0])/\(.sql_statements[1]), llm rows \(.llm_rows[0])/\(.llm_rows[1]), \(.extra.seconds | floor) s"' "$rep")"
	else
		record "$g" fail "exit $status${detail:+, $detail} (log $out/$run.log)"
		return 1
	fi
}

if ! build >"$out/build.log" 2>&1; then
	record build fail "go build failed (log $out/build.log)"
	exit 1
fi

if [ "$target" = family ]; then
	fam=${HS_FAMILY_DIR:-corpus/private/recall}
	queries=$fam/queries.jsonl
	for f in "$fam/family.dump" "$queries" "$fam/fixtures/family/queries"; do
		[ -e "$f" ] || { record inputs fail "missing $f (P3.8)"; exit 1; }
	done
	pgb=$(pgbin) || { record inputs fail "postgres 18 not found (HSREF_PG_BIN)"; exit 1; }
	t0=$(TZ=UTC "$pgb/pg_restore" -l "$fam/family.dump" | sed -n 's/^; *Archive created at \(.*\) UTC$/\1/p')
	sum=$("$py" -I -c 'import hashlib, sys; print(hashlib.file_digest(open(sys.argv[1], "rb"), "sha256").hexdigest())' "$fam/family.dump")
	[ -n "$t0" ] && [ -n "$sum" ] || { record inputs fail "cannot read the archive time or hash of $fam/family.dump"; exit 1; }
	# Both names restore the same archive; the -noindex run drops the per-bank idx_mu_emb_* after the restore.
	jq -n --arg f family.dump --arg s "$sum" --arg t "$t0" --argjson b "$(wc -c <"$fam/family.dump" | tr -d ' ')" \
		'{snapshots: {family: {file: $f, bytes: $b, dump_sha256: $s, t0: $t, vector_indexes: 3},
		 "family-noindex": {file: $f, bytes: $b, dump_sha256: $s, t0: $t, vector_indexes: 0}}}' >"$out/snapshots.lock"
	src_args=(--lock "$out/snapshots.lock" --cache "$fam" --recordings "$fam/fixtures" --corpus family)
	all=$(wc -l <"$queries" | tr -d ' ')

	for p in E1:family-noindex E2:family; do
		prof=${p%%:*} snap=${p#*:}
		g=G3-D-$prof
		selected "$g" || continue
		drop=()
		[ "$snap" = family-noindex ] && drop=(--drop-vector-indexes)
		if compare "$g-self" "$prof-self" "$all" "$all" --self --profile "recall-$prof" --snapshot "$snap" ${drop[@]+"${drop[@]}"}; then
			compare "$g" "$prof" "$all" "$all" --profile "recall-$prof" --snapshot "$snap" ${drop[@]+"${drop[@]}"} "${one_union[@]}"
		else
			record "$g" fail "skipped: python_self_diff run failed"
		fi
	done

	# G3-E: the hermes body on every family base, plus the public corpus's hermes rows to banks that do not exist.
	if selected G3-E || selected G3-E-E2; then
		jq -c 'select(.profile == "hermes")' "$queries" >"$out/hermes.jsonl"
		jq -c 'select(.profile == "hermes" and .expect_status == 404)' testdata/recall/queries/public.jsonl >>"$out/hermes.jsonl"
		n=$(wc -l <"$out/hermes.jsonl" | tr -d ' ')
		missing=$(jq -c 'select(.expect_status == 404)' "$out/hermes.jsonl" | wc -l | tr -d ' ')
		queries=$out/hermes.jsonl
		for p in E1:family-noindex E2:family; do
			prof=${p%%:*} snap=${p#*:} g=G3-E
			[ "$prof" = E2 ] && g=G3-E-E2
			selected "$g" || continue
			drop=()
			[ "$snap" = family-noindex ] && drop=(--drop-vector-indexes)
			if compare "$g" "hermes-bytes-$prof" "$n" "$n" --profile "recall-$prof" --snapshot "$snap" ${drop[@]+"${drop[@]}"} --bytes --no-sql; then
				got=$(jq '.statuses["404/404"] // 0' "$out/hermes-bytes-$prof/report.json")
				[ "$got" -eq "$missing" ] || record "$g" fail "404/404 on $got of $missing rows to missing banks"
			fi
		done
		queries=$fam/queries.jsonl
	fi

	# D7 impact (Q1): analyzer windows with en,ru,de against all locales, on the corpus's distinct queries.
	if selected D7; then
		if "$heavy" -- "$py" -I tools/temporalcorpus/expect.py --d7 "$out/d7-impact.json" --queries "$queries" --t0 "$t0" >"$out/D7.log" 2>&1; then
			record D7 pass "$(jq -r '"\(.queries) queries, window changes \(.window_changes) (prod \(.window_changes_by_class.prod // 0))"' "$out/d7-impact.json")"
		else
			record D7 fail "expect.py failed (log $out/D7.log)"
		fi
	fi

	shopt -s nullglob
	jq -s '(map({(.gate): .}) | add // {}) as $g
		| {gates: ($g | to_entries | sort_by(.key) | map(.value)),
		   M3b_family: (([$g[] | .status] | all(. == "pass"))
			and (["G3-D-E1-self","G3-D-E1","G3-D-E2-self","G3-D-E2","G3-E","G3-E-E2","D7"] - ($g | keys) == []))}' \
		"$out"/G3-*.json "$out"/D7.json >"$out/summary.json.tmp"
	mv "$out/summary.json.tmp" "$out/summary.json"
	jq -r '"gate: M3b (family part) \(if .M3b_family then "green" else "not green" end)"' "$out/summary.json"
	failed=$(jq -r '[.gates[] | select(.status != "pass") | .gate] | join(" ")' "$out/summary.json")
	if [ -n "$only" ]; then
		failed=$(for f in $failed; do selected "$f" && echo "$f"; done | tr '\n' ' ')
	fi
	if [ -n "${failed// /}" ]; then
		echo "gate: failed: $failed"
		exit 1
	fi
	echo "gate: family green"
	exit 0
fi

all=$(wc -l <"$queries" | tr -d ' ')

if selected G3-A; then
	gotest_gate G3-A TestOracleConsolidationRecall -- env HS_ORACLE=1 HS_ORACLE_CASES=100000 HS_SNAPSHOT=public-noindex \
		go test -p 1 ./internal/recall/... ./internal/tags/... ./internal/temporal/... ./internal/pyfmt/... -run TestOracle -count=1 -v -timeout 3h
	ulp=$(grep -c 'ULP counter' "$out/G3-A.log")
	[ "$ulp" -gt 0 ] && echo "gate: G3-A ULP counters (P3-D11): $(grep -o 'ULP counter: [0-9]*' "$out/G3-A.log" | awk '{s += $3} END {print s}') floats in $ulp functions"
fi

if selected G3-B; then
	status=0
	{
		"$heavy" -- "$py" -I tools/pyoracle/gen_recall_sql.py --grid all --out testdata/recall/sql &&
			git diff --exit-code --stat -- testdata/recall/sql &&
			[ -z "$(git status --porcelain -- testdata/recall/sql)" ] &&
			"$heavy" -- go test ./internal/store/pg -run TestRecallSQLGolden -count=1 -v
	} >"$out/G3-B.log" 2>&1 || status=$?
	if detail=$(gotest_check "$out/G3-B.log" "$status" TestRecallSQLGolden); then
		record G3-B pass "goldens regenerated unchanged; $(grep -oE 'grid [abc]: [0-9]+ cases' "$out/G3-B.log" | tr '\n' ' ')"
	else
		record G3-B fail "$detail (log $out/G3-B.log)"
	fi
fi

if selected G3-C; then
	gotest_gate G3-C TestAnalyzerCorpus -- go test ./internal/temporal/... -run TestAnalyzerCorpus -count=1 -v
fi

runcache_pick E1-self E2-self E3-self E4-self E5-self E5b-self
# G3-D: --self first, then Python against Go, per profile (§5.1). E5 is two runs: graph off, temporal off.
for p in E1:public-noindex E2:public-hnsw E3:public-noindex E4:public-noindex E5:public-noindex E5b:public-noindex; do
	prof=${p%%:*} snap=${p#*:}
	g=G3-D-$prof
	selected "$g" || continue
	minimum=600
	[ "$prof" = E1 ] && minimum=3000
	if compare "$g-self" "$prof-self" "$all" "$minimum" --self --profile "recall-$prof" --snapshot "$snap"; then
		compare "$g" "$prof" "$all" "$minimum" --profile "recall-$prof" --snapshot "$snap" "${one_union[@]}" &&
			[ "$prof" = E1 ] &&
			compare "$g" "$prof-parallel" "$all" "$minimum" --profile "recall-$prof" --snapshot "$snap" --no-sql
	else
		record "$g" fail "skipped: python_self_diff run failed"
	fi
done

if selected G3-E; then
	compare G3-E hermes-bytes "$(rows '.profile == "hermes"')" 1 --profile recall-E1 --snapshot public-noindex \
		--filter profile=hermes --bytes --no-sql
	if [ -s "$out/hermes-bytes/report.json" ] &&
		[ "$(jq '.statuses["404/404"] // 0' "$out/hermes-bytes/report.json")" -eq 0 ]; then
		record G3-E fail "no 404/404 on a bank that does not exist"
	fi
fi

if selected G3-F || selected G3-H; then
	start_pg || { record G3-F fail "scratch postgres did not start"; record G3-H fail "scratch postgres did not start"; }
fi

if selected G3-F && [ -n "${HS_PG_URL:-}" ]; then
	gotest_gate G3-F 'TestRecallUsesPerBankIndex TestRecallSessionGUCs TestRecallUnnamedStatements TestRecallParamOIDs' -- \
		go test ./internal/store/pg -run 'TestRecallUsesPerBankIndex|TestRecallSessionGUCs|TestRecallUnnamedStatements|TestRecallParamOIDs' -count=1 -v
fi

if selected G3-G; then
	gotest_gate G3-G TestPortedCount -- go test ./internal/recall/... ./internal/tags/... ./internal/temporal/... ./internal/rerank/... -run TestPorted -count=1 -v
fi

# -rapid.checks is defined only in test binaries that import rapid; the other packages run without it.
if selected G3-H && [ -n "${HS_PG_URL:-}" ]; then
	pkgs=$(go list ./internal/recall/... ./internal/tags/...)
	rapid='' plain=''
	for p in $pkgs; do
		d=${p#github.com/nkopylov/hindsight-go-port/}
		grep -qs '^func TestProp' "$d"/*_test.go || continue
		if grep -qs 'pgregory.net/rapid' "$d"/*_test.go; then rapid="$rapid ./$d"; else plain="$plain ./$d"; fi
	done
	# shellcheck disable=SC2086
	gotest_gate G3-H TestPropSQLMatchesMirror -- sh -c "go test $rapid -run TestProp -count=1 -v -rapid.checks=10000 && go test $plain -run TestProp -count=1 -v"
fi

if selected G3-I; then
	status=0
	"$heavy" -- bin/golangci-lint run --max-issues-per-linter=0 --max-same-issues=0 \
		./internal/recall/... ./internal/tags/... ./internal/temporal/... ./internal/store/pg/... >"$out/G3-I.log" 2>&1 || status=$?
	unstable=$(grep -rnE 'sort\.(Slice|Sort)\(|slices\.SortFunc\(' --include='*.go' --exclude='*_test.go' \
		internal/recall internal/tags internal/temporal internal/store/pg || true)
	if [ "$status" -ne 0 ] || [ -n "$unstable" ]; then
		record G3-I fail "lint exit $status${unstable:+, unstable sorts: $(echo "$unstable" | cut -d: -f1,2 | tr '\n' ' ')} (log $out/G3-I.log)"
	else
		compare G3-I goself-E1 "$all" 3000 --go-self --profile recall-E1 --snapshot public-noindex
	fi
fi

if selected G3-J; then
	gotest_gate G3-J TestAcceptedHaveDeviation -- go test ./internal/harness/recallcmp -run TestAcceptedHaveDeviation -count=1 -v
fi

if selected G3-K; then
	status=0
	"$heavy" -- scripts/p3/sdk-recall.sh >"$out/G3-K.log" 2>&1 || status=$?
	if [ "$status" -eq 0 ]; then
		record G3-K pass "$(grep -E '^sdk-recall: proxy' "$out/G3-K.log")"
	else
		record G3-K fail "exit $status (log $out/G3-K.log)"
	fi
fi

if selected M3a-graph-order; then
	gotest_gate M3a-graph-order TestGraphOrderAcrossUUIDs -- env HS_ORACLE=1 HS_SNAPSHOT=public-noindex \
		go test ./internal/store/pg -run TestGraphOrderAcrossUUIDs -count=1 -v
fi

shopt -s nullglob
# Milestones over this run's and earlier runs' gate files (a gate never run counts as not green).
m3a='G3-A G3-B G3-C G3-D-E1 G3-D-E2 G3-E G3-F M3a-graph-order'
jq -s --arg m3a "$m3a" '
	(map({(.gate): .}) | add // {}) as $g
	| ($m3a | split(" ")) as $need
	| {gates: ($g | to_entries | sort_by(.key) | map(.value)),
	   M3a: ([$need[] | $g[.].status // "missing"] | all(. == "pass")),
	   M3b_public: (([$g[] | .status] | all(. == "pass"))
		and ([ "G3-A","G3-B","G3-C","G3-D-E1","G3-D-E2","G3-D-E3","G3-D-E4","G3-D-E5","G3-D-E5b","G3-E","G3-F",
		       "G3-G","G3-H","G3-I","G3-J","G3-K","M3a-graph-order"] - ($g | keys) == [])),
	   family: "P3.22 (MAC-ONLY)"}' "$out"/G3-*.json "$out"/M3a-*.json 2>/dev/null >"$out/summary.json.tmp"
mv "$out/summary.json.tmp" "$out/summary.json"
jq -r '"gate: M3a \(if .M3a then "green" else "not green" end); M3b (public part) \(if .M3b_public then "green" else "not green" end); family: \(.family)"' "$out/summary.json"

failed=$(jq -r '[.gates[] | select(.status != "pass") | .gate] | join(" ")' "$out/summary.json")
if [ -n "$only" ]; then
	failed=$(for f in $failed; do selected "$f" && echo "$f"; done | tr '\n' ' ')
fi
if [ -n "${failed// /}" ]; then
	echo "gate: failed: $failed"
	exit 1
fi
echo "gate: $target green"
