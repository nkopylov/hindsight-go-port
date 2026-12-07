"""C7 (plan P0.19a): wire shape of the recorded gpt-6-luna chat bodies (08 §2.5, §3.2).

  c7_chat_wire.py <recordings root> <out json>

Each chat/<key>.json key_obj body is attributed to a prompt file (prompts/<area>/<name>.txt) by
the first line of its first message and checked: no temperature/seed, max_completion_tokens >= 16000
when present, provider.require_parameters true when response_format is set, and json_object + the
schema instruction in the first message (soft path) or json_schema (strict path).
"""

import json
import platform
import sys
from collections import Counter
from pathlib import Path

ROOT = Path(__file__).resolve().parents[2]
SCHEMA_INSTRUCTION = "Respond with one JSON object holding your answer, shaped as this JSON Schema"


def prompt_heads() -> list[tuple[str, str]]:
    heads = []
    for p in sorted((ROOT / "prompts").glob("*/*.txt")):
        first = p.read_text().lstrip().split("\n", 1)[0].split("{", 1)[0].strip()
        if len(first) >= 6:
            heads.append((first, f"{p.parent.name}/{p.stem}"))
    heads.sort(key=lambda h: (-len(h[0]), h[1]))
    return heads


def first_text(body: dict) -> tuple[str, str]:
    msgs = body.get("messages") or []
    if not msgs:
        return "", ""
    c = msgs[0].get("content")
    return msgs[0].get("role", ""), c if isinstance(c, str) else ""


def attribute(body: dict, heads) -> str:
    _, text = first_text(body)
    text = text.lstrip()
    for head, name in heads:
        if text.startswith(head):
            return name
    for head, name in heads:  # soft path without a system message: hint and schema come first
        if len(head) >= 15 and head in text:
            return name
    return "unknown:" + text[:40]


def main() -> int:
    rec, out = Path(sys.argv[1]), Path(sys.argv[2])
    heads = prompt_heads()
    per_prompt: dict[str, Counter] = {}
    violations = []
    total = 0
    for f in sorted(rec.glob("**/chat/*.json")):
        body = json.loads(f.read_text())["key_obj"]["body"]
        total += 1
        name = attribute(body, heads)
        rf = body.get("response_format") or {}
        role, first = first_text(body)
        c = per_prompt.setdefault(name, Counter())
        c["requests"] += 1
        c["rf:" + (rf.get("type") or "none")] += 1
        c["keys:" + ",".join(sorted(body))] += 1
        if "tools" in body:
            c["has_tools"] += 1
        mct = body.get("max_completion_tokens")
        c["max_completion_tokens:" + ("absent" if mct is None else str(mct))] += 1
        problems = []
        for k in ("temperature", "seed", "max_tokens"):
            if k in body:
                problems.append(f"{k} present")
        if mct is not None and mct < 16000:
            problems.append(f"max_completion_tokens {mct} < 16000")
        if rf and (body.get("provider") or {}).get("require_parameters") is not True:
            problems.append("provider.require_parameters not true")
        if rf.get("type") == "json_object":
            if SCHEMA_INSTRUCTION not in first:
                problems.append("json_object without the schema instruction in the first message")
            else:
                c[f"schema_in:{role}" + (":after_json_hint" if first.startswith("Return valid json only.") else "")] += 1
        if rf.get("type") == "json_schema":
            js = rf.get("json_schema") or {}
            c["json_schema:" + f"{js.get('name')}/strict={js.get('strict')}"] += 1
        if body.get("model") != "openai/gpt-6-luna":
            problems.append(f"model {body.get('model')}")
        for p in problems:
            violations.append({"file": f.relative_to(rec).as_posix(), "prompt": name, "problem": p})
    details = {"requests": total,
               "per_prompt": {k: dict(sorted(v.items())) for k, v in sorted(per_prompt.items())},
               "violations": violations}
    res = {
        "id": "C7",
        "platform": f"{platform.system().lower()}/{platform.machine()}",
        "expected": total > 0 and not violations,
        "summary": f"{total} chat bodies, {len(violations)} violation(s), {len(per_prompt)} prompt kind(s)",
        "details": details,
    }
    out.parent.mkdir(parents=True, exist_ok=True)
    out.write_text(json.dumps(res, indent=2, ensure_ascii=False) + "\n")
    print(res["summary"])
    return 0


if __name__ == "__main__":
    sys.exit(main())
