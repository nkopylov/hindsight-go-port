"""Nightly familyclaw report (plan P0.15): counters only, never data. Called by nightly-familyclaw.sh.

  nightly_report.py <log-dir> <work-dir> <status> [reason]

<work-dir> holds what the script collected: invariants.json (hsrun invariants --json), self.txt
(semantic self-links and world+experience units), alembic.txt, manifest.sha256, freeze.txt, plugin.txt.
status is `run` (decide green/red from the inputs) or `skipped`. Writes <log-dir>/nightly-familyclaw-<date>.json,
appends to <log-dir>/nightly-familyclaw.jsonl (first filling nights without a report as `skipped`), prints
the report line, exits 0 green / 1 red / 3 skipped.
"""

import datetime
import json
import sys
from pathlib import Path

ROOT = Path(__file__).resolve().parents[2]
WANT_ALEMBIC = "kbtok1a2b3c4"
WANT_PLUGIN = "1.2.4"
WANT_API = "hindsight-api-slim==1.3.0"


def manifest(lines):
    out = {}
    for line in lines:
        if line.strip():
            digest, rel = line.rstrip("\n").split("  ", 1)
            out[rel] = digest
    return out


def read(work, name):
    p = work / name
    return p.read_text(encoding="utf-8") if p.exists() else None


def collect(work):
    rep, drift = {}, []
    inv = read(work, "invariants.json")
    if inv is None:
        return {"error": "no invariants report"}, ["invariants: no report"], False
    inv = json.loads(inv)
    counts = {"pass": 0, "fail": 0, "warn": 0, "info": 0, "skip": 0}
    rows = {}
    for r in inv["results"]:
        n = r.get("rows", 0)
        if r.get("skipped"):
            st = "skip"
        elif n == 0:
            st = "pass"
        else:
            st = {"gate": "fail", "verify-first": "warn"}.get(r["severity"], "info")
        counts[st] += 1
        rows[f'{r["schema"]}.{r["name"]}'] = n
    # green needs every checked invariant at 0 rows, not only the gate ones (17 §3.7)
    rep["invariants"] = {"ok": counts["fail"] + counts["warn"] + counts["info"] == 0, **counts, "rows": rows}

    self_links, world_exp = (int(x) for x in read(work, "self.txt").split("|"))
    rep["semantic_self_links"] = {"self_links": self_links, "world_experience_units": world_exp,
                                  "ok": self_links == world_exp}

    alembic = (read(work, "alembic.txt") or "").strip()
    rep["alembic_version"] = {"want": WANT_ALEMBIC, "got": alembic, "ok": alembic == WANT_ALEMBIC}

    want = manifest((ROOT / "harness/ref/hindsight_api.sha256").read_text().splitlines())
    got = manifest((read(work, "manifest.sha256") or "").splitlines())
    sha = {"files": len(got), "changed": sum(1 for k in want if k in got and got[k] != want[k]),
           "missing": sum(1 for k in want if k not in got), "extra": sum(1 for k in got if k not in want)}
    sha["ok"] = sha["files"] > 0 and not (sha["changed"] or sha["missing"] or sha["extra"])
    rep["hindsight_api_sha256"] = sha

    want_freeze = set((ROOT / "harness/ref/requirements-prod.txt").read_text().split()) | {WANT_API}
    got_freeze = set((read(work, "freeze.txt") or "").split())
    rep["pip_freeze"] = {"packages": len(got_freeze), "added": sorted(got_freeze - want_freeze),
                         "removed": sorted(want_freeze - got_freeze)}
    rep["pip_freeze"]["ok"] = bool(got_freeze) and not (rep["pip_freeze"]["added"] or rep["pip_freeze"]["removed"])

    plugin = (read(work, "plugin.txt") or "").strip()
    rep["hermes_plugin_version"] = {"want": WANT_PLUGIN, "got": plugin, "ok": plugin == WANT_PLUGIN}

    for key in ("alembic_version", "hindsight_api_sha256", "pip_freeze", "hermes_plugin_version"):
        if not rep[key]["ok"]:
            drift.append(key)
    green = bool(rep["invariants"]["ok"]) and rep["semantic_self_links"]["ok"] and not drift
    return rep, drift, green


def main():
    log_dir, work = Path(sys.argv[1]), Path(sys.argv[2])
    status = sys.argv[3]
    reason = sys.argv[4] if len(sys.argv) > 4 else ""
    log_dir.mkdir(parents=True, exist_ok=True)
    now = datetime.datetime.now(datetime.timezone.utc)
    today = now.date()
    jsonl = log_dir / "nightly-familyclaw.jsonl"

    lines = []
    if jsonl.exists():
        dates = [json.loads(line)["date"] for line in jsonl.read_text().splitlines() if line.strip()]
        if dates:
            day = datetime.date.fromisoformat(max(dates)) + datetime.timedelta(days=1)
            while day < today:
                lines.append({"date": day.isoformat(), "status": "skipped", "reason": "no run (Mac asleep or off)"})
                day += datetime.timedelta(days=1)

    rep = {"date": today.isoformat(), "finished_at": now.isoformat(timespec="seconds")}
    if status == "skipped":
        rep.update(status="skipped", reason=reason)
        code = 3
    else:
        body, drift, green = collect(work)
        rep.update(status="green" if green else "red", drift=drift, **body)
        code = 0 if green else 1
    lines.append(rep)
    with jsonl.open("a", encoding="utf-8") as f:
        for line in lines:
            f.write(json.dumps(line, ensure_ascii=False, sort_keys=True) + "\n")
    (log_dir / f"nightly-familyclaw-{today.isoformat()}.json").write_text(
        json.dumps(rep, ensure_ascii=False, indent=2, sort_keys=True) + "\n", encoding="utf-8")
    print(json.dumps(rep, ensure_ascii=False, sort_keys=True))
    return code


if __name__ == "__main__":
    sys.exit(main())
