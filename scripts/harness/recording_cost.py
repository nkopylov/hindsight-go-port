"""Token and cost report of a recording (plan P0.19a/P0.19b) from the hsrun run.json proxy usage.

  recording_cost.py --label pilot --runs 'runs/pilot/rec/pilot-*/*/run.json' --ledger-prefix hsrun/pilot- \
      --out baselines/python-1.3.0/recording-cost.json

The label's section of --out is replaced; other sections are kept (P0.19b adds "final" and "final_private").
"""

import argparse
import glob
import json
import os
from pathlib import Path

FIELDS = ("prompt_tokens", "completion_tokens", "reasoning_tokens", "total_tokens", "cost")


def zero() -> dict:
    return {k: 0 for k in FIELDS} | {"requests": 0}


def add(acc: dict, u: dict, n: int) -> None:
    for k in FIELDS:
        acc[k] += u.get(k, 0)
    acc["requests"] += n


def main() -> int:
    ap = argparse.ArgumentParser()
    ap.add_argument("--label", required=True)
    ap.add_argument("--runs", required=True, help="glob of run.json files")
    ap.add_argument("--ledger", default=os.path.expanduser("~/.config/hindsight-go-port/spend.json"))
    ap.add_argument("--ledger-prefix", required=True)
    ap.add_argument("--ledger-exclude", action="append", default=[], help="ledger run prefix left out (repeatable)")
    ap.add_argument("--out", required=True)
    ap.add_argument("--note", action="append", default=[], help="free-text note kept in the section")
    a = ap.parse_args()

    scenarios = {}
    total = {"chat": zero(), "embeddings": zero()}
    for f in sorted(glob.glob(a.runs)):
        rf = json.loads(Path(f).read_text())
        if rf.get("mode") != "record":
            continue
        px = rf.get("proxy") or {}
        row = {"corpus": rf.get("corpus"), "error": rf.get("error") or None}
        for ep in ("chat", "embeddings"):
            u = (px.get("usage") or {}).get(ep, {}).get("upstream", {})
            acc = zero()
            add(acc, u, px.get("requests", {}).get(ep, 0))
            row[ep] = acc
            add(total[ep], u, acc["requests"])
        row["cost_usd"] = round(row["chat"]["cost"] + row["embeddings"]["cost"], 9)
        scenarios[rf["scenario"]] = row
    for ep in total:
        total[ep]["cost"] = round(total[ep]["cost"], 9)
    ledger = json.loads(Path(a.ledger).read_text()) if Path(a.ledger).exists() else {}
    led = {k: v for k, v in (ledger.get("runs") or {}).items() if k.startswith(a.ledger_prefix)
           and not any(k.startswith(x) for x in a.ledger_exclude)}
    section = {
        "model": "openai/gpt-6-luna",
        "embedding_model": "openai/text-embedding-3-small",
        "source": "run.json proxy usage (OpenRouter usage.cost, upstream answers only)",
        "notes": a.note,
        "scenarios": dict(sorted(scenarios.items())),
        "total": total | {"cost_usd": round(total["chat"]["cost"] + total["embeddings"]["cost"], 9),
                          "scenarios": len(scenarios)},
        "ledger": {"usd": round(sum(v.get("usd", 0) for v in led.values()), 9),
                   "calls": sum(v.get("calls", 0) for v in led.values()),
                   "estimated_usd": round(sum(v.get("estimated_usd", 0) for v in led.values()), 9),
                   "refused": sum(v.get("refused", 0) for v in led.values())},
    }
    out = Path(a.out)
    doc = json.loads(out.read_text()) if out.exists() else {}
    doc[a.label] = section
    out.parent.mkdir(parents=True, exist_ok=True)
    out.write_text(json.dumps(dict(sorted(doc.items())), indent=2, ensure_ascii=False) + "\n")
    t = section["total"]
    print(f"{a.label}: {t['scenarios']} scenarios, chat {t['chat']['requests']} req "
          f"{t['chat']['prompt_tokens']}+{t['chat']['completion_tokens']} tok (reasoning {t['chat']['reasoning_tokens']}), "
          f"embeddings {t['embeddings']['requests']} texts {t['embeddings']['prompt_tokens']} tok, "
          f"${t['cost_usd']:.6f}; ledger ${section['ledger']['usd']:.6f} in {section['ledger']['calls']} calls")
    return 0


if __name__ == "__main__":
    raise SystemExit(main())
