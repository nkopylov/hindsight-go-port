#!/usr/bin/env bash
# Builds .venv-client (plan P0.14): hindsight-client==1.3.0 from PyPI, the client Hermes 1.2.4 runs on
# familyclaw (17 §2), for tools/sdkcapture. Idempotent; --clean recreates the venv.
set -euo pipefail

root=$(cd "$(dirname "$0")/../.." && pwd)
cd "$root"

PY_VERSION=3.12.3
CLIENT_VERSION=1.3.0
venv=.venv-client
py=$venv/bin/python

if [ "${1:-}" = --clean ] || [ ! -x "$py" ]; then
	uv python install "$PY_VERSION"
	uv venv --no-config --managed-python --python "$PY_VERSION" --clear "$venv"
fi
uv pip install --no-config --python "$venv" --default-index https://pypi.org/simple "hindsight-client==$CLIENT_VERSION"
"$py" -I -c 'from importlib.metadata import version; v = version("hindsight-client"); assert v == "'"$CLIENT_VERSION"'", v; print("hindsight-client", v)'
