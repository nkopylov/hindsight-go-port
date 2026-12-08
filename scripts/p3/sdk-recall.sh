#!/usr/bin/env bash
# G3-K (plan phase 3 §5): the recall tests of the reference SDKs (py/ts/go) through tools/splitproxy, which
# sends recall to the Go server and retain/reflect to the Python server, both on one database
# (hsrun pair --profile p1-ref --shared-db). Side A (plain Python) is the precondition, side P (the proxy)
# the gate: counts must equal scripts/p3/sdk-recall.lst, and the proxy log must show recall answered by
# Go with no Go 5xx.
#
#   scripts/p3/sdk-recall.sh [--runs N]   N consecutive runs (default 1)
#
# The SDK sources are copied from reference/ (unchanged) into .sdk-cache/ and run from there.
set -euo pipefail

root=$(cd "$(dirname "$0")/../.." && pwd)
cd "$root"

PY_VERSION=3.12.3
cache=.sdk-cache
lst=scripts/p3/sdk-recall.lst
clients=reference/hindsight-clients

filter() {
	case "$1" in
	go) echo '^TestRecall.*$' ;;
	py) echo 'recall' ;;
	ts) echo 'recall|TestRecall' ;;
	esac
}

runs=1 inner=0
while [ $# -gt 0 ]; do
	case "$1" in
	--runs) runs=$2; shift ;;
	--inner) inner=1 ;;
	*) echo "sdk-recall: unknown argument $1" >&2; exit 2 ;;
	esac
	shift
done

locked() {
	awk -v n="$1" '$0 == "name = \"" n "\"" { getline; gsub(/version = |"/, ""); print; exit }' reference/uv.lock
}

setup() {
	local pins=() p v
	for p in pytest pytest-asyncio pytest-timeout; do
		v=$(locked "$p")
		[ -n "$v" ] || { echo "sdk-recall: $p not in reference/uv.lock" >&2; exit 2; }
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

# expected <suite>: "passed skipped" from the list
expected() {
	awk -F'\t' -v s="$1" '$1 == s { print $2, $3 }' "$lst"
}

# excluded <suite>: excluded test names joined with "|"
excluded() {
	awk -F'\t' -v s="$1" '$1 == "exclude" && $2 == s { printf "%s%s", (n++ ? "|" : ""), $3 }' "$lst"
}

check() {
	local side=$1 suite=$2 passed=${3:-?} failed=${4:-?} skipped=${5:-?} want
	want=$(expected "$suite")
	printf 'sdk-recall: run %s side %s %-3s passed %s failed %s skipped %s (want %s)\n' \
		"$run" "$side" "$suite" "$passed" "$failed" "$skipped" "${want:-?}"
	if [ "$failed" != 0 ] || [ "$passed $skipped" != "$want" ]; then
		bad+=("run $run side $side $suite")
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
	local pattern skip
	pattern=$(filter ts)
	skip=$(excluded ts)
	[ -z "$skip" ] || pattern="^(?!(?:$skip)\$).*(?:$pattern)"
	(cd "$cache/typescript" && HINDSIGHT_API_URL=$url npx jest tests/main_operations.test.ts -t "$pattern" \
		--json --outputFile="$json") >"$log" 2>&1 || rc=$?
	"$cache/venv/bin/python" -I -c '
import json, sys
r = json.load(open(sys.argv[1]))
bad = int(r["numFailedTests"] + r["numRuntimeErrorTestSuites"] > 0 or sys.argv[2] != "0")
print(r["numPassedTests"], bad, r["numPendingTests"] + r["numTodoTests"])' "$json" "$rc"
}

if [ "$inner" = 0 ]; then
	setup
	exec go run ./cmd/hsrun pair --profile p1-ref --server python,go --shared-db -- \
		"$root/scripts/p3/sdk-recall.sh" --inner --runs "$runs"
fi

mkdir -p "$root/runs"
out=$(mktemp -d "$root/runs/sdk-recall.XXXXXX")
abs=$(cd "$out" && pwd)
bad=()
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
for run in $(seq 1 "$runs"); do
	for side in A P; do
		url=$HS_PY_URL
		[ "$side" = A ] || url=$proxy_url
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
summary=$("$cache/venv/bin/python" -I -c '
import collections, json, sys
n = collections.Counter()
for line in open(sys.argv[1]):
    e = json.loads(line)
    n[e["side"]] += 1
    if e["side"] == "go" and e["path"].endswith("/memories/recall"):
        n["recall"] += 1
    if e["side"] == "python" and e["path"].endswith("/memories/recall"):
        n["pyrecall"] += 1
    if e["side"] == "go" and e["status"] >= 500:
        n["go5xx"] += 1
print(n["python"], n["go"], n["recall"], n["pyrecall"], n["go5xx"])' "$abs/proxy.jsonl")
read -r n_py n_go n_recall n_pyrecall n_go5xx <<<"$summary"
echo "sdk-recall: proxy routed $n_py requests to Python (retain/reflect), $n_go to Go ($n_recall recall), Python recall $n_pyrecall, Go 5xx $n_go5xx"
if [ "$n_recall" = 0 ] || [ "$n_pyrecall" != 0 ] || [ "$n_py" = 0 ] || [ "$n_go5xx" != 0 ]; then
	bad+=("split proxy: python $n_py, go $n_go, go recall $n_recall, python recall $n_pyrecall, go 5xx $n_go5xx")
fi
if [ ${#bad[@]} -ne 0 ]; then
	printf 'sdk-recall: FAIL %s\n' "${bad[@]}" >&2; echo "sdk-recall: logs in $out" >&2
	exit 1
fi
/bin/rm -rf "$out"
echo "sdk-recall: green on Python and through the proxy (recall on Go), $runs run(s)"
