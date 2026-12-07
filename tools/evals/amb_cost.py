"""Dollar estimate of the AMB LoCoMo / LongMemEval runs before any paid call (plan P0.26).

  .venv-ref/bin/python -I tools/evals/amb_cost.py \
      --data runs/p026/data/locomo-locomo10.jsonl --data runs/p026/data/longmemeval-s-single-session-user.jsonl \
      --pilot runs/p026/pilot/recordings/pilot --published runs/p026/amb/outputs --amb-sha <sha> \
      --out baselines/python-1.3.0/amb-cost-estimate.json

Runs under the reference interpreter: documents are cut with the reference's own chunker
(`fact_extraction.chunk_text`, prod defaults 3000 / structured None) and counted with o200k_base.

Cost model, per isolation unit (LoCoMo conversation, LongMemEval question):
- retain (server, gpt-6-luna): one extraction call per chunk, priced by a least-squares line of OpenRouter's
  usage.cost over chunk tokens, fitted on every P0.19a retain extraction call (so the cached-prompt discount the
  pilot got is in it), plus AMB's per-document context at list price. `retain_list_price` is the same calls at
  list price without caching: prompt = the pilot's fixed part (system prompt + chunk header) + context + chunk,
  completion (reasoning included) = a least-squares line over chunk tokens.
- consolidation: 0. AMB creates its banks with enable_observations=false (AMB_ENABLE_OBSERVATIONS unset);
  the ratio the pilot measured is reported for reference only.
- embeddings: the pilot's embedded tokens per chunk token, plus every query.
- answer and judge (AMB, through OpenRouter): prompt tokens from AMB's own templates (amb_dump.py) plus the
  context size AMB's published hindsight runs measured for the same dataset and category (recall budget
  32768 facts + 16384 chunk tokens, saturated); outputs from the published reasoning / answer / judge text.
Prices come from OpenRouter's public model list at run time (or --prices).
"""

import argparse
import glob
import gzip
import json
import os
import statistics
import sys
import urllib.request
from collections import defaultdict
from pathlib import Path

import tiktoken
from hindsight_api.engine.retain.fact_extraction import chunk_text

CHUNK_CHARS = 3000
RETAIN_MODEL = "openai/gpt-6-luna"
EMB_MODEL = "openai/text-embedding-3-small"
ENC = tiktoken.get_encoding("o200k_base")


def tok(s: str) -> int:
    return len(ENC.encode(s, disallowed_special=()))


def fetch_prices(models: list[str]) -> dict:
    with urllib.request.urlopen("https://openrouter.ai/api/v1/models", timeout=60) as r:
        data = json.load(r)["data"]
    with urllib.request.urlopen("https://openrouter.ai/api/v1/embeddings/models", timeout=60) as r:
        data += json.load(r)["data"]
    out = {}
    for m in data:
        if m["id"] in models and m["id"] not in out:
            p = m["pricing"]
            out[m["id"]] = {"prompt_per_m": round(float(p.get("prompt") or 0) * 1e6, 6),
                            "completion_per_m": round(float(p.get("completion") or 0) * 1e6, 6)}
    missing = [m for m in models if m not in out]
    if missing:
        raise SystemExit(f"amb_cost: no OpenRouter price for {missing}")
    return out


def cost(prices: dict, model: str, prompt: float, completion: float = 0.0) -> float:
    p = prices[model]
    return (prompt * p["prompt_per_m"] + completion * p["completion_per_m"]) / 1e6


def fit_line(xs: list[float], ys: list[float]) -> tuple[float, float]:
    mx, my = statistics.fmean(xs), statistics.fmean(ys)
    sxx = sum((x - mx) ** 2 for x in xs)
    b = sum((x - mx) * (y - my) for x, y in zip(xs, ys)) / sxx
    return my - b * mx, b


def pilot_model(root: str) -> dict:
    """Per-call retain numbers, embeddings per chunk token and the consolidation ratio from P0.19a."""
    calls, emb_tokens, chunk_tokens_all = [], 0, 0
    kinds = defaultdict(lambda: {"calls": 0, "cost": 0.0})
    for sc in sorted(glob.glob(os.path.join(root, "*", "*"))):
        if os.path.basename(sc) == "_startup":
            continue
        usage = defaultdict(list)
        for line in open(os.path.join(sc, "session.jsonl"), encoding="utf-8"):
            e = json.loads(line)
            if e.get("source") != "upstream" or e.get("step") == "startup":
                continue
            if e["endpoint"] == "chat":
                usage[e["key"]].append(e["usage"])
            else:
                emb_tokens += e["usage"].get("prompt_tokens", 0)
        for f in sorted(glob.glob(os.path.join(sc, "chat", "*.json"))):
            d = json.load(open(f, encoding="utf-8"))
            msgs = d["key_obj"]["body"]["messages"]
            system = msgs[0]["content"]
            kind = "retain" if system.startswith("Extract") else (
                "consolidation" if system.startswith("You keep a long-term memory") else "other")
            for u in usage.get(d["key"], []):
                kinds[kind]["calls"] += 1
                kinds[kind]["cost"] += u.get("cost", 0)
                if kind == "retain":
                    chunk = msgs[-1]["content"].split("\nContent:\n", 1)[-1]
                    ct = tok(chunk)
                    chunk_tokens_all += ct
                    calls.append({"chunk": ct, "prompt": u["prompt_tokens"],
                                  "completion": u["completion_tokens"], "cost": u.get("cost", 0)})
    a, b = fit_line([c["chunk"] for c in calls], [c["completion"] for c in calls])
    fixed = statistics.median(c["prompt"] - c["chunk"] for c in calls)
    c0, c1 = fit_line([c["chunk"] for c in calls], [c["cost"] for c in calls])
    return {
        "retain_calls": len(calls),
        "retain_prompt_fixed_tokens": fixed,
        "retain_completion_line": {"intercept": round(a, 3), "per_chunk_token": round(b, 5)},
        "retain_cost_line_usd": {"intercept": c0, "per_chunk_token": c1},
        "retain_chunk_tokens_mean": round(statistics.fmean(c["chunk"] for c in calls), 1),
        "retain_completion_tokens_mean": round(statistics.fmean(c["completion"] for c in calls), 1),
        "retain_cost_usd": round(sum(c["cost"] for c in calls), 6),
        "embedding_tokens_per_chunk_token": round(emb_tokens / chunk_tokens_all, 4),
        "consolidation_to_retain_cost_ratio": round(kinds["consolidation"]["cost"] / kinds["retain"]["cost"], 3),
        "calls_by_kind": {k: {"calls": v["calls"], "cost_usd": round(v["cost"], 6)} for k, v in sorted(kinds.items())},
        "_calls": calls,
    }


def published(root: Path, dataset: str) -> dict:
    """Per-category means of AMB's published hindsight rag run: context, answer output, judge output."""
    f = {"locomo": root / "locomo/locomo-hindsight/rag/locomo10.json.gz",
         "longmemeval": root / "longmemeval/hindsight/rag/s.json.gz"}[dataset]
    d = json.load(gzip.open(f))
    by = defaultdict(lambda: defaultdict(list))
    for r in d["results"]:
        m = r.get("meta") or {}
        c = m.get("question_type") or m.get("category")
        for cat in (c, "*"):
            by[cat]["context"].append(r.get("context_tokens") or 0)
            by[cat]["answer_out"].append(tok(r.get("reasoning") or "") + tok(r.get("answer") or "") + 20)
            by[cat]["answer"].append(tok(r.get("answer") or ""))
            by[cat]["judge_out"].append(tok(r.get("judge_reason") or "") + 15)
    stats = {c: {k: round(statistics.fmean(v), 1) for k, v in kv.items()} | {"n": len(kv["context"])}
             for c, kv in sorted(by.items())}
    return {"file": str(f.relative_to(root.parent)), "answer_llm": d.get("answer_llm"),
            "judge_llm": d.get("judge_llm"), "accuracy": d.get("accuracy"), "by_category": stats}


def estimate(data: str, pm: dict, pub: dict, prices: dict, qa_model: str) -> dict:
    docs, queries = defaultdict(list), defaultdict(list)
    for line in open(data, encoding="utf-8"):
        r = json.loads(line)
        (docs if r["kind"] == "doc" else queries)[r["unit"]].append(r)
    fixed = pm["retain_prompt_fixed_tokens"]
    line = pm["retain_completion_line"]
    cline = pm["retain_cost_line_usd"]
    units = []
    for unit, qs in queries.items():  # AMB's query order; units in first-query order
        u = {"unit": unit, "documents": len(docs[unit]), "queries": len(qs), "content_tokens": 0, "chunks": 0,
             "retain_prompt_tokens": 0.0, "retain_completion_tokens": 0.0, "retain_measured_usd": 0.0}
        for d in docs[unit]:
            ctx = tok(d["context"] or "")
            for ch in chunk_text(d["content"], CHUNK_CHARS, None):
                ct = tok(ch)
                u["chunks"] += 1
                u["content_tokens"] += ct
                u["retain_prompt_tokens"] += fixed + ctx + ct
                u["retain_completion_tokens"] += max(0.0, line["intercept"] + line["per_chunk_token"] * ct)
                u["retain_measured_usd"] += cline["intercept"] + cline["per_chunk_token"] * ct + cost(prices, RETAIN_MODEL, ctx)
        emb = u["content_tokens"] * pm["embedding_tokens_per_chunk_token"] + sum(tok(q["query"]) for q in qs)
        ans_in = ans_out = j_in = j_out = 0.0
        for q in qs:
            s = pub["by_category"].get(q["category"]) or pub["by_category"]["*"]
            ans_in += q["answer_prompt_tokens"] + s["context"]
            ans_out += s["answer_out"]
            j_in += q["judge_prompt_tokens"] + s["answer"]
            j_out += s["judge_out"]
        u["usd"] = {
            "retain": u.pop("retain_measured_usd"),
            "consolidation": 0.0,
            "embeddings": cost(prices, EMB_MODEL, emb),
            "answer": cost(prices, qa_model, ans_in, ans_out),
            "judge": cost(prices, qa_model, j_in, j_out),
        }
        u["usd"]["total"] = sum(u["usd"].values())
        u["usd"]["retain_list_price"] = cost(prices, RETAIN_MODEL, u["retain_prompt_tokens"], u["retain_completion_tokens"])
        u["tokens"] = {"answer_in": round(ans_in), "answer_out": round(ans_out), "judge_in": round(j_in),
                       "judge_out": round(j_out), "embeddings": round(emb)}
        u["retain_prompt_tokens"] = round(u["retain_prompt_tokens"])
        u["retain_completion_tokens"] = round(u["retain_completion_tokens"])
        u["usd"] = {k: round(v, 6) for k, v in u["usd"].items()}
        units.append(u)
    return {"units": units}


def total(units: list[dict]) -> dict:
    keys = units[0]["usd"].keys() if units else []
    return {"units": len(units), "queries": sum(u["queries"] for u in units),
            "documents": sum(u["documents"] for u in units), "chunks": sum(u["chunks"] for u in units),
            "content_tokens": sum(u["content_tokens"] for u in units),
            "usd": {k: round(sum(u["usd"][k] for u in units), 4) for k in keys}}


def main() -> int:
    ap = argparse.ArgumentParser()
    ap.add_argument("--data", action="append", required=True, help="amb_dump.py JSONL (repeatable)")
    ap.add_argument("--pilot", required=True, help="P0.19a pilot recordings root (recordings/pilot)")
    ap.add_argument("--published", required=True, type=Path, help="AMB checkout's outputs/ directory")
    ap.add_argument("--amb-sha", required=True)
    ap.add_argument("--qa-model", default="google/gemini-2.5-flash-lite", help="AMB answer and judge model")
    ap.add_argument("--prices", type=Path, help="JSON {model: {prompt_per_m, completion_per_m}} instead of fetching")
    ap.add_argument("--available-usd", type=float, help="budget left for this task (cap - ledger - reserve)")
    ap.add_argument("--out", required=True, type=Path)
    a = ap.parse_args()

    models = [RETAIN_MODEL, EMB_MODEL, a.qa_model]
    prices = json.loads(a.prices.read_text()) if a.prices else fetch_prices(models)
    pm = pilot_model(a.pilot)
    calls = pm.pop("_calls")
    predicted = sum(cost(prices, RETAIN_MODEL, pm["retain_prompt_fixed_tokens"] + c["chunk"],
                         pm["retain_completion_line"]["intercept"] + pm["retain_completion_line"]["per_chunk_token"] * c["chunk"])
                    for c in calls)
    pm["retain_model_check"] = {"pilot_actual_usd": pm["retain_cost_usd"], "model_predicted_usd": round(predicted, 6)}

    splits = {}
    for data in a.data:
        name = Path(data).stem
        dataset = name.split("-", 1)[0]
        pub = published(a.published, dataset)
        est = estimate(data, pm, pub, prices, a.qa_model)
        units = est["units"]
        cum, prefix = 0.0, []
        for u in units:
            cum += u["usd"]["total"]
            prefix.append({"unit": u["unit"], "queries": u["queries"], "usd": u["usd"]["total"],
                           "cumulative_usd": round(cum, 4)})
        splits[name] = {"dataset": dataset, "published_reference": pub, "total": total(units),
                        "units_in_amb_order": prefix, "units": units}

    scopes = {}
    if "locomo-locomo10" in splits:
        scopes["locomo10_full"] = splits["locomo-locomo10"]["total"]
    lme = next((k for k in splits if k.startswith("longmemeval")), None)
    if lme:
        u = splits[lme]["units"]
        scopes["longmemeval_s_single_session_user_q20"] = total(u[:20])
        scopes["longmemeval_s_single_session_user_all"] = total(u)
    if "locomo10_full" in scopes and lme:
        d = scopes["locomo10_full"]["usd"]["total"] + scopes["longmemeval_s_single_session_user_q20"]["usd"]["total"]
        scopes["plan_default_total_usd"] = round(d, 4)

    doc = {
        "task": "P0.26",
        "amb_sha": a.amb_sha,
        "tokenizer": "o200k_base (AMB's own context_tokens are cl100k_base)",
        "chunker": f"hindsight_api fact_extraction.chunk_text({CHUNK_CHARS}, structured=None), reference venv",
        "models": {"retain": RETAIN_MODEL, "embeddings": EMB_MODEL, "answer": a.qa_model, "judge": a.qa_model},
        "prices_per_m_usd": prices,
        "pilot_measurements": pm,
        "assumptions": [
            "AMB banks have enable_observations=false, so no consolidation calls; with observations on the pilot "
            "ratio consolidation/retain cost would apply on top of retain.",
            "Answer context = mean context_tokens of AMB's published hindsight rag run per category (cl100k); the "
            "recall budget saturates, so the bank's own facts change it little.",
            "Answer output = published reasoning + answer tokens (gemini-3.1-pro-preview) + 20; judge output = "
            "published judge_reason tokens + 15; no thinking tokens (gemini-2.5-flash-lite default).",
            "No retries counted (AMB retries only on unparseable JSON and transient errors).",
        ],
        "available_usd": a.available_usd,
        "scopes": scopes,
        "splits": splits,
    }
    a.out.parent.mkdir(parents=True, exist_ok=True)
    a.out.write_text(json.dumps(doc, indent=2, ensure_ascii=False) + "\n")
    for k, v in scopes.items():
        print(k, json.dumps(v["usd"] if isinstance(v, dict) else v))
    print(f"wrote {a.out}")
    return 0


if __name__ == "__main__":
    sys.exit(main())
