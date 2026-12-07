#!/bin/sh
# P0.24: one live production-mode run (prod.env, real clock, record against OpenRouter) of the synthetic
# corpus and of the private corpus, each followed by its recall queries. Refuses to start when the ledger
# total plus PRODMODE_RUN_USD (the cost of one run) would pass PRODMODE_STOP_USD (default 8.50).
#   prodmode-e2e.sh <k>
# Writes runs/p024/prodmode-run-<k>-{synthetic,private}/, records into recordings/prodmode/run-<k>/ and
# recordings/private/prodmode/run-<k>/. Ledger labels: hsrun/prodmode-run-<k>-{synthetic,private}.
# Needs OPENROUTER_API_KEY in the environment.
set -eu
root=$(cd "$(dirname "$0")/../.." && pwd)
cd "$root"
: "${OPENROUTER_API_KEY:?}"
k=${1:?usage: prodmode-e2e.sh <k>}
stop=${PRODMODE_STOP_USD:-8.50}
est=${PRODMODE_RUN_USD:-0.30}
hsrun=${HSRUN_BIN:-runs/p024/bin/hsrun}
ledger=${SPEND_LEDGER:-$HOME/.config/hindsight-go-port/spend.json}

total=$(python3 -I -c 'import json,sys
try: d=json.load(open(sys.argv[1]))
except FileNotFoundError: d={}
print("%.6f" % sum(r.get("usd",0) for r in d.get("runs",{}).values()))' "$ledger")
if python3 -I -c 'import sys; sys.exit(0 if float(sys.argv[1]) + float(sys.argv[2]) > float(sys.argv[3]) else 1)' "$total" "$est" "$stop"; then
	echo "prodmode-e2e: ledger \$$total + run \$$est > \$$stop: run $k not started (budget)"
	exit 3
fi
echo "prodmode-e2e: run $k, ledger \$$total + run \$$est <= \$$stop"

synthetic=$(printf "%s\n" corpus/synthetic/*.yaml | paste -sd, -)
common="--profile prod --mode record --upstream https://openrouter.ai/api/v1 --llm-reply-delay 0
	--budget-usd 10 --budget-ledger $ledger --quiesce-timeout ${PRODMODE_QUIESCE_TIMEOUT:-30m} --drop-pgdata"
mkdir -p runs/p024
# shellcheck disable=SC2086
"$hsrun" run $common --scenario "$synthetic" --queries corpus/queries/synthetic.yaml \
	--recordings "recordings/prodmode/run-$k" --out "runs/p024/prodmode-run-$k-synthetic" \
	>"runs/p024/prodmode-run-$k-synthetic.log" 2>&1 &
pub=$!
# shellcheck disable=SC2086
"$hsrun" run $common --scenario corpus/private/family/rebuild.yaml --queries corpus/private/queries.yaml \
	--recordings "recordings/private/prodmode/run-$k" --corpus family --out "runs/p024/prodmode-run-$k-private" \
	>"runs/p024/prodmode-run-$k-private.log" 2>&1 &
priv=$!
rc=0
wait "$pub" || rc=$?
echo "prodmode-e2e: run $k synthetic rc $rc (runs/p024/prodmode-run-$k-synthetic.log)"
rc=0
wait "$priv" || rc=$?
echo "prodmode-e2e: run $k private rc $rc (runs/p024/prodmode-run-$k-private.log)"
