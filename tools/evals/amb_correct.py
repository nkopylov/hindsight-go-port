"""Corrected AMB estimate and actual spend, added to amb-cost-estimate.json (plan P0.26).

  python3 -I tools/evals/amb_correct.py correct --retain-factor 0.5 --qa-factor 2.3 --cap-usd 14
  python3 -I tools/evals/amb_correct.py actual

`correct` scales the committed per-unit estimate (retain + embeddings by --retain-factor, answer + judge by
--qa-factor: Gemini bills ~2.2x the o200k prompt tokens, P0.26) and lists the plan-default units that the
baselines do not hold yet, against the ledger and the cap. `actual` adds per-run ledger spend from the baselines
next to the original and corrected estimates. Each command rewrites only its own key.
"""

import argparse
import json
import os
from pathlib import Path

BASE = Path("baselines/python-1.3.0")
LEDGER = os.path.expanduser("~/.config/hindsight-go-port/spend.json")
SPLITS = {"locomo": ("locomo-locomo10", None), "longmemeval": ("longmemeval-s-single-session-user", 20)}


def corrected(u: dict, rf: float, qf: float) -> float:
    e = u["usd"]
    return (e["retain"] + e["consolidation"] + e["embeddings"]) * rf + (e["answer"] + e["judge"]) * qf


def main() -> int:
    ap = argparse.ArgumentParser()
    ap.add_argument("cmd", choices=["correct", "actual"])
    ap.add_argument("--estimate", type=Path, default=BASE / "amb-cost-estimate.json")
    ap.add_argument("--retain-factor", type=float)
    ap.add_argument("--qa-factor", type=float)
    ap.add_argument("--cap-usd", type=float)
    a = ap.parse_args()
    est = json.loads(a.estimate.read_text())

    if a.cmd == "correct":
        rf, qf = a.retain_factor, a.qa_factor
        ledger = json.loads(Path(LEDGER).read_text())["total_usd"]
        splits, remaining = {}, 0.0
        for ds, (name, limit) in SPLITS.items():
            units = {u["unit"]: u for u in est["splits"][name]["units"]}
            order = [x["unit"] for x in est["splits"][name]["units_in_amb_order"]][:limit]
            done = set(json.loads((BASE / f"amb-{ds}.json").read_text())["units"])
            per = [{"unit": k, "usd": round(corrected(units[k], rf, qf), 6), "done": k in done} for k in order]
            todo = round(sum(p["usd"] for p in per if not p["done"]), 4)
            remaining += todo
            splits[name] = {"plan_default_usd": round(sum(p["usd"] for p in per), 4), "to_run_usd": todo,
                            "units": per}
        est["corrected"] = {
            "source": "P0.26 reduced run: measured/estimated = retain 0.45-0.55, answer+judge 2.26-2.32",
            "retain_factor": rf, "qa_factor": qf,
            "plan_default_total_usd": round(sum(s["plan_default_usd"] for s in splits.values()), 4),
            "to_run_usd": round(remaining, 4), "ledger_usd": round(ledger, 6), "cap_usd": a.cap_usd,
            "available_usd": round(a.cap_usd - ledger, 6), "fits": ledger + remaining <= a.cap_usd,
            "splits": splits,
        }
        print(f"corrected plan default ${est['corrected']['plan_default_total_usd']}, still to run ${remaining:.4f}, "
              f"available ${a.cap_usd - ledger:.4f} -> fits {est['corrected']['fits']}")
    else:
        cor = {u["unit"]: u["usd"] for s in est["corrected"]["splits"].values() for u in s["units"]}
        out = {}
        for ds in SPLITS:
            b = json.loads((BASE / f"amb-{ds}.json").read_text())
            runs = [{"session": r["session"], "ledger_usd": round(sum(r["ledger_usd"].values()), 6),
                     "estimate_usd": r["estimate_usd"], "corrected_usd": round(sum(cor.get(u, 0.0) for u in r["units"]), 6)}
                    for r in b["runs"]]
            out[ds] = {"questions": b["overall"]["questions"], "units": len(b["units"]),
                       "ledger_usd": b["spend"]["ledger_usd"], "estimate_usd": b["spend"]["estimate_usd"],
                       "corrected_usd": round(sum(r["corrected_usd"] for r in runs), 6), "runs": runs}
        est["actual"] = out
        for ds, v in out.items():
            print(f"{ds}: {v['units']} units, {v['questions']} questions, ledger ${v['ledger_usd']}")
    a.estimate.write_text(json.dumps(est, indent=2, ensure_ascii=False) + "\n")
    return 0


if __name__ == "__main__":
    raise SystemExit(main())
