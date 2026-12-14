#!/usr/bin/env bash
# Gate of the Anthropic provider (P2.13). Keyless: Python records through /v1/messages of hsfakellm (retain,
# consolidation, faults) or of hsfakellm -relay before the scripted stub (reflect, mental models), Go replays.
#   checks    the goldens equal a fresh Python run; unit tests; HS_ORACLE_CASES (2000) random upstreams vs Python
#   fake      FAKE scenarios with the schema in the prompt, STRICT ones with output_config
#   scripted  SCRIPTED rulebook scenarios of corpus/p5
# A scenario is green when its Python replay (control) and its Go replay have no miss and equal the recording run:
# requests, answers and dumps, but for the feature flags of GET /version that the port keeps off (DV-04, in S30).
#   scripts/gate/anthropic.sh [--only checks,fake,scripted] [--scenarios ID,ID] [--out DIR]     DIR default runs/gate-anthropic
set -uo pipefail
root=$(cd "$(dirname "$0")/../.." && pwd)
cd "$root" || exit 1

FAKE=(S12 S13 S17 S19 S21j S30 RF01 RF02 RF03 RF04 RF05 RF06 RF07 RF08 RF09 RF10)
STRICT=(S12 S17 RF01 RF02)
# R15 scripts a 400 that the OpenAI client retries; AnthropicLLM does not, so Python fails the reflect there.
SCRIPTED=(R01 R02 R03 R04 R05 R06 R07 R08 R09 R10 R11 R12 R13 R14 R16 R17 R18 R19 R20 R21
  M01 M02 M03 M04 M05 M06 M07 M08 M09 M10 M11 M12 M14 M15 M16)

only=checks,fake,scripted
ids=
out=runs/gate-anthropic
while [ $# -gt 0 ]; do
  case "$1" in
  --only) only=$2; shift ;;
  --scenarios) ids=$2; shift ;;
  --out) out=$2; shift ;;
  *) echo "anthropic.sh: unknown argument $1" >&2; exit 2 ;;
  esac
  shift
done
want() { [[ ",$only," == *",$1,"* ]]; }
picked() { [ -z "$ids" ] || [[ ",$ids," == *",$1,"* ]]; }

heavy=scripts/harness/heavy.sh
/bin/rm -rf "$out"
mkdir -p "$out"
: >"$out/results.jsonl"

# result <group> <name> <pass|fail> <detail>
result() {
  jq -cn --arg g "$1" --arg n "$2" --arg s "$3" --arg d "$4" '{group: $g, name: $n, status: $s, detail: $d}' >>"$out/results.jsonl"
  printf 'anthropic: %-8s %-24s %s  %s\n' "$@"
}

if ! bin=$(scripts/harness/build.sh 2>"$out/build.log"); then
  echo "anthropic.sh: go build failed (log $out/build.log)" >&2
  exit 1
fi

# check <name> <command...>
check() {
  local name=$1
  shift
  if "$@" >"$out/$name.log" 2>&1; then result checks "$name" pass "$(tail -1 "$out/$name.log")"; else result checks "$name" fail "log $out/$name.log"; fi
}

# only_dv04 <compare.json>: the runs differ in nothing but the forced-off feature flags
only_dv04() {
  jq -e '(.misses // 0) == 0 and (.errors // [] | length) == 0 and (.pairs[0].diffs | length) > 0 and
    ([.pairs[0].diffs[] | . as $d | $d.lines[] | select(($d.what == "response" and ($d.step | test("probe-v1-version$")) and
      test("^\\$\\.features\\.(document_export_api|document_import_api|file_upload_api|knowledge_banks): A true, B false$")) | not)] | length) == 0' \
    "$1" >/dev/null
}

# replayed <group> <profile> <scenario> <recording run> <fixture root>
replayed() {
  local group=$1 profile=$2 scen=$3 rec=$4 fx=$5 d=$out/$1/$3 server
  for server in python go; do
    if ! "$heavy" -- "$bin/hsrun" run --server $server --go-bin "$bin/hindsight-api" --profile "$profile" --mode replay \
      --recordings "$fx" --scenario "$scen" --out "$d/$server" --drop-pgdata >"$d/$server.log" 2>&1; then
      result "$group" "$scen" fail "$server replay (log $d/$server.log)"
      return
    fi
    if ! "$bin/hsrun" compare --out "$d/compare-$server.json" "$rec/$scen" "$d/$server/$scen" >"$d/compare-$server.log" 2>&1 &&
      ! { [ $server = go ] && only_dv04 "$d/compare-$server.json"; }; then
      result "$group" "$scen" fail "$server differs from the recording run (log $d/compare-$server.log)"
      return
    fi
  done
  result "$group" "$scen" pass "$(jq -s '[.[] | select(.provider == "anthropic")] | length' "$d/go/$scen/final-dump/llm_requests.jsonl") Anthropic calls"
  /bin/rm -rf "$d/python" "$d/go" "$rec"
}

if want checks; then
  py=.venv-ref/bin/python
  check error-classes "$py" -I tools/goldens/anthropic_errors.py --check
  check tool-turn-goldens "$py" -I tools/goldens/anthropic_tools.py --check
  check request-goldens "$py" -I tools/schemas/dump_schemas.py --check --only requests
  check unit go test -count=1 ./internal/llm/anthropic ./internal/llm ./internal/harness/fakellm ./internal/harness/replay
  check oracle "$heavy" -- go test -count=1 -tags oracle ./internal/llm/anthropic -run TestOracle -args -oracle.n="${HS_ORACLE_CASES:-2000}"
fi

# fake <group> <profile> <id>...
fake() {
  local group=$1 profile=$2 id scen d
  shift 2
  for id in "$@"; do
    picked "$id" || continue
    scen=$(basename "$(ls corpus/{synthetic,retain-faults}/"$id"-*.yaml 2>/dev/null)" .yaml)
    d=$out/$group/$scen
    mkdir -p "$d"
    if ! "$heavy" -- "$bin/hsrun" run --server python --profile "$profile" --scenario "$scen" --out "$d/record" \
      --recordings "$d/fixtures" --drop-pgdata >"$d/record.log" 2>&1; then
      result "$group" "$scen" fail "Python recording (log $d/record.log)"
      continue
    fi
    replayed "$group" "$profile" "$scen" "$d/record" "$d/fixtures"
  done
}
if want fake; then
  fake soft exact-anthropic "${FAKE[@]}"
  fake strict exact-anthropic-strict "${STRICT[@]}"
fi

if want scripted; then
  for id in "${SCRIPTED[@]}"; do
    picked "$id" || continue
    scen=$(basename "$(ls corpus/p5/"$id"-*.yaml)" .yaml)
    d=$out/scripted/$scen
    mkdir -p "$d"
    if ! HSRUN=$bin/hsrun P5_RELAY=$bin/hsfakellm P5_PROFILE=exact-anthropic P5_RECORDINGS=$d/fixtures P5_RECORD_OUT=$d/record \
      P5_RECORD_FLAGS=--drop-pgdata "$heavy" -- harness/scripted/record.sh "$id" >"$d/record.log" 2>&1; then
      result scripted "$scen" fail "Python recording (log $d/record.log)"
      continue
    fi
    if grep -q '"rule": null' "$d/fixtures/p5/$scen/stub/hits.jsonl"; then
      result scripted "$scen" fail "a request no rule answers ($d/fixtures/p5/$scen/stub/hits.jsonl)"
      continue
    fi
    replayed scripted exact-anthropic "$scen" "$d/record/$scen" "$d/fixtures"
  done
fi

jq -s --arg head "$(git rev-parse HEAD)" '{gate: "anthropic", head: $head, total: length, failed: [.[] | select(.status != "pass")] | length, results: .}' \
  "$out/results.jsonl" >"$out/summary.json"
jq -r '"anthropic: \(.total - .failed)/\(.total) pass, summary '"$out"'/summary.json"' "$out/summary.json"
[ "$(jq .total "$out/summary.json")" -gt 0 ] && [ "$(jq .failed "$out/summary.json")" = 0 ]
