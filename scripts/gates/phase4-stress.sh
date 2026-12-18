#!/usr/bin/env bash
# G4.8 mixed-fleet stress (plan phase 4 §5, P4.31). First the handover test (risk R5: rows written by one
# side, fresh or retried/deferred by its worker, are executed by the other), then per seed:
#   mix-<s>: hsfront -> Go API (501 -> Python API), 3 Go workers (consolidation executable) + 1 Python worker
#   py-<s>:  the control, Python API + 4 Python workers
#   hy-<s>:  the D14 hybrid, hsfront -> Go API + Python API with their embedded workers (Go claims
#            retain, graph_maintenance and consolidation)
# each with --tasks tasks and --kills kill -9 + restarts, then hsstress verify judges every run against
# the control of its seed (G4.8 p.1-6). A kind in phase4-stress.accepted.tsv counts as a finding of the
# original only while hsstress repro-selflink reproduces it on both sides and every violating row is explained.
#
#   scripts/gates/phase4-stress.sh [--seeds 1,2,3] [--tasks 1000] [--kills 10] [--jobs 2] [--out out/stress] [--keep]
#
# Output in DIR: handover/handover.json, <run>/{meta,sampler,invariants}.json, verify.json. The large
# per-run exports and logs are removed after a green gate unless --keep.
set -uo pipefail

root=$(cd "$(dirname "$0")/../.." && pwd)
cd "$root" || exit 1

seeds=1,2,3 tasks=1000 kills=10 jobs=2 out=out/stress keep=0
while [ $# -gt 0 ]; do
	case "$1" in
	--seeds) seeds=$2; shift ;;
	--tasks) tasks=$2; shift ;;
	--kills) kills=$2; shift ;;
	--jobs) jobs=$2; shift ;;
	--out) out=$2; shift ;;
	--keep) keep=1 ;;
	*) echo "phase4-stress: unknown argument $1" >&2; exit 2 ;;
	esac
	shift
done

bin=$out/bin
mkdir -p "$bin"
if ! { go build -tags hsstress -o "$bin/" ./cmd/hindsight-api && go build -o "$bin/" ./cmd/hsfront ./cmd/hswebhook ./cmd/hsstress; } >"$out/build.log" 2>&1; then
	echo "phase4-stress: go build failed (log $out/build.log)" >&2
	exit 1
fi
hs=$bin/hsstress

if ! "$hs" handover --go-bin "$bin/hindsight-api" --out "$out/handover" >"$out/handover.log" 2>&1; then
	echo "phase4-stress: handover failed (log $out/handover.log)" >&2
	exit 1
fi
tail -5 "$out/handover.log"

# FC4-21: a kill between a retain's unit commit and its facts_committed checkpoint, on both sides.
accepted=scripts/gates/phase4-stress.accepted.tsv
for id in $(grep -v '^#' "$accepted" | cut -f2 | sort -u); do
	grep -qF "| $id |" docs/deviations.md || { echo "phase4-stress: $accepted cites $id, not in docs/deviations.md" >&2; exit 1; }
done
for side in python go; do
	"$hs" repro-selflink --side "$side" --go-bin "$bin/hindsight-api" --out "$out/repro-$side" >"$out/repro-$side.log" 2>&1
	if [ "$(jq -r .reproduced "$out/repro-$side/repro-$side.json" 2>/dev/null)" != true ]; then
		echo "phase4-stress: repro-selflink $side did not reproduce FC4-21 (log $out/repro-$side.log): its acceptance is void" >&2
		accepted=/dev/null
	fi
	tail -1 "$out/repro-$side.log"
done

runs=()
IFS=, read -r -a ss <<<"$seeds"
for s in "${ss[@]}"; do
	runs+=("py-$s --go-workers 0 --py-workers 4" "mix-$s --go-workers 3 --py-workers 1" "hy-$s --hybrid")
done

running=0
for spec in "${runs[@]}"; do
	read -r name args <<<"$spec"
	# shellcheck disable=SC2086
	"$hs" run --go-bin "$bin/hindsight-api" $args --tasks "$tasks" --kills "$kills" --seed "${name#*-}" \
		--out "$out/$name" >"$out/$name.log" 2>&1 &
	running=$((running + 1))
	if [ "$running" -ge "$jobs" ]; then
		wait
		running=0
	fi
done
wait

"$hs" verify --accepted "$accepted" "$out" | tee "$out/verify.log"
rc=${PIPESTATUS[0]}
if [ "$rc" -eq 0 ] && [ "$keep" -eq 0 ]; then
	for spec in "${runs[@]}"; do
		read -r name _ <<<"$spec"
		(cd "$out/$name" && /bin/rm -rf logs ./*-cwd hsfront-cwd ops.json documents.json units.json exec_log.json proxy.jsonl webhook.jsonl hsfront.jsonl postgres.log)
	done
	/bin/rm -rf "$out/handover/logs" "$out/handover/"*-cwd "$out"/repro-*/logs "$out"/repro-*/*-cwd "${out:?}/bin"
fi
echo "phase4-stress: verify $out/verify.json"
exit "$rc"
