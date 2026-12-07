#!/usr/bin/env bash
# C17 (plan P0.16): the Python client's live tests (v1.3.0 test_main_operations.py) against the reference
# on exact-mock. Builds runs/cache/c17-venv: CPython 3.12.3, the client exported from the tag
# (.ref-v1.3.0, scripts/harness/setup-systest.sh) and pytest pinned as in the v1.3.0 uv.lock.
# Result: runs/checks/C17/result.json.
set -euo pipefail
cd "$(dirname "$0")/../.."

venv=runs/cache/c17-venv
client=.ref-v1.3.0/hindsight-clients/python
[ -f "$client/tests/test_main_operations.py" ] || { echo "missing $client: run scripts/harness/setup-systest.sh" >&2; exit 1; }
if [ ! -x "$venv/bin/python" ]; then
	uv venv --no-config --managed-python --python 3.12.3 --clear "$venv"
fi
uv pip install --no-config --quiet --python "$venv" --default-index https://pypi.org/simple \
	"./$client" pytest==9.0.3 pytest-asyncio==1.3.0 pytest-timeout==2.4.0
exec go run ./cmd/hscheck c17
