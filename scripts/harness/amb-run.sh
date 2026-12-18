#!/usr/bin/env bash
# One AMB run (plan P0.26) against the reference in production mode, every paid call through the budget ledger.
#
#   set -a; . ~/.config/hindsight-go-port/openrouter.env; set +a; \
#     scripts/harness/amb-run.sh --dataset locomo --split locomo10 --session conv-26 --out runs/p026/locomo/conv-26 \
#       -- --unit conv-26
#
# --prior FILE (relative to the repo root) seeds AMB's result file, so `-- ... --skip-ingested` keeps its units.
# --budget-usd defaults to $HSRUN_BUDGET_USD, else 10.
# --mode replay-or-record (default record) reuses a session's fixtures and pays only for requests not in them.
# --server go (default python) serves the Go port (./cmd/hindsight-api, worker on) instead of the reference.
#
# - Server: `hsrun serve --profile prod --mode record`, fixtures in recordings/private/amb/amb-<dataset>/<session>
#   (private only because of size), ledger label hsrun/serve/amb-<dataset>/<session>.
# - AMB's answer and judge model: AMB's `openai` LLM pointed at a second hsreplay (record, same ledger, label
#   hsreplay/amb-qa/<dataset>/<session>, fixtures in recordings/private/amb/amb-qa-<dataset>/<session>), which
#   forwards to OpenRouter with $AMB_QA_MODEL (default google/gemini-2.5-flash-lite, AMB's own judge default).
# - AMB itself runs through hindsight-system-evals v1.3.0's `run-amb`, pinned with --amb-ref, cloned under runs/.
# Neither AMB nor the server ever sees the OpenRouter key: hsrun strips it from the command, and the command is
# started with it unset as well.
set -euo pipefail

root=$(cd "$(dirname "$0")/../.." && pwd)
cd "$root"

dataset='' split='' session='' out=''
amb_ref=${AMB_REF_SHA:-8e44b88173ed4d88868a11f1ae3567b9b9c7747e}
checkout=$root/runs/p026/amb
qa_model=${AMB_QA_MODEL:-google/gemini-2.5-flash-lite}
budget=${HSRUN_BUDGET_USD:-10}
stop_usd='' prior='' mode=record server=python
while [ $# -gt 0 ]; do
	case "$1" in
	--dataset) dataset=$2; shift 2 ;;
	--split) split=$2; shift 2 ;;
	--session) session=$2; shift 2 ;;
	--out) out=$2; shift 2 ;;
	--budget-usd) budget=$2; shift 2 ;;
	--stop-usd) stop_usd=$2; shift 2 ;;
	--prior) prior=$2; shift 2 ;;
	--mode) mode=$2; shift 2 ;;
	--server) server=$2; shift 2 ;;
	--) shift; break ;;
	*) echo "amb-run.sh: unknown argument $1" >&2; exit 2 ;;
	esac
done
[ -n "$dataset" ] && [ -n "$split" ] && [ -n "$session" ] && [ -n "$out" ] || {
	echo "usage: amb-run.sh --dataset D --split S --session NAME --out DIR [-- amb run args]" >&2; exit 2; }
[ -n "${OPENROUTER_API_KEY:-}" ] || { echo "amb-run.sh: OPENROUTER_API_KEY is not set" >&2; exit 2; }
evals=$root/.ref-v1.3.0/hindsight-system-evals
[ -x "$evals/.venv/bin/python" ] || { echo "amb-run.sh: run scripts/harness/setup-evals.sh first" >&2; exit 2; }
[ -d "$checkout/.git" ] || git clone -q --filter=blob:none https://github.com/vectorize-io/agent-memory-benchmark.git "$checkout"
git -C "$checkout" fetch -q --filter=blob:none origin "$amb_ref"
git -C "$checkout" checkout -q --detach FETCH_HEAD
# H-29: AMB 8e44b881 calls get_answer_llm() in `amb run` without importing it (NameError on every answer run)
sed -i '' 's/^from \.llm import REGISTRY as LLM_REGISTRY, get_llm$/from .llm import REGISTRY as LLM_REGISTRY, get_llm, get_answer_llm/' \
	"$checkout/src/memory_bench/cli.py"
grep -q 'get_llm, get_answer_llm$' "$checkout/src/memory_bench/cli.py"
# H-29: an answer that stays unparseable JSON after AMB's 6 tries (Gemini runaway output) is scored as a wrong,
# empty answer instead of aborting the whole run
python3 -I - "$checkout/src/memory_bench/modes/rag.py" <<'EOF'
import sys
p = sys.argv[1]
s = open(p).read()
old = "        data = self._llm.generate(prompt, _OPEN_SCHEMA)\n"
new = ("        try:\n            data = self._llm.generate(prompt, _OPEN_SCHEMA)\n"
       "        except __import__('json').JSONDecodeError:\n"
       "            data = {\"answer\": \"\", \"reasoning\": \"H-29: no parseable answer after retries\"}\n")
if new not in s:
    assert s.count(old) == 1, p
    open(p, "w").write(s.replace(old, new))
EOF

mkdir -p "$out" runs/bin
out=$(cd "$out" && pwd)
go build -o runs/bin/hsrun ./cmd/hsrun
go build -o runs/bin/hsreplay ./cmd/hsreplay
server_args=(--server "$server")
if [ "$server" = go ]; then
	go build -o runs/bin/hindsight-api ./cmd/hindsight-api
	server_args+=(--go-bin runs/bin/hindsight-api)
fi
recs=$root/recordings/private/amb

rm -rf "$out/qa" "$out/amb"
mkdir -p "$out/qa" "$out/amb"
if [ -n "$prior" ]; then
	mkdir -p "$out/amb/$dataset/$session/rag"
	cp "$prior" "$out/amb/$dataset/$session/rag/$split.json"
fi
runs/bin/hsreplay --listen 127.0.0.1:0 --root "$recs" --corpus "amb-qa-$dataset" --mode "$mode" \
	--run-dir "$out/qa" --budget-usd "$budget" --budget-run "hsreplay/amb-qa/$dataset/$session" \
	>"$out/qa/hsreplay.log" 2>&1 &
qa_pid=$!
trap 'kill "$qa_pid" 2>/dev/null || true; wait "$qa_pid" 2>/dev/null || true' EXIT
qa_url=
for _ in $(seq 100); do
	qa_url=$(sed -n 's/^hsreplay listening on \(http:[^ ]*\).*/\1/p' "$out/qa/hsreplay.log")
	[ -n "$qa_url" ] && break
	sleep 0.1
done
[ -n "$qa_url" ] || { echo "amb-run.sh: hsreplay did not start" >&2; cat "$out/qa/hsreplay.log" >&2; exit 1; }
curl -fsS -X POST "$qa_url/_ctl/session" -d "{\"scenario\":\"$session\"}" >/dev/null

labels="hsrun/serve/amb-$dataset/$session hsreplay/amb-qa/$dataset/$session"
run_usd() {
	python3 -I -c 'import json,os,sys
p=os.path.expanduser("~/.config/hindsight-go-port/spend.json")
r=json.load(open(p)).get("runs",{}) if os.path.exists(p) else {}
print("%.6f" % sum(r.get(l,{}).get("usd",0) for l in sys.argv[1:]))' $labels
}
base_usd=$(run_usd)

status=0
if [ -n "$stop_usd" ]; then
	# plan P0.26: stop when this run's own spend passes the threshold (2x its estimate)
	(
		while sleep 10; do
			spent=$(python3 -I -c 'import sys; print(float(sys.argv[1]) - float(sys.argv[2]))' "$(run_usd)" "$base_usd")
			if python3 -I -c 'import sys; sys.exit(0 if float(sys.argv[1]) > float(sys.argv[2]) else 1)' "$spent" "$stop_usd"; then
				echo "amb-run.sh: STOP, run spend \$$spent > \$$stop_usd" >&2
				pkill -TERM -f "hsrun serve --profile prod --corpus amb-$dataset --session $session " || true
				exit 0
			fi
		done
	) &
	watch_pid=$!
	trap 'kill "$qa_pid" "$watch_pid" 2>/dev/null || true; wait "$qa_pid" 2>/dev/null || true' EXIT
fi
runs/bin/hsrun serve --profile prod --corpus "amb-$dataset" --session "$session" --mode "$mode" "${server_args[@]}" \
	--recordings "$recs" --out "$out/server" --budget-usd "$budget" \
	--set HINDSIGHT_API_EMBEDDINGS_OPENAI_BATCH_SIZE=16 -- \
	env -u OPENROUTER_API_KEY OPENAI_BASE_URL="$qa_url/v1" OPENAI_API_KEY=dummy GEMINI_API_KEY=dummy \
	OMB_ANSWER_LLM=openai OMB_ANSWER_MODEL="$qa_model" OMB_JUDGE_LLM=openai OMB_JUDGE_MODEL="$qa_model" \
	bash -c 'cd "$0" && exec uv run --frozen --no-config run-amb --dataset "$1" --split "$2" \
		--api-url "$HSRUN_API_URL" --amb-ref "$3" --checkout "$4" -- --output-dir "$5" --name "$6" "${@:7}"' \
	"$evals" "$dataset" "$split" "$amb_ref" "$checkout" "$out/amb" "$session" "$@" || status=$?
echo "amb-run.sh: $dataset/$session exit $status, run spend \$$(python3 -I -c 'import sys; print(round(float(sys.argv[1]) - float(sys.argv[2]), 6))' "$(run_usd)" "$base_usd")"
exit $status
