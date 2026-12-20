#!/usr/bin/env bash
# The platform-sensitive subset of the gates, on public inputs only, for .github/workflows/linux-platform.yml.
# Each part runs its steps to the end and fails if one step failed.
#   scripts/harness/linux-platform.sh http|recall|replay-p5a|replay-p5b|replay-p4|fleet-oracle [--out DIR]
#   http          phase-1 httpdiff corpora (make gate-http gate-spec gate-http-hs gate-auth); G5.5 and G5.8
#   recall        public-noindex snapshot built on this platform; the G3-A oracles at small N; scripts/p3/gate.sh
#                 public G3-D-E1 and G3-E (Python vs Go recall on that snapshot)
#   replay-p5a    G5.3: R01..R21 S20 N02, R10 recorded again on linux (phase5a.platform.tsv)
#   replay-p5b    G5.4: M01..M16 N03, M05 recorded again on linux (phase5a.platform.tsv)
#   replay-p4     G4.5: the queue, consolidation and plus-consolidation replay sets, C07 recorded again on linux
#                 (phase4-replay.platform.tsv)
#   fleet-oracle  R-hybrid-ported on a few scenarios; the oracles of phases 1, 4 and 5 at small N
# Output: DIR (default runs/linux-platform/<part>)/<step>.log and steps.tsv; a table in $GITHUB_STEP_SUMMARY if set.
set -uo pipefail
root=$(cd "$(dirname "$0")/../.." && pwd)
cd "$root" || exit 1

part=${1:-}
case $part in
http | recall | replay-p5a | replay-p5b | replay-p4 | fleet-oracle) ;;
*)
	echo "usage: scripts/harness/linux-platform.sh http|recall|replay-p5a|replay-p5b|replay-p4|fleet-oracle [--out DIR]" >&2
	exit 2 ;;
esac
shift
out=runs/linux-platform/$part
while [ $# -gt 0 ]; do
	case $1 in
	--out) out=$2; shift ;;
	*) echo "linux-platform: unknown argument $1" >&2; exit 2 ;;
	esac
	shift
done
/bin/rm -rf "${out:?}"
mkdir -p "$out"
export HS_NO_CACHE=1
failed=0
: >"$out/steps.tsv"

# detail <log>: the verdicts of phase5.sh or scripts/p3/gate.sh, the oracle or httpdiff totals, else the last line.
detail() {
	if grep -qE '^phase5: pass 1: G[0-9.]+ +(pass|fail) ' "$1"; then
		sed -nE 's/^phase5: pass 1: (G[0-9.]+) +(pass|fail) +(.*) \([0-9]+s\)$/\1 \2: \3/p' "$1" | awk 'NR > 1 {printf " / "} {printf "%s", $0}' | cut -c1-600
	elif grep -qE '^gate: G3-[A-Za-z0-9-]+ +(pass|fail) ' "$1"; then
		sed -nE 's/^gate: (G3-[A-Za-z0-9-]+) +(pass|fail) +(.*)$/\1 \2: \3/p' "$1" | awk 'NR > 1 {printf " / "} {printf "%s", $0}' | cut -c1-600
	elif grep -qE '[0-9]+ cases, [0-9]+ mismatches' "$1"; then
		printf '%s packages ok; ' "$(grep -cE '^ok ' "$1")"
		grep -E '[0-9]+ cases, [0-9]+ mismatches' "$1" | sed -E 's/.*(deviation).*[^0-9]([0-9]+) cases, ([0-9]+) mismatches.*/D \2 \3/; s/^[^D].*[^0-9]([0-9]+) cases, ([0-9]+) mismatches.*/S \1 \2/' |
			awk '{n++; if ($1 == "D") d += $3; else m += $3} END {printf "%d oracle runs, %d mismatches", n, m; if (d) printf " (%d more in buckets a deviation row accepts)", d}'
	elif grep -qE '^httpdiff: [0-9]+ requests' "$1"; then
		awk '/^httpdiff: [0-9]+ requests/ {n++; r += $2; d += $4} END {printf "httpdiff: %d runs, %d requests, %d differing", n, r, d}' "$1"
	else
		grep -v '^[[:space:]]*$' "$1" | tail -1 | tr '\t' ' ' | cut -c1-300
	fi
}

# step <name> <command...>: the command's output goes to <name>.log; one row per step in steps.tsv.
step() {
	local name=$1 start st status
	shift
	start=$(date +%s)
	echo "linux-platform: $part: $name started $(date -u '+%H:%M:%S')"
	"$@" >"$out/$name.log" 2>&1
	st=$?
	status=pass
	[ $st -eq 0 ] || { status=fail; failed=1; }
	printf '%s\t%s\t%s\t%s\n' "$name" "$status" $(($(date +%s) - start)) "$(detail "$out/$name.log")" >>"$out/steps.tsv"
	printf 'linux-platform: %s: %-14s %s (%ss) %s\n' "$part" "$name" $status $(($(date +%s) - start)) "$(tail -1 "$out/steps.tsv" | cut -f4)"
	[ $st -eq 0 ] || tail -40 "$out/$name.log"
}

# The recall snapshot is not in git (P3.7): build public-noindex here. Its rows, scenarios and vector indexes must
# equal the lock; its hashes may not: pg_dump writes a timestamp, and semantic link weights carry pgvector's float32
# last bits (H-31). The working tree's lock takes the new hashes for this run.
snapshot() {
	local lock=testdata/recall/fixtures/snapshots.lock
	bin=$(scripts/harness/build.sh) || return 1
	"$bin/hsrun" snapshot build --name public-noindex --out "$out/snapshot" --cross-platform || return 1
	if ! diff <(git show "HEAD:$lock" | jq -S '.snapshots["public-noindex"] | del(.dump_sha256, .bytes, .hsdump_sha256)') \
		<(jq -S '.snapshots["public-noindex"] | del(.dump_sha256, .bytes, .hsdump_sha256)' "$lock"); then
		echo "public-noindex built on $(uname -sm) differs from $lock in rows, scenarios or indexes"
		return 1
	fi
	/bin/rm -rf "${out:?}/snapshot"
	echo "public-noindex: $(jq -r '.snapshots["public-noindex"].rows.memory_units' "$lock") memory units, rows as in the lock"
}

# The Mac gates' reference hashes str with siphash13; uv's aarch64 build uses fnv (H-67).
platform() {
	scripts/harness/build-faketime.sh || return 1
	uname -sm
	sed -n 's/^PRETTY_NAME=//p' /etc/os-release
	ldd --version | sed -n 1p
	~/.pg0/installation/18.7.0/bin/postgres --version
	.venv-ref/bin/python -I -c 'import sys, platform; print(sys.version.split()[0], sys.hash_info.algorithm, platform.libc_ver())'
	[ "$(.venv-ref/bin/python -I -c 'import sys; print(sys.hash_info.algorithm)')" = siphash13 ]
}

hybrid_ports() {
	scripts/gate/hybrid.sh --only R01,R04,R13,R15,R29,D01 --out "$out/hybrid"
}

step platform platform
case $part in
http)
	step p1-http make gate-http HTTP_OUT="$out/httpdiff"
	step p1-spec make gate-spec HTTP_OUT="$out/httpdiff"
	step p1-http-hs make gate-http-hs HTTP_OUT="$out/httpdiff"
	step p1-auth make gate-auth HTTP_OUT="$out/httpdiff"
	step p5-G5.5-G5.8 scripts/gates/phase5.sh --only G5.5,G5.8 --out "$out/p5"
	;;
recall)
	step snapshot snapshot
	step p3-G3-A env HS_ORACLE=1 HS_ORACLE_CASES=2000 HS_SNAPSHOT=public-noindex go test ./internal/recall/... \
		./internal/tags/... ./internal/temporal/... ./internal/pyfmt/... -run TestOracle -count=1 -v
	step p3-G3-D-E1-G3-E scripts/p3/gate.sh public --only G3-D-E1,G3-E --out "$out/p3"
	;;
replay-p5a) step p5-G5.3 scripts/gates/phase5.sh --only G5.3 --keep --out "$out/p5" ;;
replay-p5b) step p5-G5.4 scripts/gates/phase5.sh --only G5.4 --out "$out/p5" ;;
replay-p4) step p4-G4.5 scripts/gates/phase4-replay.sh --sets queue,consolidation,plus-consolidation --out "$out/replay" ;;
fleet-oracle)
	step hybrid-ported hybrid_ports
	step p1-oracle make test-oracle ORACLE_N=2000
	step p4-fuzz scripts/gates/phase4-fuzz.sh --cases 2000
	step p5-G5.2 scripts/gates/phase5.sh --only G5.2 --oracle-n 1000 --out "$out/p5"
	;;
esac

if [ -n "${GITHUB_STEP_SUMMARY:-}" ]; then
	{
		echo "### $part"
		echo
		echo "| step | status | seconds | last line |"
		echo "|---|---|---|---|"
		awk -F'\t' '{gsub(/\|/, "\\|", $4); printf "| %s | %s | %s | %s |\n", $1, $2, $3, $4}' "$out/steps.tsv"
	} >>"$GITHUB_STEP_SUMMARY"
fi
exit $failed
