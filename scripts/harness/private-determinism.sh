#!/bin/sh
# P0.22: H5 and H6 on the private corpus (recordings/private/family) as `hsrun repeat --runs N` in replay mode,
# no upstream, no key. Writes <out>/summary.json with counts and hashes only (no private text):
#   - per run: error, misses, hallucinated ids, request counts, sha256 of the final dump, and whether its
#     (step, endpoint, key, occurrence) multiset equals the recording's session.jsonl (H5 without a record run dir);
#   - pairs: identical count and diff kinds (H6);
#   - with --record DIR: `hsrun compare` of that record run against run-01 (full H5).
#   private-determinism.sh [--runs 10] [--out runs/p022/h6] [--record DIR] [--summary-only]
# HSRUN_BIN (default runs/p022/bin/hsrun) and HSRUN_REF_PY (e.g. a venv copy with other patches) pass through.
set -eu
root=$(cd "$(dirname "$0")/../.." && pwd)
cd "$root"
unset OPENROUTER_API_KEY || true
runs=10 out=runs/p022/h6 record='' summary_only=''
while [ $# -gt 0 ]; do
	case $1 in
	--runs) runs=$2 ;;
	--out) out=$2 ;;
	--record) record=$2 ;;
	--summary-only) summary_only=1; shift; continue ;;
	*) echo "usage: $0 [--runs N] [--out DIR] [--record DIR] [--summary-only]" >&2; exit 2 ;;
	esac
	shift 2
done
hsrun=${HSRUN_BIN:-runs/p022/bin/hsrun}
rec=recordings/private/family/F01-family-rebuild
if [ -z "$summary_only" ]; then
	/bin/rm -rf "$out"
	mkdir -p "$out"
	"$hsrun" repeat --runs "$runs" --profile exact --mode replay --recordings recordings --drop-pgdata \
		--scenario corpus/private/family/rebuild.yaml --out "$out" >"$out.log" 2>&1 || true
fi
if [ -n "$record" ] && [ -z "$summary_only" ]; then
	"$hsrun" compare --out "$out/h5-compare.json" "$record" "$out/run-01/F01-family-rebuild" >/dev/null 2>&1 || true
fi

python3 -I - "$out" "$rec" "$runs" <<'EOF'
import hashlib, json, sys
from collections import Counter
from pathlib import Path
out, rec, runs = Path(sys.argv[1]), Path(sys.argv[2]), int(sys.argv[3])

def multiset(p):
    keys = Counter()
    for ln in p.read_text().splitlines():
        if ln.strip():
            e = json.loads(ln)
            keys[(e["step"], e["endpoint"], e["key"], e["occurrence"])] += 1
    return keys

def tree_sha(d, skip=()):
    h = hashlib.sha256()
    for f in sorted(p for p in d.rglob("*") if p.is_file() and p.name not in skip):
        h.update(str(f.relative_to(d)).encode() + b"\0" + hashlib.sha256(f.read_bytes()).digest())
    return h.hexdigest()

want = multiset(rec / "session.jsonl")
res = {"recording": {"sha256": tree_sha(rec), "files": sum(1 for p in rec.rglob("*") if p.is_file()),
                     "requests": sum(want.values()),
                     "by_endpoint": dict(sorted(Counter(k[1] for k in want.elements()).items()))},
       "runs": {}}
for k in range(1, runs + 1):
    d = out / f"run-{k:02d}" / "F01-family-rebuild"
    if not (d / "run.json").exists():
        res["runs"][d.parent.name] = {"error": "no run.json"}
        continue
    rf = json.loads((d / "run.json").read_text())
    got = multiset(d / "session.jsonl") if (d / "session.jsonl").exists() else Counter()
    px = rf.get("proxy") or {}
    res["runs"][d.parent.name] = {
        "error": rf.get("error") or None, "misses": rf.get("misses", 0),
        "hallucinated_ids": px.get("hallucinated_ids") or 0, "requests": px.get("requests"),
        # labels.json maps the run's random UUIDs to labels, so it differs in every run
        "final_dump_sha256": tree_sha(d / rf["final_dump"], {"labels.json"}) if rf.get("final_dump") else None,
        "session_equals_recording": got == want,
        "session_missing": sum((want - got).values()), "session_extra": sum((got - want).values())}
rep = json.loads((out / "report.json").read_text()) if (out / "report.json").exists() else {}
pairs = rep.get("pairs") or []
kinds = Counter(x["what"] for p in pairs for x in p.get("diffs") or [])
steps = Counter(f'{x["what"]}:{x["step"]}' for p in pairs for x in p.get("diffs") or [])
res["h6"] = {"identical": bool(rep.get("identical")), "pairs": len(pairs),
             "identical_pairs": sum(1 for p in pairs if p["identical"]), "diff_kinds": dict(sorted(kinds.items())),
             "diff_steps": dict(sorted(steps.items())),
             "distinct_final_dump_sha256": len({r.get("final_dump_sha256") for r in res["runs"].values()}),
             "errors": len(rep.get("errors") or [])}
rs = res["runs"].values()
res["h5"] = {"runs_without_misses": sum(1 for r in rs if r.get("misses") == 0 and not r.get("error")),
             "misses": sum(r.get("misses", 0) for r in rs),
             "hallucinated_ids": sum(r.get("hallucinated_ids", 0) for r in rs),
             "runs_session_equals_recording": sum(1 for r in rs if r.get("session_equals_recording"))}
cmp = out / "h5-compare.json"
if cmp.exists():
    c = json.loads(cmp.read_text())
    res["h5"]["record_compare"] = {"identical": c["identical"], "diff_kinds": dict(sorted(
        Counter(x["what"] for p in c.get("pairs") or [] for x in p.get("diffs") or []).items()))}
(out / "summary.json").write_text(json.dumps(res, indent=2, sort_keys=True) + "\n")
print(json.dumps({"h5": res["h5"], "h6": res["h6"]}, sort_keys=True))
ok = res["h6"]["identical"] and res["h5"]["runs_without_misses"] == runs and not res["h5"]["hallucinated_ids"] \
    and res["h5"]["runs_session_equals_recording"] == runs
sys.exit(0 if ok else 1)
EOF
