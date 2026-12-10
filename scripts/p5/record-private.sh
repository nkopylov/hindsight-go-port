#!/usr/bin/env bash
# Private natural cassette N04 (plan P5.15m, MAC-ONLY): corpus/private/family/N04-family-reflect-ru-de.yaml is
# written from a familyclaw archive (harness/familyclaw/reflect_scenario.py: bank family rebuilt from its prod retain
# operations, then reflect ru and de); Python records it against the real model through OpenRouter into
# recordings/private/family/p5/ (exact profile), spending at most --max-usd on the shared ledger; then two strict
# Python replays must be identical with 0 misses. Prints counts only: archive, scenario and cassette are private.
#   scripts/p5/record-private.sh --fetch | --dump FILE  [--max-usd 0.30] [--keep]
#     --fetch  take a fresh read-only copy (scripts/gate/familyclaw-copy.sh --fetch) and delete it at the end
# The key is read from $OPENROUTER_ENV (default ~/.config/hindsight-go-port/openrouter.env) into the recording only.
set -uo pipefail
root=$(cd "$(dirname "$0")/../.." && pwd)
cd "$root" || exit 1

dump='' fetch=0 keep=0 max_usd=0.30
while [ $# -gt 0 ]; do
  case "$1" in
  --fetch) fetch=1 ;;
  --dump) dump=$2; shift ;;
  --max-usd) max_usd=$2; shift ;;
  --keep) keep=1 ;;
  *) echo "record-private: unknown argument $1" >&2; exit 2 ;;
  esac
  shift
done

scen=N04-family-reflect-ru-de
scenfile=corpus/private/family/$scen.yaml
cassette=recordings/private/family/p5/$scen
ledger=${SPEND_LEDGER:-$HOME/.config/hindsight-go-port/spend.json}
keyfile=${OPENROUTER_ENV:-$HOME/.config/hindsight-go-port/openrouter.env}
py=$root/.venv-ref/bin/python
out=$root/runs/p5/record-private
bin=$out/bin
fetched=''

cleanup() {
  [ -z "$fetched" ] || /bin/rm -rf "$(dirname "$fetched")"
  [ "$keep" -eq 1 ] || /bin/rm -rf "$out"
}
trap cleanup EXIT

/bin/rm -rf "$out"
mkdir -p "$bin"
go build -o "$bin/" ./cmd/hsrun >"$out/build.log" 2>&1 || { echo "record-private: go build failed (log $out/build.log)" >&2; exit 1; }
hsrun=$bin/hsrun

if [ "$fetch" -eq 1 ]; then
  # outside the corpus/private/familyclaw-*.dump glob other gates pick their default archive from
  fetched=$root/corpus/private/p515m/familyclaw-$(date -u +%F).dump
  mkdir -p "$(dirname "$fetched")"
  FC_FETCH_DUMP=$fetched scripts/gate/familyclaw-copy.sh --fetch --dump "$fetched" >"$out/fetch.log" 2>&1
  grep -q '^familyclaw-copy: fetched' "$out/fetch.log" || { echo "record-private: fetch failed (log $out/fetch.log)" >&2; exit 1; }
  grep -E '^familyclaw-copy: (fetched|rows|exit)|^FAIL' "$out/fetch.log" | sed "s|$root/||g"
  # G1.4 keeps its private run directory when it fails
  /bin/rm -rf "$root/runs/fc-copy"
  dump=$fetched
fi
[ -f "$dump" ] || { echo "record-private: no archive (use --fetch or --dump)" >&2; exit 2; }

"$py" -I harness/familyclaw/reflect_scenario.py --dump "$dump" --out "$scenfile" || exit 1

usd0=$(jq -r .total_usd "$ledger")
cap=$(jq -rn --argjson t "$usd0" --argjson m "$max_usd" '[$t + $m, 13.50] | min')
/bin/rm -rf "$cassette"
# shellcheck disable=SC1090
(set -a && . "$keyfile" && set +a && exec "$hsrun" run --server python --profile exact --mode record \
  --upstream https://openrouter.ai/api/v1 --recordings recordings --budget-usd "$cap" --budget-ledger "$ledger" \
  --quiesce-timeout 60m --drop-pgdata --scenario "$scenfile" --out "$out/rec") >"$out/rec.log" 2>&1
rc=$?
usd1=$(jq -r .total_usd "$ledger")
echo "record-private: recorded rc=$rc, ledger +\$$(jq -rn --argjson a "$usd0" --argjson b "$usd1" '$b - $a') (cap \$$cap)"
[ $rc = 0 ] || { echo "record-private: recording failed (log $out/rec.log)" >&2; exit 1; }
jq -s -r 'map(select(.source == "upstream")) as $u
  | "record-private: upstream \($u | map(select(.endpoint == "chat")) | length) chat, \($u | map(select(.endpoint == "embeddings")) | length) embeddings, $\($u | map(.usage.cost // 0) | add // 0)"' \
  "$cassette/session.jsonl"

if "$hsrun" repeat --server python --runs 2 --profile exact --mode replay --recordings recordings --drop-pgdata \
  --scenario "$scenfile" --out "$out/verify" >"$out/verify.log" 2>&1; then
  echo "record-private: $scen recorded, two strict Python replays identical"
else
  echo "record-private: Python replays differ or miss (log $out/verify.log)" >&2
  exit 1
fi
