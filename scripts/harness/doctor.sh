#!/bin/sh
# Prints the reference environment as JSON (plan P0.2, gate G0.3); exit 1 if it differs from
# harness/ref/doctor.expected.json. Toolchains for later phases are reported, not gated.
set -eu
root=$(cd "$(dirname "$0")/../.." && pwd)
exec "$root/.venv-ref/bin/python" -I "$root/scripts/harness/refenv.py" doctor "$@"
