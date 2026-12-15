#!/usr/bin/env bash
# Python vs Go on POST /v1/default/banks/{bank_id}/health/llm with HINDSIGHT_API_ENABLE_BANK_LLM_HEALTH=true (P1.22b).
# Each case runs testdata/http/health-llm.jsonl through httpdiff (latency_ms ignored) on an hsrun pair whose LLM is
# MockLLM, provider none, or an openai-compatible, Anthropic or Gemini client of a local hsfakellm (connected, 401/403,
# 400, hanging past the 10 s probe bound), a separate consolidation LLM, or an API-key tenant, then compares the
# llm_requests rows of both databases. Keyless, no paid call.
#   scripts/gate/health-llm.sh [--only CASE,CASE] [--out DIR]     DIR default runs/gate-health-llm
set -uo pipefail
root=$(cd "$(dirname "$0")/../.." && pwd)
cd "$root" || exit 1

if [ "${1:-}" = --inner ]; then
  out=$2
  # the startup probe's row is left out: Python writes it or not depending on startup timing (H-30)
  sleep 2
  for side in A B; do
    url=HSRUN_${side}_DATABASE_URL
    psql -X -At "${!url}" -c "SELECT id FROM llm_requests" >"$out/before-$side.txt" || exit 1
  done
  "$HL_BIN/httpdiff" -corpus testdata/http/health-llm.jsonl -out "$out/httpdiff" || exit 1
  sleep 2
  for side in A B; do
    url=HSRUN_${side}_DATABASE_URL
    psql -X -At "${!url}" -c "SELECT id, concat_ws('|', coalesce(bank_id,'-'), coalesce(operation,'-'), scope, provider, model,
        status, coalesce(error,''), coalesce(input::text,''), coalesce(input_tokens,-1), coalesce(output_tokens,-1))
      FROM llm_requests" | grep -v -F -f <(sed 's/$/|/' "$out/before-$side.txt") | cut -d'|' -f2- | sort >"$out/rows-$side.txt"
  done
  diff "$out/rows-A.txt" "$out/rows-B.txt" >"$out/rows.diff" || { echo "llm_requests rows differ ($out/rows.diff)"; exit 1; }
  echo "llm_requests rows equal: $(wc -l <"$out/rows-A.txt" | tr -d ' ')"
  exit 0
fi

only=
out=runs/gate-health-llm
while [ $# -gt 0 ]; do
  case "$1" in
  --only) only=$2; shift ;;
  --out) out=$2; shift ;;
  *) echo "health-llm.sh: unknown argument $1" >&2; exit 2 ;;
  esac
  shift
done
picked() { [ -z "$only" ] || [[ ",$only," == *",$1,"* ]]; }

/bin/rm -rf "$out"
mkdir -p "$out"
out=$(cd "$out" && pwd)
: >"$out/results.jsonl"
if ! HL_BIN=$(scripts/harness/build.sh 2>"$out/build.log"); then
  echo "health-llm.sh: go build failed (log $out/build.log)" >&2
  exit 1
fi
export HL_BIN

pids=()
cleanup() { [ ${#pids[@]} -eq 0 ] || kill "${pids[@]}" 2>/dev/null; }
trap cleanup EXIT

# fake <name> <fault>: starts hsfakellm and sets FAKE_<name> to its root URL
fake() {
  local log=$out/fake-$1.log
  "$HL_BIN/hsfakellm" -port 0 -fault "$2" -max-hang 60s >"$log" 2>&1 &
  pids+=($!)
  local url=
  for _ in $(seq 100); do
    url=$(sed -n 's|^hsfakellm listening on \(http://[^/]*\)/v1$|\1|p' "$log")
    [ -n "$url" ] && break
    sleep 0.1
  done
  [ -n "$url" ] || { echo "health-llm.sh: hsfakellm $1 did not start" >&2; exit 1; }
  printf -v "FAKE_$1" '%s' "$url"
}
fake ok ''
fake auth401 http401:always
fake auth403 http403:always
fake bad400 http400:always
fake hang timeout

openai() { echo "--set HINDSIGHT_API_LLM_PROVIDER=openai --set HINDSIGHT_API_LLM_MODEL=fake-model --set HINDSIGHT_API_LLM_API_KEY=dummy --set HINDSIGHT_API_LLM_BASE_URL=$1/v1"; }
anthropic() { echo "--set HINDSIGHT_API_LLM_PROVIDER=anthropic --set HINDSIGHT_API_LLM_MODEL=claude-haiku-5-5 --set HINDSIGHT_API_LLM_API_KEY=dummy --set HINDSIGHT_API_LLM_BASE_URL=$1"; }
gemini() { echo "--set HINDSIGHT_API_LLM_PROVIDER=gemini --set HINDSIGHT_API_LLM_MODEL=gemini-2.5-flash --set HINDSIGHT_API_LLM_API_KEY=dummy --set HINDSIGHT_API_LLM_PROMPT_CACHE_ENABLED=false --set GOOGLE_GEMINI_BASE_URL=$1"; }

# shellcheck disable=SC2154 # FAKE_* are set by fake through printf -v
cases=(
  "mock|"
  "none|--set HINDSIGHT_API_LLM_PROVIDER=none"
  "openai-ok|$(openai "$FAKE_ok")"
  "openai-401|$(openai "$FAKE_auth401")"
  "openai-400|$(openai "$FAKE_bad400")"
  "openai-timeout|$(openai "$FAKE_hang")"
  "anthropic-ok|$(anthropic "$FAKE_ok")"
  "anthropic-401|$(anthropic "$FAKE_auth401")"
  "anthropic-400|$(anthropic "$FAKE_bad400")"
  "gemini-ok|$(gemini "$FAKE_ok")"
  "gemini-403|$(gemini "$FAKE_auth403")"
  "gemini-400|$(gemini "$FAKE_bad400")"
  "split|$(openai "$FAKE_ok") --set HINDSIGHT_API_CONSOLIDATION_LLM_BASE_URL=$FAKE_auth401/v1"
  "apikey|--set HINDSIGHT_API_TENANT_EXTENSION=hindsight_api.extensions.builtin.tenant:ApiKeyTenantExtension --set HINDSIGHT_API_TENANT_API_KEY=hs-test-key"
)

fails=0
for c in "${cases[@]}"; do
  name=${c%%|*}
  sets=${c#*|}
  picked "$name" || continue
  d=$out/$name
  mkdir -p "$d"
  # shellcheck disable=SC2086
  if scripts/harness/heavy.sh -- "$HL_BIN/hsrun" pair --profile p1-ref --go-bin "$HL_BIN/hindsight-api" --out "$d/pair" \
    --set HINDSIGHT_API_ENABLE_BANK_LLM_HEALTH=true $sets -- "$root/scripts/gate/health-llm.sh" --inner "$d" >"$d/run.log" 2>&1; then
    status=pass
  else
    status=fail
    fails=$((fails + 1))
  fi
  detail=$(grep -h -E '^httpdiff:|llm_requests rows' "$d/run.log" | tr '\n' ' ')
  jq -cn --arg n "$name" --arg s "$status" --arg d "$detail" '{name: $n, status: $s, detail: $d}' >>"$out/results.jsonl"
  printf 'health-llm: %-16s %s  %s\n' "$name" "$status" "$detail"
done
jq -s '{gate: "health-llm", pass: (map(select(.status == "fail")) | length == 0), cases: .}' "$out/results.jsonl" >"$out/summary.json"
[ "$fails" -eq 0 ]
