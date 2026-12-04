#!/usr/bin/env bash
# The SciFact benchmark and the 19 recall cases of hindsight-system-evals v1.3.0 against the reference in
# production mode (prod.env), chat denied, embeddings through hsreplay (plan P0.25a record, P0.25b replay).
# Fixtures: recordings/evals/{_startup,scifact,recall-cases}/emb/. Run scripts/harness/setup-evals.sh first.
#
#   evals-emb.sh --mode record --budget-usd 10 [--out DIR] [suite...]   (upstream key in the env)
#   evals-emb.sh --mode replay [--profile prod|prod-py] [--out DIR] [--set KEY=VALUE]... [suite...]
#
# Suites: scifact, recall-cases (default both). A suite fails on any chat request after startup, any miss
# in its session, or a pytest error other than failed assertions (exit 1: a quality result, not a harness one).
set -euo pipefail

root=$(cd "$(dirname "$0")/../.." && pwd)
cd "$root"

mode=replay
profile=prod
out=
budget=()
sets=()
suites=()
while [ $# -gt 0 ]; do
	case "$1" in
	--mode) mode=$2; shift 2 ;;
	--out) out=$2; shift 2 ;;
	--profile) profile=$2; shift 2 ;;
	--budget-usd) budget=(--budget-usd "$2"); shift 2 ;;
	--set) sets+=(--set "$2"); shift 2 ;;
	scifact | recall-cases) suites+=("$1"); shift ;;
	*) echo "evals-emb.sh: unknown argument $1" >&2; exit 2 ;;
	esac
done
[ ${#suites[@]} -gt 0 ] || suites=(scifact recall-cases)
[ -n "$out" ] || out=runs/evals-emb/$mode-$(date -u +%Y%m%dT%H%M%SZ)
out=$(mkdir -p "$out" && cd "$out" && pwd)
evals=$root/.ref-v1.3.0/hindsight-system-evals
[ -x "$evals/.venv/bin/python" ] || { echo "evals-emb.sh: run scripts/harness/setup-evals.sh first" >&2; exit 2; }

mkdir -p runs/bin
go build -o runs/bin/hsrun ./cmd/hsrun

status=0
for suite in "${suites[@]}"; do
	case "$suite" in
	scifact)
		tests=(evals/recall/test_recall.py::test_recall_benchmark_beir_scifact --retrieval-output "$out/$suite/retrieval.json") ;;
	recall-cases)
		tests=(evals/recall/test_recall.py::test_recall --full --output "$out/$suite/report.json") ;;
	esac
	printf '==> %s (%s)\n' "$suite" "$mode"
	# hsrun recreates the directory; pytest writes its outputs there after the server is up
	runs/bin/hsrun serve --profile "$profile" --corpus evals --session "$suite" --mode "$mode" --chat deny \
		--out "$out/$suite" ${budget[@]+"${budget[@]}"} ${sets[@]+"${sets[@]}"} -- \
		bash -c 'cd "$0" && exec env HINDSIGHT_EVAL_LLM_PROVIDER=none HINDSIGHT_EVAL_LLM_MODEL=none \
			uv run --frozen --no-config pytest -p no:cacheprovider --api-url "$HSRUN_API_URL" "$@"' \
		"$evals" "${tests[@]}" || true
	"$root/.venv-ref/bin/python" -I "$root/scripts/harness/evals_emb_summary.py" check "$out/$suite" || status=1
done
"$root/.venv-ref/bin/python" -I "$root/scripts/harness/evals_emb_summary.py" summary "$out" "${suites[@]}"
exit $status
