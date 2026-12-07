#!/usr/bin/env bash
# Captures (or with --check, re-captures and compares) the prompt-preview goldens of
# testdata/golden/preview for every server-env variant.
#   base: the p1-ref profile
#   lang: server-level prompt switches flipped (output language, causal links, optional dimensions)
set -euo pipefail
cd "$(dirname "$0")/../.."

flags=()
if [[ "${1:-}" == "--check" ]]; then
	flags=(-check)
fi

pair() {
	go run ./cmd/hsrun pair --profile p1-ref --server python,python "$@"
}

pair -- go run ./tools/previewcapture -variant base ${flags[@]+"${flags[@]}"}
pair --set HINDSIGHT_API_LLM_OUTPUT_LANGUAGE=ru \
	--set HINDSIGHT_API_RETAIN_EXTRACT_CAUSAL_LINKS=false \
	--set HINDSIGHT_API_RETAIN_OPTIONAL_FACT_DIMENSIONS=true \
	-- go run ./tools/previewcapture -variant lang ${flags[@]+"${flags[@]}"}
