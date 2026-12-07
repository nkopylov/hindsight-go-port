#!/usr/bin/env bash
# G1.9 (plan phase 1 §5): TestScenarioVsPython and TestCascadePrimitivesVsPython of every package that has
# them, each package in a fresh hsrun pair under p1-ref and p1-ref-noindex. A package whose tests name the
# seed runs on it; the others create their own banks and count every bank, so they run on an empty database.
# These tests skip outside a pair, so a skipped or missing top-level test fails the gate.
#
#   scripts/gate/db-p1.sh [--seed FILE]     default seed testdata/seed/p1.dump
set -euo pipefail

root=$(cd "$(dirname "$0")/../.." && pwd)
cd "$root"

seed=testdata/seed/p1.dump
while [ $# -gt 0 ]; do
	case "$1" in
	--seed) seed=$2; shift ;;
	*) echo "db-p1: unknown argument $1" >&2; exit 2 ;;
	esac
	shift
done

tests='TestScenarioVsPython|TestCascadePrimitivesVsPython'
pkgs=$(grep -rlE --include='*_test.go' "^func ($tests)\(" internal | xargs -n1 dirname | sort -u)
[ -n "$pkgs" ] || { echo "db-p1: no package defines $tests" >&2; exit 1; }

logs=runs/db-p1
mkdir -p "$logs"
failed=0
for profile in p1-ref p1-ref-noindex; do
	for pkg in $pkgs; do
		log="$logs/$profile-$(echo "$pkg" | tr / -).log"
		want=$(grep -hoE "^func ($tests)\(" "$pkg"/*_test.go | sed -E 's/^func ([A-Za-z]+)\(/\1/' | sort -u)
		onseed=""
		if grep -q 'testdata/seed/p1.dump' "$pkg"/*_test.go; then
			onseed=" (seed)"
		fi
		status=0
		go run ./cmd/hsrun pair --profile "$profile" ${onseed:+--seed "$seed"} -- \
			go test -tags integration -count=1 -v -run "^($tests)\$" "./$pkg" >"$log" 2>&1 || status=$?
		for t in $want; do
			if grep -qE "^--- PASS: $t " "$log"; then
				echo "db-p1: $profile $pkg $t PASS$onseed"
			else
				res=$(grep -oE "^--- (FAIL|SKIP): $t " "$log" | awk '{print $2}' | tr -d : || true)
				echo "db-p1: $profile $pkg $t ${res:-not run} (log $log)"
				failed=$((failed + 1))
			fi
		done
		if [ "$status" -ne 0 ]; then
			echo "db-p1: $profile $pkg exit $status (log $log)"
			failed=$((failed + 1))
		fi
	done
done
if [ "$failed" -ne 0 ]; then
	echo "db-p1: $failed failures"
	exit 1
fi
echo "db-p1: $(echo "$pkgs" | wc -l | tr -d ' ') packages green under p1-ref and p1-ref-noindex"
