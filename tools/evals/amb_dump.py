"""Dump AMB's own documents and queries for a dataset split as JSONL (plan P0.26, input of amb_cost.py).

Runs with the interpreter of an AMB checkout cloned at run time (AMB has no licence: never vendored):

  runs/p026/amb/.venv/bin/python -I tools/evals/amb_dump.py --amb runs/p026/amb \
      --dataset locomo --split locomo10 --out runs/p026/data/locomo-locomo10.jsonl

Each line is {"kind": "doc"|"query", ...}: documents as AMB's hindsight-http provider retains them, queries
in AMB's order with their unit and category. The dump stays under runs/ (dataset licences).
"""

import argparse
import json
import sys
from pathlib import Path


def main() -> int:
    ap = argparse.ArgumentParser()
    ap.add_argument("--amb", required=True, type=Path, help="AMB checkout")
    ap.add_argument("--dataset", required=True)
    ap.add_argument("--split", required=True)
    ap.add_argument("--category", default=None, help="query-level category filter")
    ap.add_argument("--out", required=True, type=Path)
    a = ap.parse_args()
    sys.path.insert(0, str((a.amb / "src").resolve()))
    import tiktoken
    from memory_bench import judge
    from memory_bench.dataset import get_dataset

    enc = tiktoken.get_encoding("o200k_base")
    ds = get_dataset(a.dataset)

    def prompt_tokens(q) -> tuple[int, int]:
        """o200k tokens of AMB's answer and judge prompts for q with an empty context and answer."""
        answer = ds.build_rag_prompt(q.query, "", ds.task_type, a.split, a.category, q.meta)
        fn = ds.get_judge_prompt_fn(q.meta.get("question_type") or q.meta.get("category"), meta=q.meta) \
            if hasattr(ds, "get_judge_prompt_fn") else ds.build_judge_prompt
        jp = fn(q.query, q.gold_answers, "") or judge._PROMPT.format(
            query=q.query, gold_answers="\n".join(f"- {g}" for g in q.gold_answers), answer="")
        return len(enc.encode(answer)), len(enc.encode(jp))

    queries = ds.load_queries(a.split, category=a.category)
    units = {q.user_id for q in queries}
    docs = [d for d in ds.load_documents(a.split, user_ids=units)]
    a.out.parent.mkdir(parents=True, exist_ok=True)
    with a.out.open("w", encoding="utf-8") as f:
        for d in docs:
            f.write(json.dumps({"kind": "doc", "id": d.id, "unit": d.user_id, "timestamp": d.timestamp,
                                "context": d.context, "content": d.content}, ensure_ascii=False) + "\n")
        for q in queries:
            ap_tok, jp_tok = prompt_tokens(q)
            f.write(json.dumps({"kind": "query", "id": q.id, "unit": q.user_id, "query": q.query,
                                "category": q.meta.get("category") or q.meta.get("question_type"),
                                "answer_prompt_tokens": ap_tok, "judge_prompt_tokens": jp_tok},
                               ensure_ascii=False) + "\n")
    print(f"{a.dataset}/{a.split} category={a.category}: {len(docs)} documents, {len(queries)} queries -> {a.out}")
    return 0


if __name__ == "__main__":
    raise SystemExit(main())
