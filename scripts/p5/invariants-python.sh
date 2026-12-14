#!/usr/bin/env bash
# The harness invariants on Python 1.3.0 (plan P5.22, gate G5.9): an invariant may gate Go only if it is empty there.
# Three sources: the mental-model, page, directive, template and MCP system tests (checked after every test), the
# phase-5 scenarios of the 5B gate replayed under the exact profile (after every step), and the same scenarios in
# production mode (profile prod: real clock, production concurrency, HNSW) against the scripted stub as upstream.
# No production-mode run: M07 and M16 wait out a refresh interval, M15 needs the webhook allowlist of the exact
# profile, M13 and N03 have no rulebook.
#   scripts/p5/invariants-python.sh [--only systest,exact,prod]
# Writes runs/p5/invariants-python.json: per invariant the checks and the rows of each source. Exit 1 when a
# gate-severity invariant has rows outside scripts/p5/invariants-python.accepted.tsv. Run directories go to runs/p5/invariants-python/.
set -euo pipefail
root=$(cd "$(dirname "$0")/../.." && pwd)
cd "$root"
# shellcheck source=scripts/harness/runcache-lib.sh
. scripts/harness/runcache-lib.sh

only=systest,exact,prod
[ "${1:-}" != --only ] || only=$2
want() { [[ ",$only," == *",$1,"* ]]; }
out=runs/p5/invariants-python
heavy=scripts/harness/heavy.sh
mkdir -p "$out"
bin=$(scripts/harness/build.sh)
export HSRUN=$bin/hsrun
ids=(M01 M02 M03 M04 M05 M06 M07 M08 M09 M10 M11 M12 M13 M14 M15 M16 N03)
noprod=' M07 M13 M15 M16 N03 '
failed=()

if want systest; then
	tests=()
	while IFS= read -r line; do
		case $line in '' | '#'*) continue ;; esac
		tests+=("$line")
	done <harness/systest/p5-invariants.txt
	export PG0_EXECUTABLE=${PG0_EXECUTABLE:-$root/.venv-ref/lib/python3.12/site-packages/pg0/bin/pg0}
	export HINDSIGHT_SYSTEST_PG0=${P5_INV_PG0:-hindsight-systest-p5inv:15498}
	drop_pg0() { "$PG0_EXECUTABLE" drop --name "${HINDSIGHT_SYSTEST_PG0%%:*}" --force >/dev/null 2>&1 || true; }
	drop_pg0
	trap drop_pg0 EXIT
	env -u HINDSIGHT_SYSTEST_SERVER_CMD -u HINDSIGHT_SYSTEST_WORKER_CMD -u HINDSIGHT_SYSTEST_ADMIN_CMD \
		HINDSIGHT_SYSTEST_INVARIANTS_CMD="$bin/hsrun invariants --url {url} --dims {dim} --violations" \
		"$heavy" -- scripts/harness/run-systest.sh --label p5-invariants -- "${tests[@]}"
	[ -s runs/systest/p5-invariants-1.results.json ] || failed+=(systest)
	[ -e runs/systest/p5-invariants-1.invariants.jsonl ] || : >runs/systest/p5-invariants-1.invariants.jsonl
fi

if want exact; then
	for id in "${ids[@]}"; do
		scen=$(basename "$(ls corpus/p5/"$id"-*.yaml)" .yaml)
		runcache_flags "$id"
		"$heavy" -- "$HSRUN" run --server python --profile exact --mode replay --recordings testdata/cassettes --invariants-each-step \
			--scenario "$scen" --out "$out/exact/$scen" --drop-pgdata "${rc_flags[@]}" >"$out/exact-$scen.log" 2>&1 || failed+=("exact:$scen")
	done
fi

if want prod; then
	for id in "${ids[@]}"; do
		[[ $noprod != *" $id "* ]] || continue
		scen=$(basename "$(ls corpus/p5/"$id"-*.yaml)" .yaml)
		P5_PROFILE=prod P5_RECORD_OUT=$out/prod P5_RECORDINGS=$out/prod-fixtures P5_RECORD_FLAGS='--invariants-each-step --drop-pgdata' \
			"$heavy" -- harness/scripted/record.sh "$id" >"$out/prod-$scen.log" 2>&1 || failed+=("prod:$scen")
	done
	/bin/rm -rf "$out/prod-fixtures"
fi

python3 -I - "$out" <<'EOF' || failed+=(red)
import collections, glob, hashlib, json, os, re, sys

out = sys.argv[1]
report = {}
for path in sorted(glob.glob("harness/sql/invariants/*.sql")):
    sql = open(path, encoding="utf-8").read()
    head = dict(l[3:].split(": ", 1) for l in sql.splitlines() if l.startswith("-- ") and ": " in l)
    report[os.path.basename(path)[:-4]] = {"severity": head.get("severity", "gate"), "sql_sha256": hashlib.sha256(sql.encode()).hexdigest()}
old = {}
if os.path.exists("runs/p5/invariants-python.json"):
    old = json.load(open("runs/p5/invariants-python.json"))["invariants"]
for name, row in report.items():
    kept = old.get(name, {})
    for source in ("systest", "exact", "prod"):
        if source in kept and kept.get("sql_sha256") == row["sql_sha256"]:
            row[source] = kept[source]


def steps(source):
    checks, rows, samples = collections.Counter(), collections.Counter(), collections.defaultdict(list)
    files = glob.glob(f"{out}/{source}/*/*/steps/*/invariants.json")
    for f in sorted(files):
        for r in json.load(open(f))["results"]:
            if r.get("skipped"):
                continue
            checks[r["name"]] += 1
            rows[r["name"]] += r["rows"]
            if r["rows"]:
                samples[r["name"]].append(f[len(out) + 1:] + ": " + "; ".join(r.get("sample", [])[:2]))
    return files, checks, rows, samples


for source in ("exact", "prod"):
    files, checks, rows, samples = steps(source)
    if not files:
        continue
    for name, row in report.items():
        row[source] = {"checks": checks[name], "rows": rows[name]}
        if samples[name]:
            row[source]["samples"] = samples[name][:5]
res = "runs/systest/p5-invariants-1.results.json"
if os.path.exists(res):
    tests = json.load(open(res))
    tests = tests.get("tests", tests) if isinstance(tests, dict) else tests
    accepted = [l.rstrip("\n").split("\t") for l in open("scripts/p5/invariants-python.accepted.tsv") if l.strip() and l[0] != "#"]
    seen, known = collections.defaultdict(list), collections.defaultdict(list)
    for line in open("runs/systest/p5-invariants-1.invariants.jsonl"):
        r = json.loads(line)
        name = r["violation"].get("name") if isinstance(r["violation"], dict) else None
        if name not in report:
            sys.exit(f"invariants-python: the check after {r['test']} did not run: {line[:600]}")
        row = next((a[2] for a in accepted if a[0] == name and re.search(a[1], r["test"])), None)
        if row:
            known[name].append(f"{r['test']} ({row})")
        else:
            seen[name].append(json.dumps(r)[:400])
    for name, row in report.items():
        row["systest"] = {"checks": len(tests), "rows": len(seen[name]), **({"samples": seen[name][:5]} if seen[name] else {}),
                          **({"accepted": known[name]} if known[name] else {})}
red = sorted(n for n, r in report.items() if any(r.get(s, {}).get("rows") for s in ("systest", "exact", "prod")))
json.dump({"invariants": report, "red": red}, open("runs/p5/invariants-python.json", "w"), indent=1)
gate = [n for n in red if report[n]["severity"] == "gate"]
print(f"invariants-python: {len(report)} invariants, red: {red or 'none'}")
sys.exit(1 if gate else 0)
EOF
if [ ${#failed[@]} -gt 0 ]; then
	echo "invariants-python: FAILED: ${failed[*]}" >&2
	exit 1
fi
