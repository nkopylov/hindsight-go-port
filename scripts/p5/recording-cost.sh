#!/usr/bin/env bash
# Recording cost of the natural (real-model) reflect/refresh cassettes, from the upstream rows of each
# cassette's session.jsonl, into runs/p5/recording-cost.json (plan §5: written, not a gate).
#   scripts/p5/recording-cost.sh [cassette dir ...]   (default: testdata/cassettes/p5/N*, recordings/synthetic/S20-reflect)
set -euo pipefail
root=$(cd "$(dirname "$0")/../.." && pwd)
cd "$root"
out=${P5_COST_OUT:-runs/p5/recording-cost.json}
dirs=("$@")
if [ ${#dirs[@]} -eq 0 ]; then
  for d in testdata/cassettes/p5/N[0-9]* recordings/synthetic/S20-reflect; do [ -f "$d/session.jsonl" ] && dirs+=("$d"); done
fi
mkdir -p "$(dirname "$out")"
for d in "${dirs[@]}"; do
  jq -s --arg c "$d" '
    map(select(.source == "upstream")) as $u
    | def tot($r): {calls: ($r | length),
        prompt_tokens: ($r | map(.usage.prompt_tokens // 0) | add // 0),
        completion_tokens: ($r | map(.usage.completion_tokens // 0) | add // 0),
        reasoning_tokens: ($r | map(.usage.reasoning_tokens // 0) | add // 0),
        usd: ($r | map(.usage.cost // 0) | add // 0)};
    {cassette: $c, chat: tot($u | map(select(.endpoint == "chat"))),
     embeddings: tot($u | map(select(.endpoint == "embeddings"))),
     usd: ($u | map(.usage.cost // 0) | add // 0)}' "$d/session.jsonl"
done | jq -s '{cassettes: ., total_usd: (map(.usd) | add // 0)}' >"$out"
jq -r '.cassettes[] | "\(.cassette): chat \(.chat.calls) calls, \(.chat.prompt_tokens)+\(.chat.completion_tokens) tokens; \(.embeddings.calls) embeddings; $\(.usd)"' "$out"
echo "recording cost: \$$(jq -r .total_usd "$out") ($out)"
