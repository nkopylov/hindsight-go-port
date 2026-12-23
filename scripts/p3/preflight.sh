#!/bin/sh
# Phase-3 preflight (plan phase 3 P3.0, §2): exit 0 when the recall work can start.
#   preflight.sh [--strict]
# Fails on: the reference venv (doctor.sh: Python 3.12.11, prod freeze, refpatches 01-09 incl. RP-3c, PG 18.7,
# pgvector 0.8.7, libfaketime) and the library versions recall depends on (dateparser 1.5.1, regex 2026.11.25,
# toktok-rs 0.5.0); the FlashRank model in $HS_CACHE/flashrank (scripts/p3/fetch-flashrank.sh); the phase-0/1
# packages of §2 (they must build) and harness inputs; the recall oracle namespace; a recall-E* profile without
# the FlashRank cache dir. Warns (fails with --strict) on: a reference platform other than Linux/glibc (the
# byte-level gates G3-A/G3-E take Linux as the reference, §1.3 item 7) and phase-2 packages recall calls later
# (embeddings client, llmtrace).
set -u
root=$(cd "$(dirname "$0")/../.." && pwd)
cd "$root" || exit 1
strict=0
[ "${1:-}" = --strict ] && strict=1
py=.venv-ref/bin/python
fails=0 warns=0
ok() { echo "ok    $*"; }
fail() { echo "FAIL  $*"; fails=$((fails + 1)); }
warn() { echo "warn  $*"; warns=$((warns + 1)); }

if [ ! -x "$py" ]; then
	fail "reference venv: $py missing (scripts/harness/setup-ref.sh)"
	echo "preflight: $fails failures"
	exit 1
fi

doctor=$(mktemp)
if scripts/harness/doctor.sh >"$doctor" 2>/dev/null; then
	ok "reference doctor (python, freeze, refpatches 01-09, postgres, pgvector, libfaketime)"
else
	fail "reference doctor: $("$py" -I -c 'import json,sys; d=json.load(open(sys.argv[1])); print(", ".join(k for k, v in sorted(d["checks"].items()) if not v))' "$doctor" 2>/dev/null || echo "no report")"
fi
"$py" -I - "$doctor" <<'EOF' || fails=$((fails + 1))
import json, sys
from importlib.metadata import version
want = {"dateparser": "1.5.1", "regex": "2026.11.25", "toktok-rs": "0.5.0", "hindsight-api-slim": "1.3.0"}
bad = 0
for pkg, v in want.items():
    try:
        have = version(pkg)
    except Exception:
        have = None
    print(("ok   " if have == v else "FAIL ") + f" {pkg} {have} (want {v})")
    bad += have != v
try:
    d = json.load(open(sys.argv[1]))
    print(f"ok    python {d['python']['version']}, postgres {d['postgres']['version']}, pgvector {d['vector']['version']}")
except Exception as e:
    print(f"FAIL  doctor report unreadable: {e}")
    bad += 1
sys.exit(1 if bad else 0)
EOF
rm -f "$doctor"

plat=$("$py" -I -c 'import platform; print(platform.system(), platform.machine(), "-".join(filter(None, platform.libc_ver())) or "no-libc")')
case $plat in
Linux*glibc*) ok "reference platform $plat" ;;
*)
	msg="reference platform $plat is not Linux/glibc: G3-A ULP counters and G3-E bytes need the Linux reference (container as in scripts/harness/phase0-gate-linux.sh)"
	if [ $strict = 1 ]; then fail "$msg"; else warn "$msg"; fi
	;;
esac

model=${HS_CACHE:-$root/runs/cache}/flashrank/ms-marco-MiniLM-L-12-v2
if ls "$model"/*.onnx >/dev/null 2>&1; then
	ok "flashrank model $model"
else
	fail "flashrank model missing in $model (scripts/p3/fetch-flashrank.sh; without network the Python E1/E2/E3/E5 side is MAC-ONLY)"
fi
for prof in harness/profiles/recall-E*.env; do
	[ -e "$prof" ] || continue
	if grep -q '^HINDSIGHT_API_RERANKER_FLASHRANK_CACHE_DIR=' "$prof"; then ok "$prof sets the flashrank cache dir"; else fail "$prof: no HINDSIGHT_API_RERANKER_FLASHRANK_CACHE_DIR"; fi
done

missing=''
for p in cmd/hsreplay cmd/hsrun tools/pyoracle/server.py tools/splitproxy harness/pg/postgresql.exact.conf \
	harness/profiles/exact.env harness/refpatch/03-rp3-graph-arm-ties.patch harness/refpatch/08-rp3-recall-sql-ties.patch \
	corpus/synthetic corpus/locomo corpus/queries recordings/synthetic recordings/locomo; do
	[ -e "$p" ] || missing="$missing $p"
done
if [ -z "$missing" ]; then ok "phase-0 harness inputs"; else fail "phase-0 harness inputs missing:$missing"; fi

pkgs='./internal/pyfmt ./internal/pyre ./internal/pyiso ./internal/pyjson ./internal/tokenizer ./internal/tags
./internal/clock ./internal/ids ./internal/banks ./internal/configresolver ./internal/httpapi/... ./internal/store/pg
./internal/harness/oracle/... ./cmd/hsrun ./cmd/hsreplay ./tools/splitproxy'
# shellcheck disable=SC2086
if out=$(go build $pkgs 2>&1); then ok "phase-0/1 packages build"; else fail "phase-0/1 packages: $out"; fi

if ls internal/embeddings/*.go >/dev/null 2>&1; then ok "internal/embeddings client"; else
	msg="internal/embeddings has no client yet (phase 2 track B; needed from P3.9/P3.17)"
	if [ $strict = 1 ]; then fail "$msg"; else warn "$msg"; fi
fi
if ls internal/llmtrace/*.go >/dev/null 2>&1; then ok "internal/llmtrace"; else
	msg="internal/llmtrace missing (needed from P3.9)"
	if [ $strict = 1 ]; then fail "$msg"; else warn "$msg"; fi
fi

if printf '%s\n' '{"id":1,"fn":"_ctl.info","args":{}}' | "$py" -I tools/pyoracle/server.py 2>/dev/null |
	"$py" -I -c 'import json,sys; f=json.loads(sys.stdin.readline())["result"]["functions"]; sys.exit(0 if {"recall.default_fact_types", "recall.planned"} <= set(f) else 1)'; then
	ok "oracle recall namespace"
else
	fail "oracle: recall.* not registered (tools/pyoracle/recall)"
fi

echo "preflight: $fails failures, $warns warnings"
[ $fails = 0 ]
