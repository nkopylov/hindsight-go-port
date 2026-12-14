#!/bin/sh
# Deploy canary on familyclaw (G6.D3, P6.2, DF4.1): retains into bank hs-canary through hsfront until the Go worker
# has run a retain and a consolidation of the bank and an observation exists, an observation,world recall of the last
# note finds it, a mental model about the note is refreshed until the Go worker has run a refresh, then the bank is
# deleted. Uses the production LLM (a few gpt-6-luna and embeddings calls, about five more per refresh).
# Usage: deploy/familyclaw/canary.sh [--dry-run] [TRIES]
set -eu
kit=$(cd "$(dirname "$0")" && pwd)
# shellcheck source=deploy/familyclaw/lib.sh
. "$kit/lib.sh"
if [ "${1:-}" = --dry-run ]; then
	dry=1
	shift
fi
case ${1:-8} in '' | *[!0-9]*)
	echo "usage: $0 [--dry-run] [TRIES]" >&2
	exit 2
	;;
esac
on_server "canary in hs-canary" canary.sh "${1:-8}"
