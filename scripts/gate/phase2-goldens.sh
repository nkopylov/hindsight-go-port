#!/usr/bin/env bash
# G2.1 goldens (plan phase 2 §5): the phase-0 generators leave the committed prompt and schema goldens unchanged,
# and the Go goldens and manifest locks of the retain packages pass. The Anthropic and Gemini goldens are checked by
# scripts/gate/anthropic.sh and scripts/gate/gemini.sh (part checks).
#
#   scripts/gate/phase2-goldens.sh
#
# Output in out/phase2-goldens/: <check>.log and summary.json. Exit 0 only when every check passes.
set -uo pipefail

root=$(cd "$(dirname "$0")/../.." && pwd)
cd "$root" || exit 1

py=.venv-ref/bin/python
out=out/phase2-goldens
/bin/rm -rf "$out"
mkdir -p "$out"
: >"$out/results.jsonl"

# check <name> <command...>
check() {
	local name=$1 st=pass
	shift
	"$@" >"$out/$name.log" 2>&1 || st=fail
	jq -n -c --arg n "$name" --arg st "$st" --arg l "$out/$name.log" '{check: $n, status: $st, log: $l}' >>"$out/results.jsonl"
	printf 'phase2-goldens: %-14s %s  %s\n' "$name" "$st" "$(tail -1 "$out/$name.log")"
}

check prompts "$py" -I tools/prompts/render_goldens.py --check
check schemas "$py" -I tools/schemas/dump_schemas.py --check
check go scripts/harness/heavy.sh -- go test -count=1 -p 3 -run 'Golden|ManifestLock' ./internal/prompts/... ./internal/llm/... \
	./internal/embeddings/... ./internal/retain/... ./internal/queue/... ./internal/operations/...

jq -s --arg head "$(git rev-parse HEAD)" '{gate: "phase2-goldens", head: $head, checks: length,
	failed: [.[] | select(.status != "pass") | .check], results: .}' "$out/results.jsonl" >"$out/summary.json"
[ "$(jq '.failed | length' "$out/summary.json")" -eq 0 ]
