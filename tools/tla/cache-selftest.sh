#!/usr/bin/env bash
# shellcheck disable=SC2015 # ok never fails
# Self-test of the TLC result cache (INF.4): on three cfgs a cached run equals a fresh one (verdicts,
# check-expected exit code, json, log and traces byte for byte), --cache-verify passes, the key follows
# every input, the bypasses run fresh, an altered entry is caught, and the nightly set selects as
# documented. Private cache and output under runs/tlc-selftest/ (removed on success).
#
#   tools/tla/cache-selftest.sh [--cfg Q1n,Q8,Q9]
set -euo pipefail

root=$(cd "$(dirname "$0")/../.." && pwd)
cd "$root"
cfgs=Q1n,Q8,Q9
[ "${1:-}" = --cfg ] && cfgs=$2
work=runs/tlc-selftest
/bin/rm -rf "$work"
mkdir -p "$work"
export HS_TLCCACHE_DIR=$root/$work/cache TLC_WORKERS=${TLC_WORKERS:-2}
unset HS_NO_CACHE HS_CACHE_VERIFY HS_TLC_SKIP_NIGHTLY
run=tools/tla/run.sh
fails=0
ok() { echo "ok   $*"; }
bad() { echo "FAIL $*"; fails=$((fails + 1)); }
entries() { find "$HS_TLCCACHE_DIR" -name meta.json 2>/dev/null | wc -l | tr -d ' '; }
key() { "$run" --cfg "$1" --cache-key "${@:2}" | jq -r --arg c "$1" '.[$c].key'; }
IFS=, read -r -a names <<<"$cfgs"
n=${#names[@]}

t0=$(date +%s)
set +e
"$run" --cfg "$cfgs" --no-cache --check-expected tla/expected.json --out "$work/fresh" >"$work/fresh.txt" 2>&1
efresh=$?
t1=$(date +%s)
"$run" --cfg "$cfgs" --check-expected tla/expected.json --out "$work/cold" >"$work/cold.txt" 2>&1
ecold=$?
t2=$(date +%s)
"$run" --cfg "$cfgs" --check-expected tla/expected.json --out "$work/warm" >"$work/warm.txt" 2>&1
ewarm=$?
t3=$(date +%s)
set -e
echo "fresh (--no-cache) $((t1 - t0)) s exit $efresh; cold (store) $((t2 - t1)) s exit $ecold; warm (hit) $((t3 - t2)) s exit $ewarm"
[ "$(entries)" = "$n" ] && ok "cold run stored $n entries" || bad "cold run stored $(entries) entries, want $n"
[ "$ewarm" = "$efresh" ] && [ "$ecold" = "$efresh" ] && ok "check-expected exit code equal (fresh, cold, warm: $efresh)" || bad "exit codes fresh $efresh cold $ecold warm $ewarm"
[ "$(grep -c '(cached ' "$work/warm.txt")" = "$n" ] && ok "warm run served $n cfgs from the cache" || bad "warm run: $(grep -c '(cached ' "$work/warm.txt") cached lines"
for c in "${names[@]}"; do
	if cmp -s "$work/cold/$c.json" "$work/warm/$c.json" && cmp -s "$work/cold/$c.log" "$work/warm/$c.log"; then
		ok "$c: hit restores json and log byte for byte"
	else
		bad "$c: restored json or log differs"
	fi
	if [ "$(jq -cS .properties "$work/fresh/$c.json")" = "$(jq -cS .properties "$work/warm/$c.json")" ]; then
		ok "$c: cached verdicts equal the fresh run's: $(jq -cS .properties "$work/warm/$c.json")"
	else
		bad "$c: verdicts fresh $(jq -cS .properties "$work/fresh/$c.json") cached $(jq -cS .properties "$work/warm/$c.json")"
	fi
done
if diff -r "$work/cold/traces" "$work/warm/traces" >/dev/null 2>&1 || { [ ! -d "$work/cold/traces" ] && [ ! -d "$work/warm/traces" ]; }; then
	ok "traces restored byte for byte ($(find "$work/warm/traces" -type f 2>/dev/null | wc -l | tr -d ' ') files)"
else
	bad "traces differ"
fi
grep -v ' ok$' "$work/fresh.txt" | grep -E '^Q|^K' | sed 's/ [0-9.]*s:/:/; s/ (.*)$//' >"$work/fresh-lines.txt" || true
grep -v ' ok$' "$work/warm.txt" | grep -E '^Q|^K' | sed 's/ [0-9.]*s:/:/; s/ (.*)$//' >"$work/warm-lines.txt" || true
cmp -s "$work/fresh-lines.txt" "$work/warm-lines.txt" && ok "per-cfg verdict lines equal (timings and cache notes aside)" || bad "verdict lines differ"
diff <(grep -E '^[A-Z][A-Za-z0-9]*\.[A-Za-z]' "$work/fresh.txt") <(grep -E '^[A-Z][A-Za-z0-9]*\.[A-Za-z]' "$work/warm.txt") >/dev/null &&
	ok "check-expected lines equal" || bad "check-expected lines differ"

set +e
"$run" --cfg "$cfgs" --cache-verify "$n" --out "$work/verify" >"$work/verify.txt" 2>&1
ev=$?
set -e
[ "$ev" = 0 ] && [ "$(grep -c 'the fresh run equals the cached one' "$work/verify.txt")" = "$n" ] &&
	ok "--cache-verify $n: every fresh run equals its cached one" || bad "--cache-verify (exit $ev): $(cat "$work/verify.txt")"

HS_NO_CACHE=1 "$run" --cfg "${names[0]}" --out "$work/nocache-env" >"$work/nocache-env.txt" 2>&1
"$run" --cfg "${names[0]}" --no-cache --out "$work/nocache-flag" >"$work/nocache-flag.txt" 2>&1
if grep -q 'cache off' "$work/nocache-env.txt" && grep -q 'cache off' "$work/nocache-flag.txt" &&
	! grep -q '(cached\|(stored' "$work/nocache-env.txt" "$work/nocache-flag.txt"; then
	ok "HS_NO_CACHE=1 and --no-cache run TLC and store nothing"
else
	bad "bypass"
fi

c=${names[0]}
base=$(key "$c")
/bin/cp -R tla "$work/tla"
[ "$(key "$c" --tla-dir "$work/tla")" = "$base" ] && ok "key of a copy of tla/ equals the repository's (${base:0:12})" || bad "copy key differs"
check() { # check <description> <key>
	[ "$2" != "$base" ] && ok "$1 changes the key" || bad "$1 leaves the key"
}
cp "$work/tla/cfg/$c.cfg" "$work/cfg.bak"
echo '\* selftest' >>"$work/tla/cfg/$c.cfg"
check "a changed cfg byte" "$(key "$c" --tla-dir "$work/tla")"
cp "$work/cfg.bak" "$work/tla/cfg/$c.cfg"
spec=$(sed -n 's/^\\\* spec: *//p' "tla/cfg/$c.cfg" | head -1)
echo '\* selftest' >>"$work/tla/$spec.tla"
check "a changed spec byte ($spec.tla)" "$(key "$c" --tla-dir "$work/tla")"
cp "tla/$spec.tla" "$work/tla/$spec.tla"
printf '%s\n' '---- MODULE SelfTestInc ----' 'X == 1' '====' >"$work/tla/SelfTestInc.tla"
sed -i.bak "s/^EXTENDS \(.*\)$/EXTENDS \1, SelfTestInc/" "$work/tla/$spec.tla"
k1=$(key "$c" --tla-dir "$work/tla")
echo 'Y == 2' >>"$work/tla/SelfTestInc.tla"
k2=$(key "$c" --tla-dir "$work/tla")
[ "$k1" != "$k2" ] && ok "a changed byte of an EXTENDS-included tla/ module changes the key" || bad "included module unkeyed"
cp "tla/$spec.tla" "$work/tla/$spec.tla"
[ "$(key "$c" --tla-dir "$work/tla")" = "$base" ] && ok "reverted, the key is back" || bad "reverted key differs"
check "another worker count" "$(TLC_WORKERS=3 key "$c")"
check "workers auto" "$(key "$c" --workers auto)"
check "another timeout" "$(key "$c" --timeout-min 31)"
check "JAVA_TOOL_OPTIONS" "$(JAVA_TOOL_OPTIONS=-Xmx1g key "$c" 2>/dev/null)"
mkdir -p "$work/tools/tla"
cp tools/tla/tlcrun.py tools/tla/VERSION tools/tla/nightly.txt "$work/tools/tla/"
echo '# selftest' >>"$work/tools/tla/tlcrun.py"
check "a changed tlcrun.py" "$(python3 -I "$work/tools/tla/tlcrun.py" --tla-dir tla --cfg "$c" --cache-key | jq -r --arg c "$c" '.[$c].key')"

# altered entries: a damaged file is deleted on read; a self-consistent forgery is served, then caught by --cache-verify
ed=$(dirname "$(find "$HS_TLCCACHE_DIR" -path "*/$base/meta.json")")
echo ' ' >>"$ed/tlc.log"
"$run" --cfg "$c" --out "$work/damaged" >"$work/damaged.txt" 2>&1
grep -q 'unreadable, deleted' "$work/damaged.txt" && grep -q '(stored' "$work/damaged.txt" &&
	ok "a damaged entry is deleted, run fresh and stored again" || bad "damaged entry: $(cat "$work/damaged.txt")"
ed=$(dirname "$(find "$HS_TLCCACHE_DIR" -path "*/$base/meta.json")")
python3 -I - "$ed" <<'EOF'
import hashlib, json, os, sys
d = sys.argv[1]
r = json.load(open(os.path.join(d, "result.json")))
k = sorted(r["properties"])[0]
r["properties"][k] = "violates" if r["properties"][k] == "holds" else "holds"
raw = (json.dumps(r, indent=2, sort_keys=True) + "\n").encode()
open(os.path.join(d, "result.json"), "wb").write(raw)
m = json.load(open(os.path.join(d, "meta.json")))
m["result"] = hashlib.sha256(raw).hexdigest()
json.dump(m, open(os.path.join(d, "meta.json"), "w"), indent=2, sort_keys=True)
EOF
"$run" --cfg "$c" --out "$work/forged" >"$work/forged.txt" 2>&1
set +e
"$run" --cfg "$c" --cache-verify 1 --out "$work/forged-verify" >"$work/forged-verify.txt" 2>&1
ef=$?
set -e
if grep -q '(cached ' "$work/forged.txt" && [ "$ef" = 1 ] && grep -q 'CACHE-VERIFY MISMATCH' "$work/forged-verify.txt" && [ ! -d "$ed" ]; then
	ok "a forged entry is served without --cache-verify, fails it (exit 1) and is deleted"
else
	bad "forged entry (verify exit $ef): $(cat "$work/forged-verify.txt")"
fi

all=$("$run" --all --cache-key | jq -r 'keys[]' | sort)
nightly=$(sed 's/#.*//' tools/tla/nightly.txt | awk 'NF {print $1}' | sort)
[ "$("$run" --nightly --cache-key | jq -r 'keys[]' | sort)" = "$nightly" ] && ok "--nightly selects $(tr "\n" " " <<<"$nightly")" || bad "--nightly selection"
[ "$("$run" --all --skip-nightly --cache-key | jq -r 'keys[]' | sort)" = "$(comm -23 <(echo "$all") <(echo "$nightly"))" ] &&
	[ "$(HS_TLC_SKIP_NIGHTLY=1 "$run" --all --cache-key | jq -r 'keys[]' | sort)" = "$(comm -23 <(echo "$all") <(echo "$nightly"))" ] &&
	ok "--skip-nightly and HS_TLC_SKIP_NIGHTLY=1 drop exactly the nightly set" || bad "--skip-nightly selection"
for x in $nightly; do echo "$all" | grep -qx "$x" || bad "nightly cfg $x has no tla/cfg/$x.cfg"; done

if [ "$fails" -gt 0 ]; then
	echo "tlc cache-selftest: $fails check(s) failed (kept $work)"
	exit 1
fi
/bin/rm -rf "$work"
echo "tlc cache-selftest: all checks passed"
