#!/usr/bin/env bash
# Runs the phase-0 empirical checks (plan P0.16 = group A, P0.17 = group B). Each check is
# harness/checks/<ID>-*.sh and writes runs/checks/<ID>/result.json ({id, platform, expected, summary, details}).
# Fails when a script fails, leaves no result, or has no "### <ID>" section in docs/research/18-phase0-checks.md.
# An unexpected result does not fail the run: it needs its row in 18 (and in docs/deviations.md if accepted).
# Then exports all results to baselines/python-1.3.0/check-results.json (commit it; G0.12 reads it).
# Usage: run-checks.sh A|B [ID ...]
set -uo pipefail

root=$(cd "$(dirname "$0")/../.." && pwd)
cd "$root" || exit 2

case ${1:-} in
A) ids=(C1 C2 C3 C4 C5 C6 C8 C24 C14 C17) ;;
B) ids=(C9 C10 C20 C22 C23) ;;
*) echo "usage: $0 A|B [ID ...]" >&2; exit 2 ;;
esac
shift
[ $# -gt 0 ] && ids=("$@")

notes=docs/research/18-phase0-checks.md
mkdir -p runs/checks
fail=0
summary=()
for id in "${ids[@]}"; do
	scripts=(harness/checks/"$id"-*.sh)
	if [ ${#scripts[@]} -ne 1 ] || [ ! -x "${scripts[0]}" ]; then
		summary+=("$id  FAIL  no single executable harness/checks/$id-*.sh")
		fail=1
		continue
	fi
	echo "== $id: ${scripts[0]}"
	"${scripts[0]}" 2>&1 | tee "runs/checks/$id.log"
	rc=${PIPESTATUS[0]}
	res=runs/checks/$id/result.json
	status=ok
	if [ "$rc" -ne 0 ]; then
		status="FAIL  script exit $rc (runs/checks/$id.log)"
	elif [ ! -s "$res" ]; then
		status="FAIL  no $res"
	elif ! grep -Eq "^### $id([ :]|$)" "$notes"; then
		status="FAIL  no '### $id' section in $notes"
	elif grep -Eq '"expected": ?false' "$res"; then
		status="ok    unexpected result: needs its row in 18 / deviations.md"
	fi
	[[ $status == FAIL* ]] && fail=1
	summary+=("$id  $status")
done

# G0.12 reads the committed copy (gitignored runs/ is not in a clean clone)
python3 -I scripts/harness/check_baselines.py --export-checks runs/checks || fail=1

echo
printf '%s\n' "${summary[@]}"
exit $fail
