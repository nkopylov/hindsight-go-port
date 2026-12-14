#!/usr/bin/env bash
# Records phase-5 cassettes with Python against the scripted stub (plan P5.1):
#   harness/scripted/record.sh R01 R02 ...      (default: every scenario with a rulebook)
# Per scenario: the stub runs with harness/scripted/rulebooks/<id>.py, hsrun records Python into
# testdata/cassettes/p5/<scenario>/, the stub's rule hits go to testdata/cassettes/p5/<scenario>/stub/.
# P5_RELAY=<hsfakellm binary> puts hsfakellm -relay before the stub, for a profile on the Anthropic provider.
set -euo pipefail
root=$(cd "$(dirname "$0")/../.." && pwd)
cd "$root"
py=harness/systest/.venv/bin/python
[ -x "$py" ] || { echo "no $py: run scripts/harness/setup-systest.sh" >&2; exit 2; }
profile=${P5_PROFILE:-exact}
out=${P5_RECORD_OUT:-runs/p5/record}
recordings=${P5_RECORDINGS:-testdata/cassettes}
read -r -a flags <<<"${P5_RECORD_FLAGS:-}"
hsrun=${HSRUN:-runs/cache/bin/hsrun}
[ -n "${HSRUN:-}" ] || go build -o "$hsrun" ./cmd/hsrun

ids=("$@")
if [ ${#ids[@]} -eq 0 ]; then
  for f in harness/scripted/rulebooks/[RM][0-9]*.py; do ids+=("$(basename "$f" .py)"); done
fi
for id in "${ids[@]}"; do
  [ -f "harness/scripted/rulebooks/$id.py" ] || { echo "no rulebook for $id: not recording it" >&2; exit 2; }
done

free_port() { "$py" -I -c 'import socket; s=socket.socket(); s.bind(("127.0.0.1",0)); print(s.getsockname()[1])'; }

rc=0
for id in "${ids[@]}"; do
  scen=$(basename "$(ls corpus/p5/"$id"-*.yaml)" .yaml)
  rb=harness/scripted/rulebooks/$id.py
  cas=$recordings/p5/$scen
  /bin/rm -rf "$cas"
  mkdir -p "$cas/stub"
  port=$(free_port)
  logs=$out/stub-$scen
  /bin/rm -rf "$logs"
  mkdir -p "$logs"
  "$py" -I harness/scripted/run_stub.py --rulebook "$rb" --port "$port" --log-dir "$logs" > "$logs/stdout.log" 2>&1 &
  stub=$!
  for _ in $(seq 600); do curl -fs "http://127.0.0.1:$port/health" >/dev/null 2>&1 && break; sleep 0.1; done
  if ! curl -fs "http://127.0.0.1:$port/health" >/dev/null 2>&1; then
    echo "stub for $scen did not start:" >&2; tail -20 "$logs/stdout.log" >&2; rc=1; continue
  fi
  upstream=http://127.0.0.1:$port/v1
  relay=
  if [ -n "${P5_RELAY:-}" ]; then
    rport=$(free_port)
    "$P5_RELAY" -port "$rport" -relay "$upstream" > "$logs/relay.log" 2>&1 &
    relay=$!
    for _ in $(seq 100); do curl -fs "http://127.0.0.1:$rport/health" >/dev/null 2>&1 && break; sleep 0.1; done
    upstream=http://127.0.0.1:$rport/v1
  fi
  set +e
  "$hsrun" run --server python --profile "$profile" --mode record --upstream "$upstream" \
    --recordings "$recordings" --scenario "$scen" --out "$out/$scen" ${flags[@]+"${flags[@]}"}
  status=$?
  set -e
  [ -z "$relay" ] || kill "$relay" 2>/dev/null || true
  kill "$stub" 2>/dev/null || true
  wait "$stub" 2>/dev/null || true
  cp "$logs/hits.jsonl" "$logs/rules.json" "$cas/stub/" 2>/dev/null || true
  if [ $status -ne 0 ]; then echo "record $scen: hsrun exit $status" >&2; rc=1; fi
done
exit $rc
