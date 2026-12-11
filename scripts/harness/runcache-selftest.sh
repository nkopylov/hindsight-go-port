#!/usr/bin/env bash
# Self-test of the Python result cache (INF.2, hsrun run/repeat --cache):
#   1. ten Python runs across corpora and modes (MockLLM record, hsfakellm record, replay of
#      recordings and of cassettes; repeat --runs 2 and run): fresh (stores), again (must hit and
#      restore every artefact byte for byte, report.json equal up to the output path), and with
#      --cache-verify 1 (a fresh run must equal the cached one);
#   2. key sensitivity on a scratch copy of the inputs: its key equals the repository's, and a scenario
#      byte, a recording byte, a profile variable or the refpatch lock each changes it (reverted: back);
#   3. --no-cache and HS_NO_CACHE=1 bypass, a failed run is not stored, and an entry whose content was
#      altered (consistently in both runs) is served without --cache-verify but fails it and is deleted;
#   4. recall-compare --self (case 11, 40 rows of the public corpus): fresh, hit, --cache-verify 1;
#   5. Go and hybrid runs (INF.4, cases g1-g3, h1; h1 replays case 5's fixtures): fresh, hit byte for byte,
#      --cache-verify 1; the key follows the hindsight-api bytes (go) and the hsfront bytes (hybrid only),
#      and a go run without --go-bin is not cached.
#
#   scripts/harness/runcache-selftest.sh [--only 1,4,11,g1,h1,...] [--keep]
#
# HSRUN=<binary> tests a copy of that binary instead of a fresh build; HS_BIN_DIR=<dir> takes hsrun,
# hindsight-api and hsfront from there. Output and its own cache in runs/runcache-selftest/, removed on
# success unless --keep. Run it under scripts/harness/heavy.sh.
set -uo pipefail

root=$(cd "$(dirname "$0")/../.." && pwd)
cd "$root" || exit 1

only=''
keep=0
while [ $# -gt 0 ]; do
	case "$1" in
	--only) only=",$2,"; shift ;;
	--keep) keep=1 ;;
	*) echo "runcache-selftest: unknown argument $1" >&2; exit 2 ;;
	esac
	shift
done

work=$root/runs/runcache-selftest
cache=$work/cache
/bin/rm -rf "$work"
mkdir -p "$work/bin"
hsrun=$work/bin/hsrun
if [ -n "${HS_BIN_DIR:-}" ]; then
	cp "$HS_BIN_DIR/hsrun" "$HS_BIN_DIR/hindsight-api" "$HS_BIN_DIR/hsfront" "$work/bin/" || exit 1
elif [ -n "${HSRUN:-}" ]; then
	cp "$HSRUN" "$hsrun" || exit 1
else
	go build -buildvcs=false -o "$hsrun" ./cmd/hsrun || exit 1
fi
if [ ! -x "$work/bin/hindsight-api" ] && { [ -z "$only" ] || [[ $only == *,[gh]* ]]; }; then
	go build -buildvcs=false -o "$work/bin/hindsight-api" ./cmd/hindsight-api || exit 1
	go build -buildvcs=false -o "$work/bin/hsfront" ./cmd/hsfront || exit 1
fi

failed=0
ok() { printf 'ok   %s\n' "$1"; }
bad() { printf 'FAIL %s\n' "$1"; failed=$((failed + 1)); }

# id | command | profile | scenario | extra flags
cases=(
	"1|repeat|exact-retain-mock|R01-short-en-sync|"
	"2|repeat|exact-retain-mock|R09-json-dialogue-short-sync|"
	"3|repeat|exact-retain|R02-short-ru|--mode replay --recordings recordings"
	"4|repeat|exact-retain|R03-short-de-sync|--mode replay --recordings recordings"
	"5|repeat|hybrid-gate|R05-multichunk-de-sync|"
	"6|repeat|hybrid-gate|D01-hermes-hybrid-session|"
	"7|run|exact|S12-en|--mode replay --recordings recordings"
	"8|run|exact|S20-reflect|--mode replay --recordings recordings"
	"9|run|exact|R01-low-observations|--mode replay --recordings testdata/cassettes"
	"10|run|exact|N02-reflect-mm-directives|--mode replay --recordings testdata/cassettes"
)

# hs <id> <out> [flags...]: the case's hsrun command into <out>, output in <out>.log; exit status passes.
hs() {
	local id=$1 out=$2 c cmd prof scen extra
	shift 2
	for c in "${cases[@]}"; do
		[ "${c%%|*}" = "$id" ] && break
	done
	IFS='|' read -r _ cmd prof scen extra <<<"$c"
	local args=("$cmd")
	[ "$cmd" = repeat ] && args+=(--runs 2)
	# shellcheck disable=SC2206
	[ -n "$extra" ] && args+=($extra)
	"$hsrun" "${args[@]}" --server python --profile "$prof" --drop-pgdata --scenario "$scen" --out "$out" "$@" >"$out.log" 2>&1
}

entries() { find "$cache" -name '*.tar.gz' 2>/dev/null | wc -l | tr -d ' '; }

for c in "${cases[@]}"; do
	id=${c%%|*}
	[ -z "$only" ] || [[ $only == *",$id,"* ]] || continue
	name=$(cut -d'|' -f4 <<<"$c")
	f=$work/fresh/$id h=$work/hit/$id v=$work/verify/$id
	mkdir -p "$work/fresh" "$work/hit" "$work/verify"
	t0=$(date +%s)
	if ! hs "$id" "$f" --cache "$cache" || ! grep -q '^cache: stored' "$f.log"; then
		bad "$id $name: fresh run failed or not stored (log $f.log)"
		continue
	fi
	t1=$(date +%s)
	if ! hs "$id" "$h" --cache "$cache" || ! grep -q '^cache: hit' "$h.log"; then
		bad "$id $name: second run not a hit (log $h.log)"
		continue
	fi
	t2=$(date +%s)
	if ! diff -r -x report.json "$f" "$h" >"$h.diff" 2>&1; then
		bad "$id $name: restored artefacts differ from the fresh run ($h.diff)"
		continue
	fi
	if ! diff <(sed "s|$f|OUT|g" "$f/report.json") <(sed "s|$h|OUT|g" "$h/report.json") >>"$h.diff" 2>&1; then
		bad "$id $name: report.json differs beyond the output path ($h.diff)"
		continue
	fi
	ok "$id $name: hit restores $(find "$h" -type f | wc -l | tr -d ' ') files byte for byte (fresh $((t1 - t0)) s, hit $((t2 - t1)) s)"
	if hs "$id" "$v" --cache "$cache" --cache-verify 1 && grep -q 'fresh run equals the cached one' "$v.log"; then
		ok "$id $name: --cache-verify 1 equal"
	else
		bad "$id $name: --cache-verify failed (log $v.log)"
	fi
done

# key sensitivity on a scratch root holding copies of the inputs of case 3
sr=$work/root
mkdir -p "$sr/harness" "$sr/corpus/retain" "$sr/recordings/retain" "$sr/runs/cache"
cp go.mod "$sr/"
cp -Rp harness/profiles harness/dump harness/sql harness/pg harness/devstub harness/refpatch harness/faketime "$sr/harness/"
cp -Rp corpus/sdk-bodies "$sr/corpus/"
cp -p corpus/retain/R02-short-ru.yaml "$sr/corpus/retain/"
cp -Rp recordings/retain/R02-short-ru recordings/retain/_startup "$sr/recordings/retain/"
cp -Rp runs/cache/flashrank runs/cache/faketime "$sr/runs/cache/"
keyargs=(repeat --runs 2 --server python --profile exact-retain --mode replay --recordings recordings --drop-pgdata
	--scenario R02-short-ru --out "$work/k" --cache-key)
key() {
	(cd "$1" && HSRUN_REF_PY=$root/.venv-ref/bin/python "$hsrun" "${keyargs[@]}" 2>"$work/key.err" | jq -r .key)
}
repo=$(key "$root")
base=$(key "$sr")
if [ -n "$repo" ] && [ "$repo" != null ] && [ "$repo" = "$base" ]; then
	ok "key of a copy of the inputs equals the repository's ($base)"
else
	bad "key of the copy $base, repository $repo ($work/key.err)"
fi
emb=$(find "$sr/recordings/retain/R02-short-ru" -name '*.json' -type f | sort | head -1)
for m in "scenario byte|$sr/corpus/retain/R02-short-ru.yaml|# selftest" \
	"recording byte|$emb| " \
	"profile variable|$sr/harness/profiles/exact-retain.env|HINDSIGHT_API_RUNCACHE_SELFTEST=1" \
	"refpatch lock|$sr/harness/refpatch/applied.lock|# selftest"; do
	IFS='|' read -r what file text <<<"$m"
	cp -p "$file" "$work/saved"
	printf '%s\n' "$text" >>"$file"
	changed=$(key "$sr")
	cp -p "$work/saved" "$file"
	back=$(key "$sr")
	if [ -n "$changed" ] && [ "$changed" != null ] && [ "$changed" != "$base" ] && [ "$back" = "$base" ]; then
		ok "a changed $what changes the key; reverted, the key is back"
	else
		bad "$what: base $base, changed $changed, reverted $back"
	fi
done

# bypasses, failures, tampering (need case 1's entry)
if [ -z "$only" ] || [[ $only == *",1,"* ]]; then
	n=$(entries)
	hs 1 "$work/nocache" --cache "$cache" --no-cache
	st=$?
	if [ $st -eq 0 ] && grep -q '^cache: off' "$work/nocache.log" && ! grep -q '^cache: \(hit\|stored\)' "$work/nocache.log"; then
		ok "--no-cache runs fresh and stores nothing"
	else
		bad "--no-cache (exit $st, log $work/nocache.log)"
	fi
	HS_NO_CACHE=1 hs 1 "$work/envoff" --cache "$cache"
	st=$?
	if [ $st -eq 0 ] && grep -q '^cache: off' "$work/envoff.log" && ! grep -q '^cache: \(hit\|stored\)' "$work/envoff.log"; then
		ok "HS_NO_CACHE=1 runs fresh and stores nothing"
	else
		bad "HS_NO_CACHE=1 (exit $st, log $work/envoff.log)"
	fi
	if ! "$hsrun" repeat --runs 2 --server python --profile exact-retain-mock --mode replay --drop-pgdata --scenario R01-short-en-sync \
		--out "$work/failing" --cache "$cache" >"$work/failing.log" 2>&1 && ! grep -q '^cache: stored' "$work/failing.log" && [ "$(entries)" = "$n" ]; then
		ok "a failed run (replay without fixtures: misses) is not stored"
	else
		bad "failed run stored or passed (log $work/failing.log)"
	fi

	key1=$(sed -n 's/^cache: stored //p' "$work/fresh/1.log")
	entry=$(find "$cache" -name "$key1.tar.gz")
	tmp=$work/tamper
	mkdir -p "$tmp"
	if [ -n "$entry" ] && tar -xzf "$entry" -C "$tmp"; then
		for r in run-01 run-02; do
			mu=$tmp/out/$r/R01-short-en-sync/final-dump/memory_units.jsonl
			sed '$ s/"context":"/"context":"altered /' "$mu" >"$mu.new" && mv "$mu.new" "$mu"
		done
		(cd "$tmp" && COPYFILE_DISABLE=1 tar --no-xattrs --no-mac-metadata -czf "$entry" meta.json out)
		hs 1 "$work/tampered" --cache "$cache"
		st=$?
		hs 1 "$work/tampered-v" --cache "$cache" --cache-verify 1
		stv=$?
		if [ $st -eq 0 ] && grep -q '^cache: hit' "$work/tampered.log" && [ $stv -ne 0 ] &&
			grep -q 'cache-verify: entry .* deleted' "$work/tampered-v.log" && [ ! -e "$entry" ]; then
			ok "an altered entry is served without --cache-verify, fails it and is deleted"
		else
			bad "tampered entry: plain exit $st, verify exit $stv (logs $work/tampered.log, $work/tampered-v.log)"
		fi
	else
		bad "no entry of case 1 to tamper with"
	fi
fi

if [ -z "$only" ] || [[ $only == *",11,"* ]]; then
	rc() {
		"$hsrun" recall-compare --self --profile recall-E1 --snapshot public-noindex --limit 40 --out "$work/rc-$1" \
			--run-cache "$cache" "${@:2}" >"$work/rc-$1.log" 2>&1
	}
	if ! rc fresh || ! grep -q '^cache: stored' "$work/rc-fresh.log"; then
		bad "11 recall-compare --self: fresh run failed or not stored (log $work/rc-fresh.log)"
	elif ! rc hit || ! grep -q '^cache: hit' "$work/rc-hit.log" ||
		! diff -r -x postgres-sql.json "$work/rc-fresh" "$work/rc-hit" >"$work/rc-hit.diff" 2>&1; then
		bad "11 recall-compare --self: no hit or restored files differ (log $work/rc-hit.log, $work/rc-hit.diff)"
	else
		ok "11 recall-compare --self: hit restores $(find "$work/rc-hit" -type f | wc -l | tr -d ' ') files byte for byte"
		if rc verify --cache-verify 1 && grep -q 'fresh run equals the cached one' "$work/rc-verify.log"; then
			ok "11 recall-compare --self: --cache-verify 1 equal"
		else
			bad "11 recall-compare --self: --cache-verify failed (log $work/rc-verify.log)"
		fi
	fi
fi

# Go and hybrid runs: id | server | profile | scenario | extra flags (FIX5: case 5's fixtures)
gcases=(
	"g1|go|exact-retain-mock|R01-short-en-sync|"
	"g2|go|exact-retain|R02-short-ru|--mode replay --recordings recordings"
	"g3|go|exact|R01-low-observations|--mode replay --recordings testdata/cassettes"
	"h1|hybrid|hybrid-gate|R05-multichunk-de-sync|--mode replay --recordings FIX5"
)
# gs <case> <out> [flags...]: the Go or hybrid case into <out>, output in <out>.log; exit status passes.
gs() {
	local c=$1 out=$2 server prof scen extra
	shift 2
	IFS='|' read -r _ server prof scen extra <<<"$c"
	extra=${extra//FIX5/$work/fresh/5/fixtures}
	local args=(run --server "$server" --profile "$prof" --drop-pgdata --scenario "$scen" --out "$out")
	# shellcheck disable=SC2206
	[ -n "$extra" ] && args+=($extra)
	[ "${GS_NO_GOBIN:-0}" = 1 ] || args+=(--go-bin "${GS_API:-$work/bin/hindsight-api}")
	[ "$server" = hybrid ] && args+=(--front-bin "${GS_FRONT:-$work/bin/hsfront}")
	"$hsrun" "${args[@]}" "$@" >"$out.log" 2>&1
}
gkey() { GS_API=${2:-} GS_FRONT=${3:-} gs "$1" "$work/gk" --cache "$cache" --cache-key && jq -r .key "$work/gk.log"; }

for c in "${gcases[@]}"; do
	id=${c%%|*}
	[ -z "$only" ] || [[ $only == *",$id,"* ]] || continue
	name=$(cut -d'|' -f4 <<<"$c")
	if [[ $c == *FIX5* ]] && [ ! -d "$work/fresh/5/fixtures" ]; then
		bad "$id $name: needs case 5's fixtures (run with case 5)"
		continue
	fi
	f=$work/fresh/$id h=$work/hit/$id v=$work/verify/$id
	mkdir -p "$work/fresh" "$work/hit" "$work/verify"
	t0=$(date +%s)
	if ! gs "$c" "$f" --cache "$cache" || ! grep -q '^cache: stored' "$f.log"; then
		bad "$id $name: fresh run failed or not stored (log $f.log)"
		continue
	fi
	t1=$(date +%s)
	if ! gs "$c" "$h" --cache "$cache" || ! grep -q '^cache: hit' "$h.log"; then
		bad "$id $name: second run not a hit (log $h.log)"
		continue
	fi
	t2=$(date +%s)
	if ! diff -r -x report.json "$f" "$h" >"$h.diff" 2>&1 ||
		! diff <(sed "s|$f|OUT|g" "$f/report.json") <(sed "s|$h|OUT|g" "$h/report.json") >>"$h.diff" 2>&1; then
		bad "$id $name: restored artefacts differ from the fresh run ($h.diff)"
		continue
	fi
	ok "$id $name: hit restores $(find "$h" -type f | wc -l | tr -d ' ') files byte for byte (fresh $((t1 - t0)) s, hit $((t2 - t1)) s)"
	if gs "$c" "$v" --cache "$cache" --cache-verify 1 && grep -q 'fresh run equals the cached one' "$v.log"; then
		ok "$id $name: --cache-verify 1 equal"
	else
		bad "$id $name: --cache-verify failed (log $v.log)"
	fi
done

if [ -z "$only" ] || [[ $only == *,[gh]* ]]; then
	g2=${gcases[1]}
	h1=${gcases[3]}
	cp -p "$work/bin/hindsight-api" "$work/api-copy"
	cp -p "$work/bin/hsfront" "$work/front-copy"
	gbase=$(gkey "$g2" "$work/api-copy")
	if [ -n "$gbase" ] && [ "$gbase" = "$(gkey "$g2")" ]; then
		ok "go key: a copy of hindsight-api keys like the original ($gbase)"
	else
		bad "go key differs for a byte-identical copy ($work/gk.log)"
	fi
	printf ' ' >>"$work/api-copy"
	gchanged=$(gkey "$g2" "$work/api-copy")
	cp -p "$work/bin/hindsight-api" "$work/api-copy"
	if [ -n "$gchanged" ] && [ "$gchanged" != "$gbase" ] && [ "$(gkey "$g2" "$work/api-copy")" = "$gbase" ]; then
		ok "go key: a changed hindsight-api byte changes the key; reverted, the key is back"
	else
		bad "go key: hindsight-api change $gchanged vs $gbase"
	fi
	hbase=$(gkey "$h1" "" "$work/front-copy")
	printf ' ' >>"$work/front-copy"
	hchanged=$(gkey "$h1" "" "$work/front-copy")
	if [ -n "$hbase" ] && [ -n "$hchanged" ] && [ "$hbase" != "$hchanged" ]; then
		ok "hybrid key: a changed hsfront byte changes the key"
	else
		bad "hybrid key ignores hsfront ($hbase, $hchanged)"
	fi
	if ! GS_NO_GOBIN=1 gs "$g2" "$work/nogobin" --cache "$cache" --cache-key && grep -q 'cache: not used: --server go without --go-bin' "$work/nogobin.log"; then
		ok "a go run without --go-bin is not cached"
	else
		bad "go run without --go-bin ($work/nogobin.log)"
	fi
fi

echo "runcache-selftest: $(entries) entries, $(du -sh "$cache" 2>/dev/null | cut -f1) in $cache"
if [ "$failed" -eq 0 ]; then
	echo "runcache-selftest: all checks passed"
	[ "$keep" -eq 1 ] || /bin/rm -rf "$work"
	exit 0
fi
echo "runcache-selftest: $failed checks failed (kept $work)"
exit 1
