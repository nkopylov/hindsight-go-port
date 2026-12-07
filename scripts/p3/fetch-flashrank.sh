#!/bin/sh
# Pre-fetches the FlashRank model the reference server loads at startup even with reranking off (17 F10, H-14)
# into $HS_CACHE/flashrank (default runs/cache/flashrank, where hsrun points HINDSIGHT_API_RERANKER_FLASHRANK_CACHE_DIR
# through ${HSRUN_FLASHRANK_CACHE}). Needs the network once, on the real clock; a no-op when the model is there.
set -eu
root=$(cd "$(dirname "$0")/../.." && pwd)
model=ms-marco-MiniLM-L-12-v2
dir=${HS_CACHE:-$root/runs/cache}/flashrank
if ls "$dir/$model"/*.onnx >/dev/null 2>&1; then
	echo "flashrank: $dir/$model present"
	exit 0
fi
mkdir -p "$dir"
env -i PATH=/usr/bin:/bin HOME="$HOME" "$root/.venv-ref/bin/python" -I -c \
	'import sys
from flashrank import Ranker
Ranker(model_name=sys.argv[1], cache_dir=sys.argv[2])' "$model" "$dir"
ls "$dir/$model"/*.onnx >/dev/null
echo "flashrank: fetched $dir/$model"
