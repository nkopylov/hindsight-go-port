#!/bin/sh
# P0.19a: records public scenarios one by one against OpenRouter on the UNPATCHED reference
# (no D5 patches) into recordings/pilot/, and stops before the next scenario once the pilot's
# ledger total (runs hsrun/pilot-*) passes PILOT_STOP_USD (default 4).
#   pilot-record.sh S10 S11 ...
# Needs HSRUN_REF_PY (unpatched venv copy) and OPENROUTER_API_KEY in the environment.
set -eu
root=$(cd "$(dirname "$0")/../.." && pwd)
cd "$root"
: "${HSRUN_REF_PY:?unpatched reference python (runs/pilot/venv-ref/bin/python)}"
: "${OPENROUTER_API_KEY:?}"
stop=${PILOT_STOP_USD:-4}
hsrun=${HSRUN_BIN:-runs/pilot/bin/hsrun}
ledger=${SPEND_LEDGER:-$HOME/.config/hindsight-go-port/spend.json}

pilot_total() {
	python3 -I -c 'import json,sys
try: d=json.load(open(sys.argv[1]))
except FileNotFoundError: d={}
print("%.6f" % sum(r.get("usd",0) for k,r in d.get("runs",{}).items() if k.startswith("hsrun/pilot-")))' "$ledger"
}

for s in "$@"; do
	t=$(pilot_total)
	if python3 -I -c 'import sys; sys.exit(0 if float(sys.argv[1]) > float(sys.argv[2]) else 1)' "$t" "$stop"; then
		echo "pilot-record: pilot total \$$t > \$$stop, not recording $s and later scenarios"
		exit 3
	fi
	echo "pilot-record: $s (pilot total so far \$$t)"
	"$hsrun" run --profile exact --mode record --upstream https://openrouter.ai/api/v1 \
		--recordings recordings/pilot --budget-usd 10 --budget-ledger "$ledger" \
		--quiesce-timeout "${PILOT_QUIESCE_TIMEOUT:-10m}" \
		--scenario "$s" --out "runs/pilot/rec/pilot-$s" || echo "pilot-record: $s FAILED (rc $?)"
done
echo "pilot-record: done, pilot total \$$(pilot_total)"
