#!/usr/bin/env bash
# G4.9 production-mode gate (plan phase 4 §5, P4.32): every scenario of corpus/phase4/consolidation (C15 is the
# seed form) run N times on Python and N times on Go under harness/profiles/prod-consol.env - production worker
# and consolidation knobs, real clock, HNSW on, chat and embeddings live from the in-process hsfakellm (no
# replay: with parallel tag groups a request body depends on what neighbour groups wrote, H4-3). The Python
# and Go series run side by side; scripts/gates/phase4_prod_metrics.py judges them (terminal operations,
# consolidated facts, observation count in the Python range, G4.6 invariants) into DIR/metrics.json.
#
#   scripts/gates/phase4-prod.sh [--runs 5] [--only C01,C15,...] [--out DIR] [--keep]
#
# Output in DIR (default out/prod4): <scenario>/{py,go}/run-NN/, <scenario>/{py,go}-run-NN.log, metrics.json. Run directories are
# removed after a green gate unless --keep. Exit 0 only when every selected scenario is green.
set -uo pipefail

root=$(cd "$(dirname "$0")/../.." && pwd)
cd "$root" || exit 1

runs=5 only='' keep=0 out=out/prod4
while [ $# -gt 0 ]; do
	case "$1" in
	--runs) runs=$2; shift ;;
	--only) only=$2; shift ;;
	--out) out=$2; shift ;;
	--keep) keep=1 ;;
	*) echo "phase4-prod: unknown argument $1" >&2; exit 2 ;;
	esac
	shift
done

profile=prod-consol
bin=$out/bin
mkdir -p "$out" "$bin"
if ! { go build -o "$bin/hsrun" ./cmd/hsrun && go build -o "$bin/hindsight-api" ./cmd/hindsight-api; } >"$out/build.log" 2>&1; then
	echo "phase4-prod: go build failed (log $out/build.log)" >&2
	exit 1
fi
hsrun=$bin/hsrun
if ! "$hsrun" doctor >"$out/doctor.log" 2>&1; then
	echo "phase4-prod: hsrun doctor failed (log $out/doctor.log)" >&2
	exit 1
fi

scenarios=()
for f in corpus/phase4/consolidation/*.yaml; do
	s=$(basename "$f" .yaml)
	if [ -n "$only" ]; then
		match=0
		IFS=, read -r -a want <<<"$only"
		for w in "${want[@]}"; do
			[ "$s" = "$w" ] || [ "${s#"$w"-}" != "$s" ] && match=1
		done
		[ "$match" -eq 1 ] || continue
	fi
	scenarios+=("$s")
done
[ "${#scenarios[@]}" -gt 0 ] || { echo "phase4-prod: no scenario selected" >&2; exit 2; }

# series <py|go> <scenario>: N runs of one server, each in its own database.
series() {
	local side=$1 s=$2 k dir server=python extra=()
	[ "$side" = go ] && server=go extra=(--go-bin "$bin/hindsight-api")
	for k in $(seq -f %02g 1 "$runs"); do
		dir=$out/$s/$side/run-$k
		/bin/rm -rf "$dir"
		"$hsrun" run --server "$server" ${extra[@]+"${extra[@]}"} --profile "$profile" --mode record --llm-reply-delay 0 \
			--drop-pgdata --scenario "$s" --out "$dir" >"$out/$s/$side-run-$k.log" 2>&1 ||
			echo "phase4-prod: $s $side run-$k not ok (log $out/$s/$side-run-$k.log)"
		/bin/rm -rf "$dir/fixtures"
	done
}

for s in "${scenarios[@]}"; do
	/bin/rm -rf "${out:?}/$s"
	mkdir -p "$out/$s/py" "$out/$s/go"
	series py "$s" &
	series go "$s" &
	wait
done

list=$(IFS=,; echo "${scenarios[*]}")
python3 -I scripts/gates/phase4_prod_metrics.py "$out" --scenarios "$list" --runs "$runs" --metrics "$out/metrics.json"
rc=$?
echo "phase4-prod: metrics $out/metrics.json"
if [ "$rc" -eq 0 ] && [ "$keep" -eq 0 ]; then
	for s in "${scenarios[@]}"; do /bin/rm -rf "${out:?}/$s"; done
fi
exit "$rc"
