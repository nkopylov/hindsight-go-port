#!/usr/bin/env bash
# P5.20 check: corpus/pages/PG1-page-sql.yaml on Python and on Go (profile exact-queue, hsfakellm, every
# statement logged), then hsrun compare: answers, dumps and the per-step SQL multisets. The only difference
# allowed is the model read of the refresh submit on create-page (P5-DV-18).
set -euo pipefail
root=$(cd "$(dirname "$0")/../.." && pwd)
cd "$root"
out=${P5_PAGES_SQL_OUT:-runs/p5/pages-sql}
bin=$(scripts/harness/build.sh)
/bin/rm -rf "$out"
mkdir -p "$out"
for server in python go; do
  "$bin/hsrun" run --server "$server" --go-bin "$bin/hindsight-api" --profile exact-queue \
    --scenario corpus/pages/PG1-page-sql.yaml --out "$out/$server" --drop-pgdata
done
"$bin/hsrun" compare "$out/python/PG1-page-sql" "$out/go/PG1-page-sql" > "$out/compare.txt" 2>&1 || true
cat "$out/compare.txt"
"$root/.venv-ref/bin/python" -I - "$out/compare.txt" <<'PY'
import re, sys
text = open(sys.argv[1]).read()
if not re.search(r"^identical: (true|false), misses: 0, runs: 2, pairs: 1$", text, re.M):
    sys.exit("pages-sql: no complete comparison")
submit = re.compile(
    r"^    (2 vs 1: SELECT MAX\(updated_at\) FROM <schema>\.memory_units WHERE bank_id = \$1"
    r"|2 vs 1: SELECT id, bank_id, name, source_query, content, .* FROM <schema>\.mental_models mm WHERE bank_id = \$1 AND id = \$2"
    r"|0 vs 1: SELECT name FROM <schema>\.mental_models WHERE bank_id = \$1 AND id = \$2)$")
step, bad = "", []
for line in text.splitlines():
    if line.startswith("  ["):
        step = line.strip()
        if not re.fullmatch(r"\[sql\] \d+-page[12]", step):
            bad.append(line)
    elif line.startswith("    ") and not (re.fullmatch(r"\[sql\] \d+-page[12]", step) and submit.match(line)):
        bad.append(line)
if bad:
    sys.exit("pages-sql: unexpected differences:\n" + "\n".join(bad))
print("pages-sql: green (only the P5-DV-18 reads differ)")
PY
