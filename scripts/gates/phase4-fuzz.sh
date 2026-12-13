#!/usr/bin/env bash
# G4.2 differential fuzzing (plan phase 4 §5): each area's Go oracle tests against tools/pyoracle.
#
#   scripts/gates/phase4-fuzz.sh [--only consolidation,...] [--cases N] [--seed S]
#
# N defaults to 100000 cases per target (CI: --cases 10000); url-guard runs ten times that (its inet_aton half
# needs docker, HS_GLIBC_ATON=0 skips it). Exit 0 only when every selected area
# has 0 mismatches.
set -uo pipefail

root=$(cd "$(dirname "$0")/../.." && pwd)
cd "$root" || exit 1

only='' cases=100000 seed=0
while [ $# -gt 0 ]; do
	case "$1" in
	--only) only=",$2,"; shift ;;
	--cases) cases=$2; shift ;;
	--seed) seed=$2; shift ;;
	*) echo "phase4-fuzz: unknown argument $1" >&2; exit 2 ;;
	esac
	shift
done

# area -> "<package> <test regexp> [max cases | x<factor>]"
areas=(
	"consolidation ./internal/consolidation/core ^TestOracleCore$"
	"consolidation-prompts ./internal/prompts/consolidation ^TestOracleBatch$"
	"consolidation-reask ./internal/prompts/consolidation ^TestOracleReask$ 10000"
	"queue-slots ./internal/worker ^TestOracleAvailableSlots$"
	"worker-outcomes ./internal/worker ^TestOracle(DispatchMatrix|ErrorPredicates|PydanticFormat|Backoff)$"
	"cron ./internal/maintenance ^TestOracleCron(Valid|GetPrev|Due)$"
	"url-guard ./internal/webhooks ^TestOracle(Classification|ValidateURLSyntax|Allowlist|ResolveAndValidate)$ x10"
	"webhook-signatures ./internal/webhooks ^TestOracleDeliver$"
	"observation-tree ./internal/observationtree ^TestOracle(UsefulSlug)?$ 5000"
)

selected() { [ -z "$only" ] || [[ $only == *",$1,"* ]]; }

status=0 ran=0
for entry in "${areas[@]}"; do
	read -r area pkg run cap <<<"$entry"
	selected "$area" || continue
	ran=$((ran + 1))
	n=$cases
	case $cap in
	'') ;;
	x*) n=$((cases * ${cap#x})) ;;
	*) [ "$n" -le "$cap" ] || n=$cap ;;
	esac
	echo "== $area ($pkg, $n cases per target)"
	HS_ORACLE=1 HS_ORACLE_CASES=$n go test -tags oracle -count=1 -timeout 60m -v -run "$run" "$pkg" \
		-args -oracle.n="$n" -oracle.seed="$seed" 2>&1 | grep -E '^(=== RUN|--- |    .*(cases|seed|mismatch)|ok|FAIL|panic)'
	[ "${PIPESTATUS[0]}" -eq 0 ] || status=1
done
[ "$ran" -gt 0 ] || { echo "phase4-fuzz: no area selected" >&2; exit 2; }
exit $status
