#!/bin/sh
# P0.19b: records scenarios one by one against OpenRouter on the PATCHED shared .venv-ref (D5, applied.lock) into
# recordings/<corpus>/, and stops before the next scenario once the whole ledger total passes FINAL_STOP_USD
# (default 7). Ledger run label: hsrun/final-<S>.
#   final-record.sh S10 S11 ...
#   FINAL_CORPUS=private/family final-record.sh corpus/private/family/rebuild.yaml
# Needs OPENROUTER_API_KEY in the environment.
set -eu
root=$(cd "$(dirname "$0")/../.." && pwd)
cd "$root"
: "${OPENROUTER_API_KEY:?}"
stop=${FINAL_STOP_USD:-7}
hsrun=${HSRUN_BIN:-runs/p019b/bin/hsrun}
ledger=${SPEND_LEDGER:-$HOME/.config/hindsight-go-port/spend.json}
corpus=${FINAL_CORPUS:+--corpus $FINAL_CORPUS}

ledger_total() {
	python3 -I -c 'import json,sys
try: d=json.load(open(sys.argv[1]))
except FileNotFoundError: d={}
print("%.6f" % sum(r.get("usd",0) for r in d.get("runs",{}).values()))' "$ledger"
}

for s in "$@"; do
	t=$(ledger_total)
	if python3 -I -c 'import sys; sys.exit(0 if float(sys.argv[1]) > float(sys.argv[2]) else 1)' "$t" "$stop"; then
		echo "final-record: ledger total \$$t > \$$stop, not recording $s and later scenarios"
		exit 3
	fi
	name=$(basename "$s" .yaml)
	echo "final-record: $name (ledger total so far \$$t)"
	# shellcheck disable=SC2086
	"$hsrun" run --profile exact --mode record --upstream https://openrouter.ai/api/v1 \
		--recordings recordings $corpus --budget-usd 10 --budget-ledger "$ledger" \
		--quiesce-timeout "${FINAL_QUIESCE_TIMEOUT:-60m}" \
		--scenario "$s" --out "runs/p019b/rec/final-$name" || echo "final-record: $name FAILED (rc $?)"
done
echo "final-record: done, ledger total \$$(ledger_total)"
