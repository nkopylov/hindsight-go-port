#!/bin/sh
# MCP behaviour on the production freeze (plan phase 5, P5.0b).
#   mcp-prodfreeze.sh           rewrite testdata/mcp/unit-prodfreeze-fail.txt and testdata/mcp/kb-off/edge-cases/
#   mcp-prodfreeze.sh --check   rerun both and compare byte for byte with the committed files
# The unit run comes first: the edge-case diff reads its fail list.
set -eu
root=$(cd "$(dirname "$0")/../.." && pwd)
cd "$root"
py=.venv-ref/bin/python
"$py" -I tools/mcpcapture/unit_prodfreeze.py "$@"
"$py" -I tools/mcpcapture/edge_cases.py "$@"
