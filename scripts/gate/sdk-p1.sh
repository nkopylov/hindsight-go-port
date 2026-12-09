#!/usr/bin/env bash
# G1.7 (plan phase 1 §5): reference SDK test lists against the Go server, under hsrun pair with p1-ref.
# Counts must equal sdk-p1.lst.
#
#   scripts/gate/sdk-p1.sh [--direct | --split] [--runs N]   both lists by default, N consecutive runs (default 3)
#
# direct: the lists that need no retain. One pair, each side on its own database: side A (Python) is the
#   precondition, side B (Go) the gate.
# split: the lists that retain, recall or reflect. One pair with --shared-db: both servers on one database,
#   tools/splitproxy sends retain/reflect to Python and everything else (recall included, P3.19) to Go. Side A (plain Python)
#   is the precondition, side P (the proxy) the gate; the proxy log must show Go traffic and no Go 5xx.
# The SDK sources are copied from reference/ (unchanged) into .sdk-cache/ and run from there.
set -euo pipefail

root=$(cd "$(dirname "$0")/../.." && pwd)
cd "$root"

PY_VERSION=3.12.3
cache=.sdk-cache
lst=scripts/gate/sdk-p1.lst
clients=reference/hindsight-clients

# filter <suite>: the test selection of suite go|py|ts for $list
filter() {
	case "$list $1" in
	"direct go") echo '^(TestCreateBank|TestSetMission|TestListBanks|TestDeleteBank)$' ;;
	"direct py") echo 'TestMission' ;;
	"direct ts") echo 'set mission|the profile endpoint is gone' ;;
	"split go") echo '^(TestRetain.*|TestCreateBank|TestSetMission|TestListBanks|TestDeleteBank)$' ;;
	"split py") echo 'TestListMemories or TestBankStats or TestOperations or TestDocuments or TestEntities or TestDeleteBank or TestAsyncDeleteBank or TestRetainWithTags' ;;
	"split ts") echo 'list all memories|list with pagination|get bank stats|list operations|delete document|get document|list entities|get entity|delete bank' ;;
	esac
}

lists="direct split" runs=3 inner=0
while [ $# -gt 0 ]; do
	case "$1" in
	--direct) lists=direct ;;
	--split) lists="split" ;;
	--runs) runs=$2; shift ;;
	--inner) inner=1 ;;
	*) echo "sdk-p1: unknown argument $1" >&2; exit 2 ;;
	esac
	shift
done

setup() {
	local pins=() p v
	for p in pytest pytest-asyncio pytest-timeout; do
		v=$(locked "$p")
		[ -n "$v" ] || { echo "sdk-p1: $p not in reference/uv.lock" >&2; exit 2; }
		pins+=("$p==$v")
	done
	mkdir -p "$cache"
	for c in go python typescript; do
		rsync -a --delete --exclude node_modules --exclude dist --exclude .venv "$clients/$c/" "$cache/$c/"
	done
	if [ ! -x "$cache/venv/bin/python" ]; then
		uv python install "$PY_VERSION"
		uv venv --no-config --managed-python --python "$PY_VERSION" --clear "$cache/venv"
	fi
	uv pip install --no-config --quiet --python "$cache/venv" --default-index https://pypi.org/simple \
		"$cache/python[test]" "${pins[@]}"
	if [ ! -d "$cache/typescript/node_modules" ] || [ "$cache/typescript/package.json" -nt "$cache/typescript/node_modules" ]; then
		(cd "$cache/typescript" && npm install --no-audit --no-fund --loglevel=error && touch node_modules)
	fi
	(cd "$cache/go" && go mod download)
}

# expected <suite>: "passed skipped" from sdk-p1.lst
expected() {
	awk -F'\t' -v s="$1" -v l="$list" '$1 == s && $2 == l { print $3, $4 }' "$lst"
}

# excluded <suite>: the suite's excluded test names for $list from sdk-p1.lst, joined with "|"
excluded() {
	awk -F'\t' -v s="$1" -v l="$list" '$1 == "exclude" && $2 == s && $3 == l { printf "%s%s", (n++ ? "|" : ""), $4 }' "$lst"
}

# locked <package>: its version in the reference monorepo uv.lock
locked() {
	awk -v n="$1" '$0 == "name = \"" n "\"" { getline; gsub(/version = |"/, ""); print; exit }' reference/uv.lock
}

# check <side> <suite> <passed> <failed> <skipped>
check() {
	local side=$1 suite=$2 passed=${3:-?} failed=${4:-?} skipped=${5:-?} want
	want=$(expected "$suite")
	printf 'sdk-p1: %s run %s side %s %-3s passed %s failed %s skipped %s (want %s)\n' \
		"$list" "$run" "$side" "$suite" "$passed" "$failed" "$skipped" "${want:-?}"
	if [ "$failed" != 0 ] || [ "$passed $skipped" != "$want" ]; then
		bad+=("$list run $run side $side $suite")
	fi
}

run_go() {
	local url=$1 log=$2 rc=0 skip
	skip=$(excluded go)
	(cd "$cache/go" && HINDSIGHT_API_URL=$url go test -count=1 -v -tags=integration -run "$(filter go)" \
		-skip "^(${skip:-^})\$" .) >"$log" 2>&1 || rc=$?
	local p f s
	p=$(grep -c '^--- PASS' "$log" || true)
	f=$(grep -c '^--- FAIL' "$log" || true)
	s=$(grep -c '^--- SKIP' "$log" || true)
	[ "$rc" = 0 ] || [ "$f" != 0 ] || f=1
	echo "$p $f $s"
}

run_py() {
	local url=$1 log=$2 xml=$3 rc=0 k skip
	k=$(filter py)
	skip=$(excluded py)
	[ -z "$skip" ] || k="($k) and not (${skip//|/ or })"
	(cd "$cache/python" && HINDSIGHT_API_URL=$url ../venv/bin/python -m pytest -o addopts="--timeout 300 -v" \
		-p no:cacheprovider --junitxml="$xml" tests/test_main_operations.py -k "$k") >"$log" 2>&1 || rc=$?
	"$cache/venv/bin/python" -I -c '
import sys, xml.etree.ElementTree as ET
r = ET.parse(sys.argv[1]).getroot()
s = r if r.tag == "testsuite" else r.find("testsuite")
t, f, e, k = (int(s.get(a, 0)) for a in ("tests", "failures", "errors", "skipped"))
bad = int(f + e > 0 or sys.argv[2] != "0")
print(t - f - e - k, bad, k)' "$xml" "$rc"
}

run_ts() {
	local url=$1 log=$2 json=$3 rc=0
	(cd "$cache/typescript" && HINDSIGHT_API_URL=$url npx jest tests/main_operations.test.ts -t "$(filter ts)" \
		--json --outputFile="$json") >"$log" 2>&1 || rc=$?
	"$cache/venv/bin/python" -I -c '
import json, sys
r = json.load(open(sys.argv[1]))
bad = int(r["numFailedTests"] + r["numRuntimeErrorTestSuites"] > 0 or sys.argv[2] != "0")
print(r["numPassedTests"], bad, r["numPendingTests"] + r["numTodoTests"])' "$json" "$rc"
}

if [ "$inner" = 0 ]; then
	setup
	rc=0
	for list in $lists; do
		shared=--shared-db
		[ "$list" = split ] || shared=--shared-db=false
		go run ./cmd/hsrun pair --profile p1-ref --server python,go "$shared" -- \
			"$root/scripts/gate/sdk-p1.sh" --inner "--$list" --runs "$runs" || rc=1
	done
	exit "$rc"
fi

list=$lists
mkdir -p "$root/runs"
out=$(mktemp -d "$root/runs/sdk-p1.XXXXXX")
abs=$(cd "$out" && pwd)
bad=()
sides="A B"
if [ "$list" = split ]; then
	go build -o "$abs/splitproxy" ./tools/splitproxy
	"$abs/splitproxy" -python "$HS_PY_URL" -go "$HS_GO_URL" -log "$abs/proxy.jsonl" -url-file "$abs/proxy.url" \
		>"$abs/splitproxy.log" 2>&1 &
	proxy_pid=$!
	trap 'kill "$proxy_pid" 2>/dev/null || true' EXIT
	for _ in $(seq 1 100); do
		[ -s "$abs/proxy.url" ] && break
		kill -0 "$proxy_pid" 2>/dev/null || { cat "$abs/splitproxy.log" >&2; exit 1; }
		sleep 0.1
	done
	proxy_url=$(cat "$abs/proxy.url")
	sides="A P"
fi
for run in $(seq 1 "$runs"); do
	for side in $sides; do
		case $side in
		A) url=$HS_PY_URL ;;
		B) url=$HS_GO_URL ;;
		P) url=$proxy_url ;;
		esac
		d="$abs/$run-$side"
		mkdir -p "$d"
		# shellcheck disable=SC2046
		check "$side" go $(run_go "$url" "$d/go.log")
		# shellcheck disable=SC2046
		check "$side" py $(run_py "$url" "$d/py.log" "$d/py.xml")
		# shellcheck disable=SC2046
		check "$side" ts $(run_ts "$url" "$d/ts.log" "$d/ts.json")
	done
done
if [ "$list" = split ]; then
	summary=$("$cache/venv/bin/python" -I -c '
import collections, json, sys
n = collections.Counter()
for line in open(sys.argv[1]):
    e = json.loads(line)
    n[e["side"]] += 1
    if e["side"] == "go" and e["status"] >= 500:
        n["go5xx"] += 1
print(n["python"], n["go"], n["go5xx"])' "$abs/proxy.jsonl")
	read -r n_py n_go n_go5xx <<<"$summary"
	echo "sdk-p1: split proxy routed $n_py requests to Python (retain/reflect), $n_go to Go, Go 5xx $n_go5xx"
	if [ "$n_go" = 0 ] || [ "$n_py" = 0 ] || [ "$n_go5xx" != 0 ]; then
		bad+=("split proxy: python $n_py, go $n_go, go 5xx $n_go5xx")
	fi
fi
if [ ${#bad[@]} -ne 0 ]; then
	printf 'sdk-p1: FAIL %s\n' "${bad[@]}" >&2; echo "sdk-p1: logs in $out" >&2
	exit 1
fi
/bin/rm -rf "$out"
echo "sdk-p1: $list list green on Python and Go, $runs consecutive runs"
