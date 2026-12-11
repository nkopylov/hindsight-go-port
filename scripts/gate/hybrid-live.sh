#!/usr/bin/env bash
# G6.D2 live smoke (DF.4, plan phase 6 §0.6, MAC-ONLY, paid): corpus/dogfood/D02-hermes-family-live on a
# restored copy of the familyclaw database (profile hybrid-live, hsrun --seed):
#   1. pure Python 1.3.0 recorded against OpenRouter under the shared spend cap;
#   2. the same recording replayed on the hybrid (hsfront -> Go, 501 -> Python, both workers): 0 misses and
#      a compare equal up to scripts/gate/hybrid.accepted.tsv;
#   3. the hybrid run live once (record mode, its own fixtures): structural checks only, since live answers
#      differ from run to run: every step answered, 0 failed operations, every LLM row a success with tokens,
#      new facts, entities and observations, every recall non-empty, the Go worker ran >= 1 retain, the
#      consolidations ran on Python, Go served the recalls.
# Prints counts only (the copy is private). The key is read from $HS_OPENROUTER_ENV
# (default ~/.config/hindsight-go-port/openrouter.env) into the hsrun process of the paid steps only.
#
#   scripts/gate/hybrid-live.sh [--fetch] [--dump FILE] [--budget-usd 12.90] [--keep]
#     --fetch  take a fresh copy first (scripts/gate/familyclaw-copy.sh --fetch) and delete it at the end
set -uo pipefail

root=$(cd "$(dirname "$0")/../.." && pwd)
cd "$root" || exit 1

dump=''
fetch=0
keep=0
budget=12.90
while [ $# -gt 0 ]; do
	case "$1" in
	--fetch) fetch=1 ;;
	--dump) dump=$2; shift ;;
	--budget-usd) budget=$2; shift ;;
	--keep) keep=1 ;;
	*) echo "hybrid-live: unknown argument $1" >&2; exit 2 ;;
	esac
	shift
done

scenario=D02-hermes-family-live
profile=hybrid-live
accepted=scripts/gate/hybrid.accepted.tsv
keyfile=${HS_OPENROUTER_ENV:-$HOME/.config/hindsight-go-port/openrouter.env}
ledger=$HOME/.config/hindsight-go-port/spend.json
out=$root/runs/hybrid-live
bin=$out/bin
fetched=''
heavy=$root/scripts/harness/heavy.sh

cleanup() {
	[ -z "$fetched" ] || /bin/rm -f "$fetched" "${fetched%.dump}.fingerprint"
	[ "$keep" -eq 1 ] || /bin/rm -rf "$out"
}
trap cleanup EXIT

fails=0
check() { # check NAME CONDITION DETAIL
	if eval "$2"; then echo "PASS $1: $3"; else
		echo "FAIL $1: $3"
		fails=$((fails + 1))
	fi
}

/bin/rm -rf "$out"
mkdir -p "$bin"
go build -o "$bin/" ./cmd/hsrun ./cmd/hindsight-api ./cmd/hsfront || exit 1
if [ "$fetch" -eq 1 ]; then
	before=$(ls corpus/private/familyclaw-*.dump 2>/dev/null)
	scripts/gate/familyclaw-copy.sh --fetch >"$out/fetch.log" 2>&1 || { echo "hybrid-live: fetch failed (log $out/fetch.log)" >&2; exit 1; }
	for f in corpus/private/familyclaw-*.dump; do
		grep -qxF "$f" <<<"$before" || fetched=$root/$f
	done
	grep -E '^familyclaw-copy: (fetched|rows)' "$out/fetch.log"
fi
if [ -z "$dump" ]; then
	for f in corpus/private/familyclaw-*.dump; do dump=$f; done
fi
[ -f "$dump" ] || { echo "hybrid-live: no archive (use --fetch)" >&2; exit 2; }
[ -f "$keyfile" ] || { echo "hybrid-live: no key file $keyfile" >&2; exit 2; }
echo "hybrid-live: archive $(basename "$dump")"

spent() { jq -r '.total_usd' "$ledger"; }
usd0=$(spent)

# paid <out> <server> <fixtures>: one record-mode run against OpenRouter with the key in its env only
paid() {
	# shellcheck disable=SC1090
	(set -a && . "$keyfile" && set +a && exec "$heavy" -- "$bin/hsrun" run --server "$2" --go-bin "$bin/hindsight-api" --front-bin "$bin/hsfront" \
		--profile "$profile" --mode record --upstream https://openrouter.ai/api/v1 --budget-usd "$budget" \
		--seed "$dump" --recordings "$3" --scenario "$scenario" --out "$1") >"$1.log" 2>&1
}

paid "$out/py" python "$out/fixtures-py"
check python-record "[ \$? = 0 ]" "pure Python recorded against OpenRouter (log runs/hybrid-live/py.log)"
usd1=$(spent)

"$heavy" -- "$bin/hsrun" run --server hybrid --go-bin "$bin/hindsight-api" --front-bin "$bin/hsfront" --profile "$profile" --mode replay \
	--seed "$dump" --recordings "$out/fixtures-py" --scenario "$scenario" --out "$out/replay" >"$out/replay.log" 2>&1
rc=$?
check hybrid-replay "[ $rc = 0 ]" "hybrid replayed the Python recording, $(jq -r '.misses' "$out/replay/$scenario/run.json") misses"
"$bin/hsrun" compare --out "$out/compare.json" "$out/py/$scenario" "$out/replay/$scenario" >/dev/null 2>&1
rules=$(grep -v '^#' "$accepted" | jq -R -s -c 'split("\n") | map(select(length > 0) | split("\t") | {id: .[0], what: .[1], step: .[2], line: .[3]})')
bad=$(jq -r --argjson rules "$rules" '
	.pairs[0].diffs // [] | .[] | . as $d | $d.lines[] | . as $l
	| select(([$rules[] | . as $r | select($r.what == $d.what and ($d.step | test($r.step)) and ($l | test($r.line)))] | length == 0)
		or ($d.step == "startup" and ($l | capture(": (?<a>[0-9]+) vs (?<b>[0-9]+)$") | (.b | tonumber) != 2 * (.a | tonumber))))
	| "\($d.step) [\($d.what)]"' "$out/compare.json")
check hybrid-equal "[ -s '$out/compare.json' ] && [ -z \"\$bad\" ]" \
	"Python vs hybrid replay: $(jq -r '[.pairs[0].diffs // [] | .[] | .lines | length] | add // 0' "$out/compare.json") difference lines, $(wc -l <<<"$bad" | awk -v b="$bad" '{print (b == "" ? 0 : $1)}') unaccepted"

paid "$out/live" hybrid "$out/fixtures-live"
check hybrid-live "[ \$? = 0 ]" "hybrid ran live against OpenRouter (log runs/hybrid-live/live.log)"
usd2=$(spent)

live=$out/live/$scenario
dumpd=$live/final-dump
# rows of the copy are dated before T0 ("T0-<seconds>" in hsdump); the session's are not
new_units() { jq -s --arg t "$1" '[.[] | select(.fact_type == $t and ((.created_at // "") | startswith("T0-") | not))] | length' "$dumpd/memory_units.jsonl"; }
steps_ok=$(jq '[.steps[] | select(.status != null and .status != 0 and (.status < 200 or .status > 299))] | length' "$live/run.json")
check steps "[ '$steps_ok' = 0 ]" "$(jq '.steps | length' "$live/run.json") steps, $steps_ok answered outside 2xx"
failed=$(jq '[.rows[] | select(.status == "failed") | .n] | add // 0' "$live/hybrid-workers.json")
check ops-failed "[ '$failed' = 0 ]" "$failed failed operations"
llm_bad=$(jq -s '[.[] | select(.status != "success" or ((.input_tokens // 0) <= 0))] | length' "$dumpd/llm_requests.jsonl")
check llm-rows "[ '$llm_bad' = 0 ]" "$(wc -l <"$dumpd/llm_requests.jsonl" | tr -d ' ') llm_requests rows, $llm_bad not a success with input tokens"
facts=$(( $(new_units world) + $(new_units experience) ))
obs=$(new_units observation)
check facts "[ '$facts' -gt 0 ]" "$facts new facts"
check observations "[ '$obs' -gt 0 ]" "$obs new observations"
ents=$(wc -l <"$dumpd/entities.jsonl" | tr -d ' ')
check entities "[ '$ents' -gt 0 ]" "$ents entities"
empty=0
recalls=0
for f in "$live"/steps/*-recall-*/exchange.json; do
	recalls=$((recalls + 1))
	[ "$(jq '.body.results | length' "$f")" -gt 0 ] || empty=$((empty + 1))
done
check recall "[ '$recalls' = 6 ] && [ '$empty' = 0 ]" "$recalls recalls, $empty empty"
gor=$(jq '[.rows[] | select(.worker == "go" and .operation_type == "retain" and .status == "completed") | .n] | add // 0' "$live/hybrid-workers.json")
check go-retain "[ '$gor' -gt 0 ]" "$gor retains executed by the Go worker"
gocons=$(jq '[.rows[] | select(.worker == "go" and .operation_type == "consolidation") | .n] | add // 0' "$live/hybrid-workers.json")
pycons=$(jq '[.rows[] | select(.worker == "python" and .operation_type == "consolidation" and .status == "completed") | .n] | add // 0' "$live/hybrid-workers.json")
check consolidation "[ '$gocons' = 0 ] && [ '$pycons' -gt 0 ]" "$pycons consolidations completed on Python, $gocons on Go"
gorecall=$(jq -s '[.[] | select(.route == "/v1/default/banks/{bank_id}/memories/recall" and .side == "go" and .status == 200)] | length' "$live/hsfront.jsonl")
check go-recall "[ '$gorecall' = 6 ]" "$gorecall of 6 recalls served by Go"
upstream=$(jq -s '[.[] | select(.source == "upstream")] | group_by(.endpoint) | map("\(.[0].endpoint) \(length)") | join(", ")' -r "$live/session.jsonl")
echo "info: upstream calls of the live hybrid run: $upstream"
echo "info: Go log: $(cat "$live"/go-*.log | grep -ci 'error') lines mentioning error"

awk -v a="$usd0" -v b="$usd1" -v c="$usd2" 'BEGIN {printf "hybrid-live: cost python record $%.4f, hybrid live $%.4f, total $%.4f; ledger now $%.4f\n", b - a, c - b, c - a, c}'
echo "hybrid-live: $fails failed"
[ "$fails" -eq 0 ]
