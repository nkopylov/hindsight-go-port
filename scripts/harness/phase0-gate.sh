#!/bin/bash
# Phase-0 gate (plan phase 0 §5, P0.27): G0.1-G0.12 on a clean clone of HEAD, optionally twice plus G0.13.
#   phase0-gate.sh [--twice] [--private] [--proof] [--jobs N] [--runs N] [--gates G0.1,G0.8,...]
#                  [--record-dirs D1:D2] [--proof-report FILE] [--linux-summary FILE] [--out DIR]
# Writes runs/gate/<ts>/{commit.txt,clone/,pass-N/,g13/,gate-summary.json}; exit 0 only if every gate is green.
#   - The clone gets its own .venv-ref (APFS clone of the shared one, then the clone's apply-refpatches.sh, so its
#     patches match the clone's applied.lock); the shared .venv-ref is never touched.
#   - G0.8 compares each replay with a record run only if one under --record-dirs has a session.jsonl equal to
#     the committed recording (default the clone's recordings/record-runs and recordings/private/record-runs, kept
#     by scripts/harness/record_runs.py); without one G0.8 is at best "incomplete".
#   - --proof reruns the refpatch proofs (G0.10) in the clone, one process per patch; otherwise --proof-report
#     (default runs/refpatch-proof/report.json of this worktree) is checked.
#   - --private adds F01 (corpus/private/family, recordings/private/family, copied from this worktree, gitignored).
# No upstream, no key: every run is a replay or exact-mock.
set -euo pipefail
src=$(cd "$(dirname "$0")/../.." && pwd)
cd "$src"
unset OPENROUTER_API_KEY || true

twice=0 private=0 proof=0 jobs=8 runs=10 gates=all out=
record_dirs='' proof_report=$src/runs/refpatch-proof/report.json linux_summary=
while [ $# -gt 0 ]; do
	case $1 in
	--twice) twice=1; shift; continue ;;
	--private) private=1; shift; continue ;;
	--proof) proof=1; shift; continue ;;
	--jobs) jobs=$2 ;;
	--runs) runs=$2 ;;
	--gates) gates=$2 ;;
	--record-dirs) record_dirs=$2 ;;
	--proof-report) proof_report=$2 ;;
	--linux-summary) linux_summary=$2 ;;
	--out) out=$2 ;;
	*) sed -n '2,14p' "$0" >&2; exit 2 ;;
	esac
	shift 2
done
want() { [ "$gates" = all ] || case ",$gates," in *",$1,"*) return 0 ;; *) return 1 ;; esac; }
log() { printf '%s  %s\n' "$(date -u +%H:%M:%S)" "$*" >&2; }
# run NAME DIR CMD...: CMD's output to DIR/NAME.log, its exit code to DIR/NAME.rc; never aborts the gate.
run() {
	local name=$1 dir=$2
	shift 2
	log "$name"
	set +e
	"$@" >"$dir/$name.log" 2>&1
	echo $? >"$dir/$name.rc"
	set -e
}

gate=${out:-$src/runs/gate/$(date -u +%Y%m%dT%H%M%SZ)}
mkdir -p "$gate"
gate=$(cd "$gate" && pwd)
clone=$gate/clone
log "gate dir $gate"
record_dirs=${record_dirs:-$clone/recordings/record-runs:$clone/recordings/private/record-runs}

# --- clean clone and its environment ---------------------------------------------------------------------
git clone -q "$src" "$clone"
git -C "$clone" rev-parse HEAD >"$gate/commit.txt"
git -C "$clone" submodule init -q
git -C "$clone" config submodule.reference.url "$src/reference"
git -C "$clone" -c protocol.file.allow=always submodule update -q --reference "$src/reference" reference
cp -cR "$src/.venv-ref" "$clone/.venv-ref" 2>/dev/null || cp -R "$src/.venv-ref" "$clone/.venv-ref"
(cd "$clone" && scripts/harness/apply-refpatches.sh) >"$gate/apply-refpatches.log" 2>&1
mkdir -p "$clone/runs"
[ ! -d "$src/runs/cache/flashrank" ] || cp -cR "$src/runs/cache" "$clone/runs/cache"
[ -n "${HSRUN_FAKETIME_LIB:-}" ] || HSRUN_FAKETIME_LIB=$(cd "$clone" && scripts/harness/build-faketime.sh)
export HSRUN_FAKETIME_LIB
log "libfaketime $HSRUN_FAKETIME_LIB"
if [ $private = 1 ]; then
	cp -cR "$src/corpus/private" "$clone/corpus/private"
	cp -cR "$src/recordings/private" "$clone/recordings/private"
fi
(cd "$clone" && go build -o "$gate/bin/" ./cmd/hsrun ./cmd/hsdump ./cmd/hsreplay ./cmd/hsclockprobe)
hsrun=$gate/bin/hsrun
ref_py=$clone/.venv-ref/bin/python
scen=$(cd "$clone/recordings" && find synthetic locomo -mindepth 1 -maxdepth 1 -type d -name '[SL][0-9]*' \
	-exec test -f {}/session.jsonl \; -print | sed 's|.*/||' | sort | paste -sd, -)
log "scenarios: $scen"

# --- refpatch proofs (G0.10), once, before the passes -----------------------------------------------------
if [ $proof = 1 ] && want G0.10; then
	pdir=$gate/proof
	mkdir -p "$pdir"
	pids=()
	# 01-03, 05, 06 on exact-mock; 04, 07, 08 replay the final recordings (their ties need real-LLM facts).
	# At most --jobs proofs at a time.
	for spec in "01=S13,S14,S19,S21b,S21g,S21h,L01" "02=S21g,S21h,L01" "03=L01,S13,S14,S19" \
		"05=harness/refpatch/proof/P05-reflect-tool-trace.yaml" "06=S14,S21h" "04=S12,S21p" "07=S21a,L01" "08=S21a,L01"; do
		nn=${spec%%=*}
		extra=()
		case $nn in 04 | 07 | 08) extra=(--recordings recordings) ;; esac
		if [ ${#pids[@]} -ge "$jobs" ]; then
			for p in "${pids[@]}"; do wait "$p" || true; done
			pids=()
		fi
		log "proof $nn"
		(cd "$clone" && python3 -I scripts/harness/refpatch_proof.py --patch "$spec" --hsrun "$hsrun" \
			--out "$pdir/p$nn" ${extra[@]+"${extra[@]}"}) >"$pdir/p$nn.log" 2>&1 &
		pids+=($!)
	done
	for p in "${pids[@]}"; do wait "$p" || true; done
	(cd "$clone" && python3 -I - "$pdir") <<'EOF'
import json, sys
from pathlib import Path
d = Path(sys.argv[1])
reps = [json.loads(f.read_text()) for f in sorted(d.glob("p*/report.json"))]
m = {"criterion": reps[0]["criterion"] if reps else None, "perturbations": reps[0]["perturbations"] if reps else {},
     "patches": sorted((p for r in reps for p in r["patches"]), key=lambda p: p["patch"]),
     "merged_from": sorted(str(f.parent.name) for f in d.glob("p*/report.json"))}
m["proven"] = len(m["patches"]) == len(list(Path("harness/refpatch").glob("[0-9][0-9]-*.patch"))) \
    and all(p["proven"] for p in m["patches"])
(d / "report.json").write_text(json.dumps(m, indent=2, sort_keys=True) + "\n")
print(json.dumps({p["patch"]: p["proven"] for p in m["patches"]}))
EOF
	proof_report=$pdir/report.json
fi

# --- one pass of G0.1-G0.12 -------------------------------------------------------------------------------
one_pass() {
	local P=$1
	mkdir -p "$P"
	cd "$clone"
	if want G0.1; then
		run g01-test "$P" go test -count=1 ./internal/clock/... ./internal/harness/... ./cmd/...
		run g01-fuzz "$P" go test ./internal/harness/replay -run '^$' -fuzz=FuzzEmbeddingRebatch -fuzztime=60s
	fi
	if want G0.2; then
		# The exact profile needs a proxy: replay of the H2 startup fixtures recorded by P0.19a (no upstream).
		cp -R "$clone/testdata/h2-fixtures" "$P/h2-fixtures"
		"$gate/bin/hsreplay" --listen 127.0.0.1:0 --root "$P/h2-fixtures" --corpus h2 --mode replay \
			--run-dir "$P/g02-proxy" >"$P/g02-proxy.log" 2>&1 &
		local ppid=$! url=
		for _ in 1 2 3 4 5 6 7 8 9 10; do
			url=$(sed -n 's|^hsreplay listening on \(http://[^ ]*\) .*|\1|p' "$P/g02-proxy.log")
			[ -z "$url" ] || break
			sleep 1
		done
		run g02 "$P" "$hsrun" check-clock --profile exact --server python --proxy "$url" \
			--out "../$(basename "$P")/g02-run"
		kill "$ppid" 2>/dev/null || true
		wait "$ppid" 2>/dev/null || true
	fi
	want G0.3 && run g03 "$P" scripts/harness/doctor.sh
	want G0.4 && run g04 "$P" "$ref_py" -I tools/prompts/extract.py --check \
		--steps harness/systest/hindsight_system_tests/steps.py
	want G0.5 && run g05 "$P" "$ref_py" -I tools/prompts/render_goldens.py --check
	want G0.6 && run g06 "$P" "$ref_py" -I tools/schemas/dump_schemas.py --check
	if want G0.7; then
		run g07-selftest "$P" "$ref_py" -I tools/pyoracle/selftest.py
		run g07-go "$P" go test -count=1 ./internal/harness/oracle
	fi
	if want G0.8 || want G0.11; then
		log "G0.8 replay"
		mkdir -p "$P/g08"
		local k=0 pids=() shard
		while [ $k -lt "$jobs" ]; do
			shard=$(echo "$scen" | tr ',' '\n' | awk -v k=$k -v n="$jobs" 'NR % n == k' | paste -sd, -)
			if [ -n "$shard" ]; then
				"$hsrun" run --profile exact --mode replay --recordings recordings --drop-pgdata --scenario "$shard" \
					--out "$P/g08/run/shard-$k" >"$P/g08/shard-$k.log" 2>&1 &
				pids+=($!)
			fi
			k=$((k + 1))
		done
		for p in "${pids[@]}"; do wait "$p" || true; done
		python3 -I "$src/scripts/harness/phase0_gate.py" records "$P/g08" "$clone" "$hsrun" \
			--record-dirs "$record_dirs"
	fi
	if want G0.9 || want G0.11; then
		log "G0.9 repeat x$runs"
		HSRUN_BIN=$hsrun scripts/harness/h6-repeat.sh --runs "$runs" --jobs "$jobs" --recordings recordings \
			--scenario "$scen" --out "$P/g09" >"$P/g09.log" 2>&1 || true
	fi
	if want G0.10; then
		log "G0.10 H7 (0 ms delay, S13,S14 x5)"
		"$hsrun" repeat --runs 5 --profile exact --mode replay --recordings recordings --llm-reply-delay 0 \
			--drop-pgdata --scenario S13,S14 --out "$P/g10-h7" >"$P/g10-h7.log" 2>&1 || true
		run g10-reasons "$P" go test -count=1 ./internal/harness/dump -run TestReasonsPresent
	fi
	want G0.12 && run g12 "$P" scripts/harness/check-baselines.sh --json "$P/g12.json"
	if [ $private = 1 ]; then
		log "private F01: replay and repeat x$runs"
		mkdir -p "$P/private"
		"$hsrun" run --profile exact --mode replay --recordings recordings --drop-pgdata \
			--scenario corpus/private/family/rebuild.yaml --out "$P/private/g08/run" >"$P/private/g08.log" 2>&1 || true
		python3 -I "$src/scripts/harness/phase0_gate.py" records "$P/private/g08" "$clone" "$hsrun" \
			--record-dirs "$record_dirs"
		"$hsrun" repeat --runs "$runs" --profile exact --mode replay --recordings recordings --drop-pgdata \
			--scenario corpus/private/family/rebuild.yaml --out "$P/private/g09" >"$P/private/g09.log" 2>&1 || true
	fi
	cd "$src"
	python3 -I "$src/scripts/harness/phase0_gate.py" pass "$P" "$clone" --proof "$proof_report"
}

one_pass "$gate/pass-1"
if [ $twice = 1 ]; then
	one_pass "$gate/pass-2"
	log "G0.13"
	mkdir -p "$gate/g13"
	for d in "$gate"/pass-1/g08/run/shard-*/*/ "$gate"/pass-1/private/g08/run/*/; do
		[ -f "$d/run.json" ] || continue
		name=$(basename "$d")
		other=$(find "$gate/pass-2/g08/run" "$gate/pass-2/private/g08/run" -mindepth 1 -maxdepth 2 -type d \
			-name "$name" 2>/dev/null | head -1 || true)
		[ -n "$other" ] || continue
		(cd "$clone" && "$hsrun" compare --out "$gate/g13/$name.json" "$d" "$other" >/dev/null 2>&1) || true
	done
fi
set +e
python3 -I "$src/scripts/harness/phase0_gate.py" final "$gate" ${linux_summary:+--linux "$linux_summary"}
rc=$?
log "summary: $gate/gate-summary.json (rc $rc)"
exit $rc
