#!/usr/bin/env bash
# Self-test of evidence.sh on a throwaway git repository under runs/, so the real tree and out/ are never touched.
set -eu

root=$(cd "$(dirname "$0")/../.." && pwd)
ev=$root/scripts/harness/evidence.sh
mkdir -p "$root/runs"
tmp=$(mktemp -d "$root/runs/evidence-selftest.XXXXXX")
trap '/bin/rm -rf "$tmp"' EXIT
repo=$tmp/repo
mkdir -p "$repo"
cd "$repo"
git init -q
git config user.email selftest@example.invalid
git config user.name selftest
echo one >tracked.txt
git add tracked.txt
git commit -qm init
head=$(git rev-parse HEAD)

fails=0
check() { # name [jq options] jq-expr file
	local name=$1
	shift
	if jq -e "$@" >/dev/null; then echo "ok   $name"; else echo "FAIL $name"; fails=$((fails + 1)); fi
}
expect_code() { # name want got
	if [ "$2" = "$3" ]; then echo "ok   $1"; else echo "FAIL $1: exit $3, want $2"; fails=$((fails + 1)); fi
}
bundle_of() { sed -n "s|^evidence: $repo/||p" "${1:-$tmp/err}"; }

mkdir -p out/old out/evidence/x
echo '{"old":true}' >out/old/summary.json
echo '{"own":true}' >out/evidence/x/summary.json
sleep 1

set +e
"$ev" T.1 -- sh -c 'seq 1 250; mkdir -p out/new runs/r; echo "{\"passed\":3}" >out/new/summary.json; echo "not json" >runs/r/summary.json; exit 3' x 'a b' >/dev/null 2>"$tmp/err"
code=$?
set -e
expect_code "exit code passes through" 3 "$code"
b=$(bundle_of)
expect_code "path printed" 1 "$(grep -c "^evidence: $repo/out/evidence/T.1/$head-[0-9]\{8\}T[0-9]\{6\}Z-[0-9a-f]\{8\}\.json\$" "$tmp/err")"
check "bundle fields" --arg h "$head" '.schema == "evidence/1" and .task == "T.1" and .head == $h and .head_end == $h
	and .dirty == false and .diff_sha256 == null and .exit_code == 3 and .cwd == "."
	and .changed_paths == [] and .untracked_paths == ["out/"]
	and (.start | test("^[0-9-]+T[0-9:]+Z$")) and (.duration_s | type) == "number"' "$b"
check "command argv kept" '.command == ["sh", "-c", .command[2], "x", "a b"]' "$b"
check "output tail is the last 200 lines" '(.output_tail | split("\n")) as $l
	| .output_lines == 250 and $l[0] == "51" and $l[199] == "250" and ($l | length) == 201' "$b"
check "new summaries only, invalid JSON flagged" '.summaries == [
	{path: "out/new/summary.json", content: {passed: 3}},
	{path: "runs/r/summary.json", content: null, error: "not valid JSON"}]' "$b"

mkdir -p sub
set +e
(cd sub && "$ev" T.2 -- sh -c 'mkdir -p o && echo "{\"z\":1}" >o/summary.json; mkdir -p ../out/n2 && echo "{}" >../out/n2/summary.json' _ --out o >/dev/null 2>"$tmp/err")
code=$?
(cd sub && "$ev" T.2 -- sh -c 'mkdir -p ../out/n3 && echo "{}" >../out/n3/summary.json' _ --out ../out/n3 >/dev/null 2>"$tmp/err2")
set -e
expect_code "--out run exits 0" 0 "$code"
check "--out DIR limits the search, paths relative to root" '.summaries == [{path: "sub/o/summary.json", content: {z: 1}}] and .cwd == "sub"' "$(bundle_of)"
check "relative --out above the cwd" '.summaries == [{path: "out/n3/summary.json", content: {}}]' "$(bundle_of "$tmp/err2")"

echo two >tracked.txt
diff=$(git diff --binary HEAD -- | { if command -v sha256sum >/dev/null; then sha256sum; else shasum -a 256; fi; } | cut -d' ' -f1)
"$ev" T.1 -- true 2>"$tmp/err"
d=$(bundle_of)
case $d in "out/evidence/T.1/$head-dirty-${diff:0:12}-"*) dn=ok ;; *) dn=$d ;; esac
expect_code "dirty name" ok "$dn"
check "dirty run gets its own file" --arg d "$diff" '.dirty == true and .diff_sha256 == $d and .dirty_end == true and .exit_code == 0
	and .changed_paths == ["tracked.txt"]' "$d"
check "clean bundle kept" '.exit_code == 3' "$b"
git checkout -q tracked.txt

"$ev" T.4 -- sh -c 'echo three >tracked.txt; echo new >added.txt' 2>"$tmp/err"
check "edit during the run shows in the end state" '.dirty == false and .changed_paths == [] and .dirty_end == true
	and .diff_sha256_end != null and .changed_paths_end == ["tracked.txt"]
	and (.untracked_paths_end - .untracked_paths) == ["added.txt"]' "$(bundle_of)"
git checkout -q tracked.txt
/bin/rm -f added.txt

set +e
"$ev" T.5 -- false 2>/dev/null
"$ev" T.5 -- true 2>/dev/null
"$ev" T.5 -- true 2>/dev/null
"$ev" T.5 -- true 2>/dev/null
set -e
check "every run kept: later passes do not replace a failure" -s '(map(.exit_code) | sort) == [0, 0, 0, 1]
	and (map(select(.command == ["true"])) | length) == 3' out/evidence/T.5/*.json
expect_code "one file per run" 4 "$(find out/evidence/T.5 -name '*.json' | wc -l | tr -d ' ')"
expect_code "no partial file left" 0 "$(find out/evidence/T.5 -name '.partial*' | wc -l | tr -d ' ')"
"$ev" T.6 -- true 2>/dev/null &
"$ev" T.6 -- true 2>/dev/null &
"$ev" T.6 -- true 2>/dev/null &
wait
expect_code "concurrent identical runs keep one file each" 3 "$(find out/evidence/T.6 -name '*.json' | wc -l | tr -d ' ')"

set +e
"$ev" T.3 -- /nonexistent/cmd >/dev/null 2>&1
expect_code "missing command" 127 "$?"
"$ev" T.3 true >/dev/null 2>&1
expect_code "usage error" 2 "$?"
"$ev" ../x -- true >/dev/null 2>&1
expect_code "task id with a path rejected" 2 "$?"
set -e

if [ "$fails" -ne 0 ]; then
	echo "evidence-selftest: $fails failed"
	exit 1
fi
echo "evidence-selftest: all checks passed"
