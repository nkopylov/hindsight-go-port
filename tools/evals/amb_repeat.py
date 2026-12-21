"""Repeat AMB's answer and judge calls of a finished amb-run.sh run on the contexts it retrieved.

Run with the interpreter of the AMB checkout, so prompts, schemas and retries are AMB's own:

  OPENAI_BASE_URL=http://127.0.0.1:PORT/v1 OPENAI_API_KEY=dummy runs/p026/amb/.venv/bin/python \
      tools/evals/amb_repeat.py --run runs/lme133/lme133-py --split s \
      --recorded recordings/private/amb/amb-qa-longmemeval/lme133-py --out runs/lme133/lme133-py-repeat.json

The answer prompt is read from the run's recorded request, not from AMB's result file: the prompt holds the raw
recall response, which the result file does not keep. The recording labels ids; each label becomes a fixed uuid.
Per question: `rejudged` is the first answer judged again; `correct` is a new answer to the same prompt, judged.
"""

import argparse
import json
import re
import uuid
from concurrent.futures import ThreadPoolExecutor
from pathlib import Path

from memory_bench.dataset.longmemeval import LongMemEvalDataset
from memory_bench.judge import GeminiJudge
from memory_bench.llm.openai import OpenAILLM
from memory_bench.modes.rag import _OPEN_SCHEMA

LABEL = re.compile(r"⟨U[0-9]+⟩")


def recorded_prompts(session: Path) -> dict[str, str]:
    out = {}
    for path in sorted((session / "chat").glob("*.json")):
        text = json.loads(path.read_text())["key_obj"]["body"]["messages"][0]["content"]
        m = re.search(r"\n\nQuestion: (.*)\nQuestion Date: .*\n\nRetrieved Context:\n", text)
        if m:
            assert m[1] not in out, m[1]
            out[m[1]] = LABEL.sub(lambda u: str(uuid.uuid5(uuid.NAMESPACE_OID, u[0])), text)
    return out


def main() -> None:
    ap = argparse.ArgumentParser()
    ap.add_argument("--run", required=True, type=Path)
    ap.add_argument("--split", required=True)
    ap.add_argument("--recorded", required=True, type=Path)
    ap.add_argument("--out", required=True, type=Path)
    ap.add_argument("--model", default="google/gemini-2.5-flash-lite")
    a = ap.parse_args()
    result = json.loads((a.run / "amb" / "longmemeval" / a.run.name / "rag" / f"{a.split}.json").read_text())
    prompts = recorded_prompts(a.recorded)
    llm = OpenAILLM(model=a.model)
    judge, dataset = GeminiJudge(llm=llm), LongMemEvalDataset()

    def one(r: dict) -> dict:
        def verdict(answer: str) -> tuple[bool, str]:
            if not r["context"]:
                return False, "empty context"
            fn = dataset.get_judge_prompt_fn(r["meta"]["question_type"], meta=r["meta"])
            j = judge.score(r["query"], answer, r["gold_answers"], fn)
            return j.correct, j.reason

        rejudged, rejudge_reason = verdict(r["answer"])
        try:
            answer = llm.generate(prompts[r["query"]], _OPEN_SCHEMA)["answer"]
        except json.JSONDecodeError:
            answer = ""
        correct, reason = verdict(answer)
        return {"id": r["query_id"], "first": r["correct"], "rejudged": rejudged, "rejudge_reason": rejudge_reason,
                "answer": answer, "correct": correct, "judge_reason": reason}

    with ThreadPoolExecutor(4) as pool:
        rows = sorted(pool.map(one, result["results"]), key=lambda r: r["id"])
    a.out.write_text(json.dumps(rows, indent=1, ensure_ascii=False) + "\n")
    print(f"{a.run.name}: first {sum(r['first'] for r in rows)}, first answers judged again "
          f"{sum(r['rejudged'] for r in rows)}, new answers {sum(r['correct'] for r in rows)} of {len(rows)}")


if __name__ == "__main__":
    main()
