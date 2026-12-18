#!/usr/bin/env bash
# Prints the packages of shard I (0-based) of N for go test, balanced by scripts/ci/test-weights.tsv
# (longest first, each to the lightest shard).
#   scripts/ci/test-shard.sh I N
set -euo pipefail
cd "$(dirname "$0")/../.."
i=$1 n=$2
mod=$(go list -m)
go list ./... | awk -v i="$i" -v n="$n" -v mod="$mod/" '
	NR == FNR { if ($0 !~ /^#/) w[$1] = $2; next }
	{ p = $0; rel = substr(p, length(mod) + 1); pk[++k] = p; wt[k] = (rel in w) ? w[rel] : 5 }
	END {
		for (a = 1; a <= k; a++) for (b = a + 1; b <= k; b++)
			if (wt[b] > wt[a] || (wt[b] == wt[a] && pk[b] < pk[a])) { t = wt[a]; wt[a] = wt[b]; wt[b] = t; t = pk[a]; pk[a] = pk[b]; pk[b] = t }
		for (s = 0; s < n; s++) load[s] = 0
		for (a = 1; a <= k; a++) {
			m = 0
			for (s = 1; s < n; s++) if (load[s] < load[m]) m = s
			load[m] += wt[a]
			if (m == i) print pk[a]
		}
	}' scripts/ci/test-weights.tsv -
