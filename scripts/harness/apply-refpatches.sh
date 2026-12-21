#!/bin/sh
# Applies harness/refpatch/NN-*.patch to the installed hindsight_api in .venv-ref (D5, plan P0.21);
# reference/ is never touched. Changed files are first restored from the reference tag (checked against
# harness/ref/hindsight_api.sha256), then every patch is applied strictly (no fuzz, no offset).
#   apply-refpatches.sh                 apply all; the result must equal harness/refpatch/applied.lock
#   apply-refpatches.sh --update-lock   apply all and rewrite applied.lock
#   apply-refpatches.sh --without NN    apply all but NN (measurement only; doctor.sh is red until reapplied)
#   apply-refpatches.sh --revert        pristine reference files
set -eu
root=$(cd "$(dirname "$0")/../.." && pwd)
py="$root/.venv-ref/bin/python"
if [ "${1:-}" = --revert ]; then
	exec "$py" -I "$root/scripts/harness/refenv.py" refpatch revert
fi
exec "$py" -I "$root/scripts/harness/refenv.py" refpatch apply "$@"
