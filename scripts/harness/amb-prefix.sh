#!/usr/bin/env bash
# The largest prefix of AMB LoCoMo10 conversations (AMB order) that fits the phase-0 budget (plan P0.26).
#
#   set -a; . ~/.config/hindsight-go-port/openrouter.env; set +a; \
#     scripts/harness/amb-prefix.sh --limit-usd 9.0 --retain-factor 0.65 --qa-factor 1.85 [--out runs/p026/locomo]
#
# Before each conversation: calibrated estimate = retain+embeddings x retain-factor + answer+judge x qa-factor
# (factors measured on the smoke run against baselines/python-1.3.0/amb-cost-estimate.json). The conversation
# runs only if ledger total + 1.25 x calibrated estimate <= --limit-usd; otherwise the prefix ends there.
# Each run stops itself at 2x its calibrated estimate (amb-run.sh --stop-usd). Finished conversations are kept.
set -euo pipefail

root=$(cd "$(dirname "$0")/../.." && pwd)
cd "$root"
limit='' rf='' qf='' out=runs/p026/locomo
while [ $# -gt 0 ]; do
	case "$1" in
	--limit-usd) limit=$2; shift 2 ;;
	--retain-factor) rf=$2; shift 2 ;;
	--qa-factor) qf=$2; shift 2 ;;
	--out) out=$2; shift 2 ;;
	*) echo "amb-prefix.sh: unknown argument $1" >&2; exit 2 ;;
	esac
done
[ -n "$limit" ] && [ -n "$rf" ] && [ -n "$qf" ] || { echo "usage: amb-prefix.sh --limit-usd X --retain-factor R --qa-factor Q" >&2; exit 2; }

plan() {
	python3 -I - "$1" "$rf" "$qf" "$limit" <<'EOF'
import json, os, sys
unit, rf, qf, limit = sys.argv[1], *map(float, sys.argv[2:])
est = json.load(open("baselines/python-1.3.0/amb-cost-estimate.json"))
u = next(x for x in est["splits"]["locomo-locomo10"]["units"] if x["unit"] == unit)["usd"]
cal = (u["retain"] + u["embeddings"]) * rf + (u["answer"] + u["judge"]) * qf
led = json.load(open(os.path.expanduser("~/.config/hindsight-go-port/spend.json")))["total_usd"]
print(f"{cal:.4f} {led:.4f} {'run' if led + 1.25 * cal <= limit else 'stop'}")
EOF
}

units=$(python3 -I -c 'import json; print(" ".join(u["unit"] for u in json.load(open("baselines/python-1.3.0/amb-cost-estimate.json"))["splits"]["locomo-locomo10"]["units_in_amb_order"]))')
for unit in $units; do
	if [ -f "$out/$unit/amb/locomo/$unit/rag/locomo10.json" ]; then
		echo "amb-prefix: $unit done before, kept"
		continue
	fi
	read -r cal led verdict <<<"$(plan "$unit")"
	echo "amb-prefix: $unit calibrated \$$cal, ledger \$$led, limit \$$limit -> $verdict"
	[ "$verdict" = run ] || break
	stop=$(python3 -I -c 'import sys; print(round(2 * float(sys.argv[1]), 4))' "$cal")
	scripts/harness/amb-run.sh --dataset locomo --split locomo10 --session "$unit" --out "$out/$unit" \
		--stop-usd "$stop" -- --unit "$unit" || { echo "amb-prefix: $unit failed, stopping" >&2; exit 1; }
done
echo "amb-prefix: done"
