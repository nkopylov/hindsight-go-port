#!/usr/bin/env bash
# G1.7 (plan phase 1 §5): reference SDK test lists against the Go server, under hsrun pair with p1-ref.
# Side A (Python) runs the same lists first; that is the precondition. Counts must equal sdk-p1.lst.
#
#   scripts/gate/sdk-p1.sh --direct [--runs N]   the "direct" list (no retain), N consecutive runs (default 3)
#
# The split-proxy lists need tools/splitproxy (P1.32); without --direct the script refuses.
# The SDK sources are copied from reference/ (unchanged) into .sdk-cache/ and run from there.
set -euo pipefail

root=$(cd "$(dirname "$0")/../.." && pwd)
cd "$root"

PY_VERSION=3.12.3
cache=.sdk-cache
lst=scripts/gate/sdk-p1.lst
clients=reference/hindsight-clients

GO_DIRECT='^(TestCreateBank|TestSetMission|TestListBanks|TestDeleteBank)$'
PY_DIRECT='TestMission'
TS_DIRECT='set mission|the profile endpoint is gone'

list="" runs=3 inner=0
while [ $# -gt 0 ]; do
	case "$1" in
	--direct) list=direct ;;
	--runs) runs=$2; shift ;;
	--inner) inner=1 ;;
	*) echo "sdk-p1: unknown argument $1" >&2; exit 2 ;;
	esac
	shift
done
if [ "$list" != direct ]; then
	echo "sdk-p1: only --direct is available; the split-proxy lists need tools/splitproxy (P1.32)" >&2
	exit 2
fi

setup() {
	mkdir -p "$cache"
	for c in go python typescript; do
		rsync -a --delete --exclude node_modules --exclude dist --exclude .venv "$clients/$c/" "$cache/$c/"
	done
	if [ ! -x "$cache/venv/bin/python" ]; then
		uv python install "$PY_VERSION"
		uv venv --no-config --managed-python --python "$PY_VERSION" --clear "$cache/venv"
	fi
	uv pip install --no-config --quiet --python "$cache/venv" --default-index https://pypi.org/simple \
		"$cache/python[test]" pytest-timeout
	if [ ! -d "$cache/typescript/node_modules" ] || [ "$cache/typescript/package.json" -nt "$cache/typescript/node_modules" ]; then
		(cd "$cache/typescript" && npm install --no-audit --no-fund --loglevel=error && touch node_modules)
	fi
	(cd "$cache/go" && go mod download)
}

# expected <suite>: "passed skipped" from sdk-p1.lst
expected() {
	awk -F'\t' -v s="$1" -v l="$list" '$1 == s && $2 == l { print $3, $4 }' "$lst"
}

# check <side> <suite> <passed> <failed> <skipped>
check() {
	local side=$1 suite=$2 passed=${3:-?} failed=${4:-?} skipped=${5:-?} want
	want=$(expected "$suite")
	printf 'sdk-p1: run %s side %s %-3s passed %s failed %s skipped %s (want %s)\n' \
		"$run" "$side" "$suite" "$passed" "$failed" "$skipped" "${want:-?}"
	if [ "$failed" != 0 ] || [ "$passed $skipped" != "$want" ]; then
		bad+=("run $run side $side $suite")
	fi
}

run_go() {
	local url=$1 log=$2 rc=0
	(cd "$cache/go" && HINDSIGHT_API_URL=$url go test -count=1 -v -tags=integration -run "$GO_DIRECT" .) >"$log" 2>&1 || rc=$?
	local p f s
	p=$(grep -c '^--- PASS' "$log" || true)
	f=$(grep -c '^--- FAIL' "$log" || true)
	s=$(grep -c '^--- SKIP' "$log" || true)
	[ "$rc" = 0 ] || [ "$f" != 0 ] || f=1
	echo "$p $f $s"
}

run_py() {
	local url=$1 log=$2 xml=$3 rc=0
	(cd "$cache/python" && HINDSIGHT_API_URL=$url ../venv/bin/python -m pytest -o addopts="--timeout 300 -v" \
		-p no:cacheprovider --junitxml="$xml" tests/test_main_operations.py -k "$PY_DIRECT") >"$log" 2>&1 || rc=$?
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
	(cd "$cache/typescript" && HINDSIGHT_API_URL=$url npx jest tests/main_operations.test.ts -t "$TS_DIRECT" \
		--json --outputFile="$json") >"$log" 2>&1 || rc=$?
	"$cache/venv/bin/python" -I -c '
import json, sys
r = json.load(open(sys.argv[1]))
bad = int(r["numFailedTests"] + r["numRuntimeErrorTestSuites"] > 0 or sys.argv[2] != "0")
print(r["numPassedTests"], bad, r["numPendingTests"] + r["numTodoTests"])' "$json" "$rc"
}

if [ "$inner" = 0 ]; then
	setup
	exec go run ./cmd/hsrun pair --profile p1-ref --server python,go -- "$root/scripts/gate/sdk-p1.sh" --inner --direct --runs "$runs"
fi

out=$(mktemp -d "$root/runs/sdk-p1.XXXXXX")
abs=$(cd "$out" && pwd)
bad=()
for run in $(seq 1 "$runs"); do
	for side in A B; do
		if [ "$side" = A ]; then url=$HS_PY_URL; else url=$HS_GO_URL; fi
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
if [ ${#bad[@]} -ne 0 ]; then
	printf 'sdk-p1: FAIL %s\n' "${bad[@]}" >&2; echo "sdk-p1: logs in $out" >&2
	exit 1
fi
/bin/rm -rf "$out"
echo "sdk-p1: $list list green on Python and Go, $runs consecutive runs"
