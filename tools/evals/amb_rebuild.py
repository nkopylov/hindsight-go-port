"""Rebuild an AMB result file from a run's recorded judge calls, for a run that AMB aborted (plan P0.26, H-29).

  python3 -I tools/evals/amb_rebuild.py --recordings recordings/private/amb/amb-qa-locomo/conv-42 \
      --session runs/p026/locomo/conv-42/qa/session.jsonl --data runs/p026/data/locomo-locomo10.jsonl \
      --unit conv-42 --out runs/p026/locomo/conv-42/amb/locomo/conv-42/rag/locomo10.json

Only fixtures whose key the run's session.jsonl lists are read, and of each only the occurrences that run made.
Per question the last judge verdict counts (AMB retries a judge call only on unparseable JSON). A question with
no judge call is scored wrong with an empty answer, as amb-run.sh's runtime fix does.
"""

import argparse
import json
import re
from collections import defaultdict
from pathlib import Path

JUDGE = re.compile(r"\nQuestion: (.*?)\nGold answer: (.*?)\nGenerated answer: (.*?)\nFirst, provide", re.S)


def main() -> int:
    ap = argparse.ArgumentParser()
    ap.add_argument("--recordings", required=True, type=Path)
    ap.add_argument("--session", required=True, type=Path)
    ap.add_argument("--data", required=True, type=Path)
    ap.add_argument("--unit", required=True)
    ap.add_argument("--out", required=True, type=Path)
    a = ap.parse_args()

    made = defaultdict(int)
    for line in a.session.open():
        e = json.loads(line)
        if e["source"] == "upstream" and e["status"] == 200:
            made[e["key"]] += 1
    verdicts = defaultdict(list)
    for key, n in made.items():
        fx = json.loads((a.recordings / "chat" / f"{key}.json").read_text())
        prompt = fx["key_obj"]["body"]["messages"][0]["content"]
        m = JUDGE.search(prompt, prompt.rfind("\nQuestion: "))  # the judge prompt opens with a worked example
        if not m:
            continue
        for resp in fx["responses"][:n]:
            try:
                v = json.loads(resp["body"]["choices"][0]["message"]["content"])
            except (ValueError, KeyError, TypeError):
                continue
            verdicts[m.group(1)].append({"gold": m.group(2), "answer": m.group(3), **v})

    queries = [q for q in map(json.loads, a.data.open()) if q["kind"] == "query" and q["unit"] == a.unit]
    results = []
    for q in queries:
        v = verdicts.get(q["query"], [{}])[-1]
        results.append({"query_id": q["id"], "query": q["query"], "answer": v.get("answer", ""),
                        "gold_answers": [v["gold"]] if "gold" in v else [], "correct": bool(v.get("correct")),
                        "judge_reason": v.get("reason", "H-29: no parseable answer after retries, no judge call"),
                        "context_tokens": None,
                        "meta": {"sample_id": a.unit, "category": q["category"], "rebuilt_from_recordings": True}})
    correct = sum(r["correct"] for r in results)
    doc = {"dataset": "locomo", "split": a.out.stem, "run_name": a.unit, "mode": "rag",
           "memory_provider": "hindsight-http", "answer_llm": "openai:google/gemini-2.5-flash-lite",
           "judge_llm": "openai:google/gemini-2.5-flash-lite", "total_queries": len(results), "correct": correct,
           "accuracy": correct / len(results), "rebuilt_from_recordings": str(a.recordings), "results": results}
    a.out.parent.mkdir(parents=True, exist_ok=True)
    a.out.write_text(json.dumps(doc, indent=2, ensure_ascii=False) + "\n")
    print(f"{a.unit}: {len(results)} questions, {sum(1 for q in queries if q['query'] in verdicts)} judged, "
          f"{correct} correct -> {a.out}")
    return 0


if __name__ == "__main__":
    raise SystemExit(main())
