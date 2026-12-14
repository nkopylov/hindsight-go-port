#!/usr/bin/env bash
# Gate of the Gemini provider (P2.14). Keyless: Python records through generateContent of hsfakellm (retain,
# consolidation, faults) or of hsfakellm -relay before the scripted stub (reflect, mental models), Go replays.
#   checks    the goldens equal a fresh Python run; unit tests; HS_ORACLE_CASES (2000) random upstreams vs Python
#   fake      FAKE scenarios of corpus/synthetic and corpus/retain-faults
#   scripted  SCRIPTED rulebook scenarios of corpus/p5; in G01 every request carries the bank's safety settings
# A scenario is green when its Go replay has no miss and equals the recording run: requests, answers and dumps.
#   scripts/gate/gemini.sh [--only checks,fake,scripted] [--scenarios ID,ID] [--out DIR]     DIR default runs/gate-gemini
set -uo pipefail
root=$(cd "$(dirname "$0")/../.." && pwd)
cd "$root" || exit 1

FAKE=(S10 S11 S12 S13 S17 S19 S21j RF01 RF02 RF03 RF04 RF05 RF06 RF07 RF08 RF09 RF10)
# R07 scripts native tool calls, which Gemini's answer has no text for; G02 replaces R15, whose 400 the openai client
# retries and GeminiLLM does not.
SCRIPTED=(R01 R02 R03 R04 R05 R06 R08 R09 R10 R11 R12 R13 R14 R16 R17 R18 R19 R20 R21
  M01 M02 M03 M04 M05 M06 M07 M08 M09 M10 M11 M12 M14 M15 M16 G01 G02)

only=checks,fake,scripted
ids=
out=runs/gate-gemini
while [ $# -gt 0 ]; do
  case "$1" in
  --only) only=$2; shift ;;
  --scenarios) ids=$2; shift ;;
  --out) out=$2; shift ;;
  *) echo "gemini.sh: unknown argument $1" >&2; exit 2 ;;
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
  printf 'gemini: %-8s %-24s %s  %s\n' "$@"
}

if ! bin=$(scripts/harness/build.sh 2>"$out/build.log"); then
  echo "gemini.sh: go build failed (log $out/build.log)" >&2
  exit 1
fi

# check <name> <command...>
check() {
  local name=$1
  shift
  if "$@" >"$out/$name.log" 2>&1; then result checks "$name" pass "$(tail -1 "$out/$name.log")"; else result checks "$name" fail "log $out/$name.log"; fi
}

# replayed <group> <scenario> <recording run>: the Go replay of $out/<group>/<scenario>/fixtures against the recording
replayed() {
  local group=$1 scen=$2 rec=$3 d=$out/$1/$2
  if ! "$heavy" -- "$bin/hsrun" run --server go --go-bin "$bin/hindsight-api" --profile exact-gemini --mode replay \
    --recordings "$d/fixtures" --scenario "$scen" --out "$d/go" --drop-pgdata >"$d/go.log" 2>&1; then
    result "$group" "$scen" fail "Go replay (log $d/go.log)"
  elif ! "$bin/hsrun" compare "$rec/$scen" "$d/go/$scen" >"$d/compare.log" 2>&1; then
    result "$group" "$scen" fail "Go differs from the recording run (log $d/compare.log)"
  else
    result "$group" "$scen" pass "$(jq -s '[.[] | select(.provider == "gemini")] | length' "$d/go/$scen/final-dump/llm_requests.jsonl") Gemini calls"
    /bin/rm -rf "$d/go" "$rec"
  fi
}

if want checks; then
  py=.venv-ref/bin/python
  check goldens "$py" -I tools/goldens/gemini.py --check
  check request-goldens "$py" -I tools/schemas/dump_schemas.py --check --only requests
  check unit go test -count=1 ./internal/llm/gemini ./internal/llm ./internal/llm/jsonschema ./internal/harness/fakellm ./internal/harness/replay
  check oracle env HS_ORACLE=1 "$heavy" -- go test -count=1 -v -tags oracle ./internal/llm/gemini -run TestOracle -args -oracle.n="${HS_ORACLE_CASES:-2000}"
fi

if want fake; then
  for id in "${FAKE[@]}"; do
    picked "$id" || continue
    scen=$(basename "$(ls corpus/{synthetic,retain-faults}/"$id"-*.yaml 2>/dev/null)" .yaml)
    d=$out/fake/$scen
    mkdir -p "$d"
    if "$heavy" -- "$bin/hsrun" run --server python --profile exact-gemini --mode record --scenario "$scen" --out "$d/record" \
      --recordings "$d/fixtures" --drop-pgdata >"$d/record.log" 2>&1; then
      replayed fake "$scen" "$d/record"
    else
      result fake "$scen" fail "Python recording (log $d/record.log)"
    fi
  done
fi

if want scripted; then
  for id in "${SCRIPTED[@]}"; do
    picked "$id" || continue
    scen=$(basename "$(ls corpus/p5/"$id"-*.yaml)" .yaml)
    d=$out/scripted/$scen
    mkdir -p "$d"
    if ! HSRUN=$bin/hsrun P5_RELAY=$bin/hsfakellm P5_PROFILE=exact-gemini P5_RECORDINGS=$d/fixtures P5_RECORD_OUT=$d/record \
      P5_RECORD_FLAGS=--drop-pgdata "$heavy" -- harness/scripted/record.sh "$id" >"$d/record.log" 2>&1; then
      result scripted "$scen" fail "Python recording (log $d/record.log)"
    elif grep -q '"rule": null' "$d/fixtures/p5/$scen/stub/hits.jsonl"; then
      result scripted "$scen" fail "a request no rule answers ($d/fixtures/p5/$scen/stub/hits.jsonl)"
    elif [ "$id" = G01 ] && grep -rL '"safetySettings"' "$d/fixtures/p5/$scen/chat" | grep -q .; then
      result scripted "$scen" fail "a request without the bank's safety settings ($d/fixtures/p5/$scen/chat)"
    else
      replayed scripted "$scen" "$d/record/$scen"
    fi
  done
fi

jq -s --arg head "$(git rev-parse HEAD)" '{gate: "gemini", head: $head, total: length, failed: [.[] | select(.status != "pass")] | length, results: .}' \
  "$out/results.jsonl" >"$out/summary.json"
jq -r '"gemini: \(.total - .failed)/\(.total) pass, summary '"$out"'/summary.json"' "$out/summary.json"
[ "$(jq .total "$out/summary.json")" -gt 0 ] && [ "$(jq .failed "$out/summary.json")" = 0 ]
