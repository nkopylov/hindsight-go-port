"""P0.20: classify the differences of hsrun repeat runs (H6, H7) into the plan's classes (a)/(b)/(c).

  determinism_report.py --out runs/h6/report.json --recordings DIR [--patched NAME] NAME=REPEAT_DIR ...

REPEAT_DIR is an `hsrun repeat` output (report.json, run-NN/<scenario>/{run.json,misses.jsonl}). Every
replay miss and every difference between two clean runs (no miss, no error) gets a cause from CAUSES;
a difference no rule recognises gets cause "unclassified" (the report then says so in "unclassified").
"""

import argparse
import json
import re
import sys
from collections import Counter
from pathlib import Path

ROOT = Path(__file__).resolve().parents[2]
sys.path.insert(0, str(ROOT / "harness" / "checks"))
from c7_chat_wire import attribute, prompt_heads

CAUSES = {
    "consolidation-recall-ties": {
        "class": "c",
        "what": "recall inside consolidation returns a different choice/order of equally ranked observations "
        "(the 'closest existing observations' line or the Existing observations list differs), so the "
        "consolidation prompt differs and replay misses",
    },
    "consolidation-candidate-order": {
        "class": "c",
        "what": "the [F1..] fact list of a consolidation batch is in another order (find_unconsolidated ORDER BY "
        "created_at without a tiebreak; RP-3b)",
    },
    "reflect-entity-order": {
        "class": "c",
        "what": "the entities list inside a reflect recall tool result is in another order "
        "(pg/graph._entity_rows_for_units_sql, no ORDER BY over random entity UUIDs; H-18 class) and "
        "it is part of the next reflect LLM request",
    },
    "rp3b-body-change": {
        "class": "explained",
        "what": "consolidation batch fact order on the patched reference: RP-3b orders the candidates by content, "
        "the pilot was recorded unpatched in heap order, so the request body is a new one (P0.19b re-records)",
    },
    "cascade": {
        "class": "consequence",
        "what": "a later miss in a run that already missed: the 403 failed the earlier call, so later state "
        "and prompts follow from that first miss",
    },
    "recall-response-ties": {
        "class": "c",
        "what": "recall API response: another order or choice of results with different scores.final "
        "(rank ties in an arm change RRF ranks); the same tie source reaches LLM bodies through recall "
        "inside consolidation and reflect",
    },
    "entities-list-ties": {
        "class": "b",
        "what": "GET /entities: entities with equal (mention_count, last_seen) come in id order "
        "(pg/curation.list_entities ORDER BY mention_count DESC, last_seen DESC, id ASC; id is a random "
        "UUID and last_seen ties under the frozen clock); output order only, never in an LLM request",
    },
    "after-miss-run": {
        "class": "consequence",
        "what": "difference in a pair where at least one run missed or failed; it follows from the miss",
    },
    "unclassified": {"class": "?", "what": "no rule matched; see the report lines"},
}

RECALL_PATH = re.compile(r"/memories/recall$")
ENTITIES_PATH = re.compile(r"^GET /v1/default/banks/[^/]+/entities$")


def changed_lines(diff: str) -> list[str]:
    return [x for x in diff.split("\n") if x[:1] in "+-" and not x.startswith(("---", "+++"))]


def miss_cause(miss: dict, prompt: str) -> str:
    lines = changed_lines(miss.get("diff") or "")
    text = "\n".join(lines)
    if prompt.startswith("reflect/") and '"entities"' in text:
        return "reflect-entity-order"
    if prompt.startswith("consolidation/"):
        if re.search(r"^[-+]\s*\[F\d+\]", text, re.MULTILINE):
            return "consolidation-candidate-order"
        if "closest existing observations" in text or re.search(r'\{"id": "O\d+"', text):
            return "consolidation-recall-ties"
    return "unclassified"


def nearest_prompt(miss: dict, recordings: Path, heads) -> str:
    near = miss.get("nearest")
    if not near:
        return "unknown"
    hits = list(recordings.glob(f"*/{miss['session']}/chat/{near}.json"))
    if not hits:
        return "unknown"
    body = json.loads(hits[0].read_text())["key_obj"]["body"]
    return attribute(body, heads)


def load_jsonl(path: Path) -> list[dict]:
    if not path.exists():
        return []
    return [json.loads(x) for x in path.read_text().splitlines() if x.strip()]


def pair_cause(diff: dict, endpoint_of: dict) -> str:
    if diff["what"] == "response" and RECALL_PATH.search(endpoint_of.get(diff["step"], "")):
        return "recall-response-ties"
    if diff["what"] == "response" and ENTITIES_PATH.search(endpoint_of.get(diff["step"], "")):
        return "entities-list-ties"
    return "unclassified"


def retain_order(session: Path, rec_dir: Path, heads, cache: dict) -> dict[str, tuple[list, list]]:
    """Per step: (retain-extraction chat keys, embedding keys before the step's first other chat call),
    each in proxy arrival order. Their order is the chunk processing order H7 asks about."""

    def is_retain(key: str) -> bool:
        if key not in cache:
            f = rec_dir / "chat" / f"{key}.json"
            cache[key] = f.exists() and attribute(json.loads(f.read_text())["key_obj"]["body"], heads).startswith(
                "retain/")
        return cache[key]

    entries = sorted(load_jsonl(session), key=lambda e: e["seq"])
    out: dict[str, tuple[list, list]] = {}
    done: set[str] = set()
    for e in entries:
        st = e["step"]
        if st == "startup" or st in done:
            continue
        chat, emb = out.setdefault(st, ([], []))
        if e["endpoint"] == "chat":
            if is_retain(e["key"]):
                chat.append(e["key"])
            else:
                done.add(st)
        else:
            emb.append(e["key"])
    return {k: v for k, v in out.items() if v[0]}


def analyse(repeat_dir: Path, recordings: Path, heads, patched: bool) -> dict:
    report = json.loads((repeat_dir / "report.json").read_text())
    runs = sorted(p for p in repeat_dir.glob("run-*") if p.is_dir())
    scen: dict[str, dict] = {}
    clean: dict[str, bool] = {}
    cache: dict[str, bool] = {}
    for run in runs:
        for d in sorted(p for p in run.iterdir() if (p / "run.json").exists()):
            rf = json.loads((d / "run.json").read_text())
            s = scen.setdefault(
                rf["scenario"],
                {"runs": 0, "runs_clean": 0, "runs_with_misses": 0, "runs_with_error": 0, "misses": 0,
                 "miss_groups": Counter(), "first_miss_by_run": {}, "errors": [], "endpoints": {}},
            )
            for st in rf.get("steps") or []:
                if st.get("endpoint"):
                    s["endpoints"][st["name"]] = st["endpoint"]
            s["runs"] += 1
            misses = load_jsonl(d / "misses.jsonl")
            err = rf.get("error") or ""
            s["misses"] += len(misses)
            s["runs_with_misses"] += bool(misses)
            s["runs_with_error"] += bool(err)
            if err:
                s["errors"].append(f"{run.name}: {err[:300]}")
            clean[str(d)] = not misses and not err
            s["runs_clean"] += clean[str(d)]
            first = None
            for m in sorted(misses, key=lambda m: m["seq"]):
                prompt = nearest_prompt(m, recordings, heads) if m["endpoint"] == "chat" else m["endpoint"]
                cause = miss_cause(m, prompt) if first is None else "cascade"
                if patched and cause == "consolidation-candidate-order":
                    cause = "rp3b-body-change"
                if first is None:
                    first = {"step": m["step"], "prompt": prompt, "cause": cause, "distance": m.get("distance")}
                s["miss_groups"][(m["step"], m["endpoint"], prompt, m["type"], cause)] += 1
            if first:
                s["first_miss_by_run"][run.name] = first
            rec_dirs = [p for p in recordings.glob(f"*/{rf['scenario']}") if p.parent.name != "record-runs"]
            if rec_dirs:
                if "rec_order" not in s:
                    s["rec_order"] = retain_order(rec_dirs[0] / "session.jsonl", rec_dirs[0], heads, cache)
                ro = s.setdefault("retain_order", {})
                for st, (chat, emb) in retain_order(d / "session.jsonl", rec_dirs[0], heads, cache).items():
                    rc, re_ = s["rec_order"].get(st, ([], []))
                    c = ro.setdefault(st, Counter())
                    c["runs"] += 1
                    c["chat_order_as_recorded"] += chat == rc
                    c["emb_order_as_recorded"] += emb == re_
                    c["emb_same_multiset"] += sorted(emb) == sorted(re_)
    pair_groups: dict[str, Counter] = {}
    pair_stats: dict[str, Counter] = {}
    for p in report.get("pairs") or []:
        name = json.loads((Path(p["a"]) / "run.json").read_text())["scenario"]
        st = pair_stats.setdefault(name, Counter())
        st["pairs"] += 1
        st["identical"] += p["identical"]
        both_clean = clean.get(p["a"], False) and clean.get(p["b"], False)
        st["clean_pairs"] += both_clean
        st["clean_identical"] += both_clean and p["identical"]
        g = pair_groups.setdefault(name, Counter())
        for d in p.get("diffs") or []:
            if d["what"] in ("misses", "run"):
                continue
            cause = pair_cause(d, scen[name]["endpoints"]) if both_clean else "after-miss-run"
            g[(d["step"], d["what"], cause)] += 1
    out = {}
    for name in sorted(scen):
        s = scen[name]
        ps = pair_stats.get(name, Counter())
        out[name] = {
            "runs": s["runs"], "runs_clean": s["runs_clean"], "runs_with_misses": s["runs_with_misses"],
            "runs_with_error": s["runs_with_error"], "misses": s["misses"],
            "pairs": ps["pairs"], "pairs_identical": ps["identical"],
            "clean_pairs": ps["clean_pairs"], "clean_pairs_identical": ps["clean_identical"],
            "first_miss_by_run": s["first_miss_by_run"],
            "misses_by_group": [
                {"step": k[0], "endpoint": k[1], "prompt": k[2], "type": k[3], "cause": k[4],
                 "class": CAUSES[k[4]]["class"], "count": n}
                for k, n in sorted(s["miss_groups"].items())
            ],
            "pair_diffs": [
                {"step": k[0], "what": k[1], "cause": k[2], "class": CAUSES[k[2]]["class"], "pairs": n}
                for k, n in sorted(pair_groups.get(name, Counter()).items())
            ],
            "retain_order": {k: dict(v) for k, v in sorted(s.get("retain_order", {}).items())},
            "errors": s["errors"],
        }
    tot = Counter()
    for v in out.values():
        tot["scenarios"] += 1
        tot["runs"] += v["runs"]
        tot["runs_clean"] += v["runs_clean"]
        tot["misses"] += v["misses"]
        tot["runs_with_error"] += v["runs_with_error"]
        tot["scenarios_all_pairs_identical"] += v["pairs"] > 0 and v["pairs_identical"] == v["pairs"]
        tot["scenarios_with_misses"] += v["misses"] > 0
        for c in v["retain_order"].values():
            tot["retain_step_runs"] += c.get("runs", 0)
            tot["retain_chat_order_as_recorded"] += c.get("chat_order_as_recorded", 0)
            tot["retain_emb_order_as_recorded"] += c.get("emb_order_as_recorded", 0)
            tot["retain_emb_same_multiset"] += c.get("emb_same_multiset", 0)
    causes = Counter()
    for v in out.values():
        for g in v["misses_by_group"]:
            causes["miss:" + g["cause"]] += g["count"]
        for g in v["pair_diffs"]:
            causes["pair:" + g["cause"]] += g["pairs"]
    return {"dir": str(repeat_dir.relative_to(ROOT)), "totals": dict(tot), "causes": dict(sorted(causes.items())),
            "scenarios": out}


def main() -> int:
    ap = argparse.ArgumentParser()
    ap.add_argument("--out", required=True)
    ap.add_argument("--recordings", required=True)
    ap.add_argument("--patched", action="append", default=[], help="variant name that ran with RP-3 applied")
    ap.add_argument("variants", nargs="+")
    a = ap.parse_args()
    heads = prompt_heads()
    res = {"causes_legend": CAUSES, "variants": {}}
    for v in a.variants:
        name, d = v.split("=", 1)
        res["variants"][name] = analyse((ROOT / d).resolve(), Path(a.recordings), heads, name in a.patched)
    unc = sorted(
        f"{vn}/{sn}"
        for vn, vr in res["variants"].items()
        for sn, sr in vr["scenarios"].items()
        if any(g["cause"] == "unclassified" for g in sr["misses_by_group"] + sr["pair_diffs"])
    )
    res["unclassified"] = unc
    Path(a.out).parent.mkdir(parents=True, exist_ok=True)
    Path(a.out).write_text(json.dumps(res, indent=2, ensure_ascii=False, sort_keys=False) + "\n")
    for vn, vr in res["variants"].items():
        print(vn, json.dumps(vr["totals"]), json.dumps(vr["causes"]))
    print("unclassified:", unc or "none")
    return 0


if __name__ == "__main__":
    sys.exit(main())
