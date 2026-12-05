#!/usr/bin/env bash
# One AMB run (plan P0.26) against the reference in production mode, every paid call through the budget ledger.
#
#   set -a; . ~/.config/hindsight-go-port/openrouter.env; set +a; \
#     scripts/harness/amb-run.sh --dataset locomo --split locomo10 --session conv-26 --out runs/p026/locomo/conv-26 \
#       -- --unit conv-26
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

dataset= split= session= out=
amb_ref=${AMB_REF_SHA:-8e44b88173ed4d88868a11f1ae3567b9b9c7747e}
checkout=$root/runs/p026/amb
qa_model=${AMB_QA_MODEL:-google/gemini-2.5-flash-lite}
budget=10
while [ $# -gt 0 ]; do
	case "$1" in
	--dataset) dataset=$2; shift 2 ;;
	--split) split=$2; shift 2 ;;
	--session) session=$2; shift 2 ;;
	--out) out=$2; shift 2 ;;
	--budget-usd) budget=$2; shift 2 ;;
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

mkdir -p "$out" runs/bin
out=$(cd "$out" && pwd)
go build -o runs/bin/hsrun ./cmd/hsrun
go build -o runs/bin/hsreplay ./cmd/hsreplay
recs=$root/recordings/private/amb

rm -rf "$out/qa" "$out/amb"
mkdir -p "$out/qa" "$out/amb"
runs/bin/hsreplay --listen 127.0.0.1:0 --root "$recs" --corpus "amb-qa-$dataset" --mode record \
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

status=0
runs/bin/hsrun serve --profile prod --corpus "amb-$dataset" --session "$session" --mode record \
	--recordings "$recs" --out "$out/server" --budget-usd "$budget" \
	--set HINDSIGHT_API_EMBEDDINGS_OPENAI_BATCH_SIZE=16 -- \
	env -u OPENROUTER_API_KEY OPENAI_BASE_URL="$qa_url/v1" OPENAI_API_KEY=dummy GEMINI_API_KEY=dummy \
	OMB_ANSWER_LLM=openai OMB_ANSWER_MODEL="$qa_model" OMB_JUDGE_LLM=openai OMB_JUDGE_MODEL="$qa_model" \
	bash -c 'cd "$0" && exec uv run --frozen --no-config run-amb --dataset "$1" --split "$2" \
		--api-url "$HSRUN_API_URL" --amb-ref "$3" --checkout "$4" -- --output-dir "$5" --name "$6" "${@:7}"' \
	"$evals" "$dataset" "$split" "$amb_ref" "$checkout" "$out/amb" "$session" "$@" || status=$?
echo "amb-run.sh: $dataset/$session exit $status"
exit $status
