#!/usr/bin/env bash
# Plan P5 §4.0: every delta correction turn recorded in testdata/cassettes/** (requests and stub
# logs) and in the system-test request log must quote only failures internal/doc produces.
#   scripts/p5/correction-classes.sh            exit 0 when every quoted failure is covered
set -euo pipefail
root=$(cd "$(dirname "$0")/../.." && pwd)
cd "$root"
systest=baselines/python-1.3.0/systest-requests.jsonl.zst
tmp=$(mktemp -d)
trap '/bin/rm -rf "$tmp"' EXIT

python3 -I - "$tmp/texts.jsonl" testdata/cassettes "$systest" <<'EOF'
import io, json, os, subprocess, sys

out_path, cassettes, systest = sys.argv[1:4]
openings = ("That reply could not be used", "Some operations in that reply")
found, seen = [], set()

def walk(v):
    if isinstance(v, str):
        if v.startswith(openings) and v not in seen:
            seen.add(v)
            found.append(v)
    elif isinstance(v, list):
        for x in v:
            walk(x)
    elif isinstance(v, dict):
        for x in v.values():
            walk(x)

def lines_or_doc(text):
    try:
        walk(json.loads(text))
        return
    except ValueError:
        pass
    for line in text.splitlines():
        line = line.strip()
        if line:
            try:
                walk(json.loads(line))
            except ValueError:
                pass

files = 0
for dirpath, _, names in os.walk(cassettes):
    for n in sorted(names):
        if n.endswith((".json", ".jsonl")):
            files += 1
            with open(os.path.join(dirpath, n), encoding="utf-8") as f:
                lines_or_doc(f.read())
if os.path.exists(systest):
    files += 1
    lines_or_doc(subprocess.run(["zstd", "-dc", systest], check=True, capture_output=True).stdout.decode("utf-8"))
with open(out_path, "w", encoding="utf-8") as f:
    for s in found:
        f.write(json.dumps(s, ensure_ascii=False) + "\n")
print(f"correction-classes: {len(found)} correction turns in {files} files", file=sys.stderr)
EOF

HS_CORRECTION_TEXTS="$tmp/texts.jsonl" go test -count=1 -v ./internal/doc -run '^TestCorrectionClasses$'
