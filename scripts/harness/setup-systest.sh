#!/usr/bin/env bash
# Prepares harness/systest (plan P0.18): exports the v1.3.0 Python client to .ref-v1.3.0, checks that the
# copy differs from `git archive v1.3.0 hindsight-system-tests` only in the files the harness owns, and
# syncs the suite's own venv (harness/systest/.venv) from its lock.
set -euo pipefail

root=$(cd "$(dirname "$0")/../.." && pwd)
cd "$root"

TAG=v1.3.0
scratch=runs/setup-systest
rm -rf "$scratch" && mkdir -p "$scratch/tag"
log() { printf '==> %s\n' "$*" >&2; }

log "client and bank-llm-routing extension from $TAG"
rm -rf .ref-v1.3.0/hindsight-clients/python .ref-v1.3.0/hindsight-extensions/bank-llm-routing
mkdir -p .ref-v1.3.0
git -C reference archive "$TAG" hindsight-clients/python hindsight-extensions/bank-llm-routing | tar -x -C .ref-v1.3.0

log "harness/systest vs $TAG"
git -C reference archive "$TAG" hindsight-system-tests | tar -x -C "$scratch/tag"
# Files the harness changed (shim, request log hook, client and extension paths, plugin) or added (G4.7 lists).
expected="Files $scratch/tag/hindsight-system-tests/hindsight_system_tests/server.py and harness/systest/hindsight_system_tests/server.py differ
Files $scratch/tag/hindsight-system-tests/hindsight_system_tests/stub_server.py and harness/systest/hindsight_system_tests/stub_server.py differ
Files $scratch/tag/hindsight-system-tests/pyproject.toml and harness/systest/pyproject.toml differ
Files $scratch/tag/hindsight-system-tests/tests/conftest.py and harness/systest/tests/conftest.py differ
Files $scratch/tag/hindsight-system-tests/uv.lock and harness/systest/uv.lock differ
Only in harness/systest/hindsight_system_tests: harness.py
Only in harness/systest: HARNESS.md
Only in harness/systest: env-phase4.patch
Only in harness/systest: p5-invariants.txt
Only in harness/systest: p5-pages-skip.tsv
Only in harness/systest: p5-pages.txt
Only in harness/systest: p5-rerank.txt
Only in harness/systest: phase4-full.txt
Only in harness/systest: phase4-prod.txt
Only in harness/systest: phase4-racy.tsv
Only in harness/systest: phase4-skip.tsv
Only in harness/systest: scope.lock
Only in harness/systest: scope.yaml"
actual=$(diff -rq -x .venv -x __pycache__ -x .pytest_cache "$scratch/tag/hindsight-system-tests" harness/systest | sort || true)
if [ "$actual" != "$(printf '%s\n' "$expected" | sort)" ]; then
	printf 'unexpected differences from %s:\n%s\n' "$TAG" "$actual" >&2
	exit 1
fi
diff -ru -x .venv -x __pycache__ -x .pytest_cache "$scratch/tag/hindsight-system-tests" harness/systest > "$scratch/harness.diff" || true
log "copy = $TAG + harness changes ($(grep -c '^[-+][^-+]' "$scratch/harness.diff") changed lines, $scratch/harness.diff)"

log "suite venv"
(cd harness/systest && uv sync --frozen --no-config)
log "done; run scripts/harness/run-systest.sh"
