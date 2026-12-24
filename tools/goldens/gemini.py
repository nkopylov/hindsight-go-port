"""Goldens of the Gemini provider (plan phase 2, P2.14): testdata/llm/gemini/*.json.

Run: python -I tools/goldens/gemini.py            # write the goldens
     python -I tools/goldens/gemini.py --check    # regenerate, compare byte for byte

Each file is {"args": ..., "want": ...}: the arguments and the report of the oracle function gemini.call
(tools/pyoracle/ns_gemini.py), which runs the reference provider on the google-genai SDK against a scripted
server. Cases:

  op-*     the request of every operation that calls an LLM: the extraction models, consolidation, dedup, the
           mental-model delta operations, reflect's structured output, a plain text call, the startup probe
  tools-*  reflect's tool turns: the input and the replies of the testdata/llm/callwithtools file "turn" names
  cache-*  the cached system prompt: made, reused, refused, gone
  retry-*  errors, retries, the schema-in-prompt fallback, content blocks, usage fields, settings
"""

import json
import os
import pathlib
import sys

ROOT = pathlib.Path(__file__).resolve().parents[2]
VENV_PY = ROOT / ".venv-ref" / "bin" / "python"
OUT = ROOT / "testdata" / "llm" / "gemini"
TOOLS = ROOT / "testdata" / "llm" / "callwithtools"

try:
    import hindsight_api  # noqa: F401
except ImportError:
    if VENV_PY.exists() and pathlib.Path(sys.executable).resolve() != VENV_PY.resolve():
        os.execv(str(VENV_PY), [str(VENV_PY), "-I", __file__, *sys.argv[1:]])
    sys.exit("gemini goldens: hindsight_api is not importable; create .venv-ref first")

sys.path.insert(0, str(ROOT / "tools" / "pyoracle"))

import logging  # noqa: E402

from oracle_fns import REGISTRY  # noqa: E402  # before ns_gemini, which it imports too

import ns_gemini  # noqa: E402

MESSAGES = [{"role": "system", "content": "You extract facts."}, {"role": "user", "content": "Anna moved to Munich. Вчера шёл дождь."}]
LABELS = [
    {"key": "tone", "type": "value", "values": [{"value": "calm"}, {"value": "angry"}], "optional": True},
    {"key": "topic", "type": "multi-values", "values": [{"value": "work"}], "description": "What it is about"},
    {"key": "place", "type": "map", "fields": {"city": {"type": "text"}}},
]
RESPONSE_SCHEMA = {
    "type": "object",
    "properties": {
        "title": {"type": "string", "description": "A short title"},
        "score": {"type": "integer", "minimum": 0, "maximum": 10},
        "people": {"type": "array", "items": {"type": "object", "properties": {"name": {"type": "string"}}, "required": ["name"]}},
    },
    "required": ["title"],
}
SAFETY = [{"category": "HARM_CATEGORY_HARASSMENT", "threshold": "BLOCK_NONE"}]
USAGE = {"promptTokenCount": 90, "candidatesTokenCount": 11, "cachedContentTokenCount": 64, "thoughtsTokenCount": 25, "totalTokenCount": 126}


def answer(text, finish="STOP", usage=None):
    return {"body": ns_gemini.reply(text, finish, usage)}


def failure(code, status, message="it's down"):
    return {"status": code, "body": {"error": {"code": code, "message": message, "status": status}}}


def cases():
    ok, facts = answer("ok"), answer('{"facts": []}')
    call = {"messages": MESSAGES, "max_retries": 2}
    retain = {**call, "format": {"kind": "retain"}, "scope": "retain_extract_facts", "temperature": 0.1, "max_completion_tokens": 64000}
    for name, config in {
        "concise": {},
        "verbose": {"mode": "verbose"},
        "verbatim": {"mode": "verbatim", "causal": False},
        "labels": {"entity_labels": LABELS, "free_form": False},
        "pattern-optdims": {"pattern": True, "optdims": True},
    }.items():
        yield f"op-retain-{name}", {**retain, "format": {"kind": "retain", "config": config}, "replies": [facts]}
    yield "op-consolidation", {**call, "format": {"kind": "consolidation", "fact_ids": ["F1", "F2"]}, "scope": "consolidation", "replies": [facts]}
    yield "op-consolidation-dedup", {**call, "format": {"kind": "dedup"}, "scope": "consolidation_dedup", "temperature": 0.0,
                                     "replies": [answer('{"action": "keep", "text": "", "reason": ""}')]}
    yield "op-delta", {**call, "format": {"kind": "delta"}, "scope": "mental_model_delta_ops", "replies": [answer('{"operations": []}')]}
    yield "op-structured", {**call, "format": {"kind": "structured", "schema": RESPONSE_SCHEMA}, "scope": "reflect_structured",
                            "replies": [answer('{"title": "t"}', usage=USAGE)]}
    yield "op-structured-open-object", {**call, "format": {"kind": "structured", "schema": {"properties": {"any": {"type": "object"}}}},
                                        "scope": "reflect_structured", "replies": [ok]}
    yield "op-text", {**call, "scope": "reflect", "max_completion_tokens": 4096, "replies": [ok]}
    yield "op-verify", {"verify": True, "safety": SAFETY, "replies": [ok]}
    yield "op-verify-auth", {"verify": True, "replies": [failure(403, "PERMISSION_DENIED", "API key not valid")]}

    for path in sorted(TOOLS.glob("*.json")):
        g = json.loads(path.read_text(encoding="utf-8"))
        texts = [r["choices"][0]["message"]["content"] for r in g["replies"]]
        turn = {"turn": path.name, "max_retries": 1}
        yield f"tools-{path.stem}", {**turn, "replies": [answer(t, usage=USAGE) for t in texts]}
        if path.stem == "R08-021":
            yield "tools-correction", {**turn, "replies": [answer('{"call": {"name": "nope"}}'), *[answer(t) for t in texts]]}
            yield "tools-prose", {**turn, "replies": [answer("I would rather talk.")]}

    yield "retry-schema-in-prompt", {**retain, "replies": [answer("not json"), answer("still not"), facts]}
    yield "retry-schema-in-prompt-delta", {**call, "format": {"kind": "delta"}, "replies": [answer("not json"), answer('{"operations": []}')]}
    yield "retry-invalid-json-last", {**retain, "max_retries": 1, "replies": [answer("not json")]}
    yield "retry-truncated-repaired", {**retain, "replies": [answer('{"facts": [{"what": "Anna', "MAX_TOKENS", USAGE)]}
    yield "retry-400", {**retain, "replies": [failure(400, "INVALID_ARGUMENT"), facts]}
    yield "retry-401", {**retain, "replies": [failure(401, "UNAUTHENTICATED"), facts]}
    yield "retry-404", {**call, "replies": [failure(404, "NOT_FOUND"), ok]}
    yield "retry-429-then-ok", {**call, "replies": [failure(429, "RESOURCE_EXHAUSTED"), failure(503, "UNAVAILABLE"), ok]}
    yield "retry-503-exhausted", {**call, "max_backoff": 1.5, "replies": [failure(503, "UNAVAILABLE")]}
    yield "retry-502-html", {**call, "max_retries": 0, "replies": [{"status": 502, "body": "<html>Bad Gateway</html>", "content_type": "text/html"}]}
    yield "retry-empty", {**call, "replies": [{"body": {"candidates": [{"finishReason": "MAX_TOKENS"}], "usageMetadata": USAGE}}]}
    yield "retry-blocked-answer", {**call, "replies": [{"body": {"candidates": [{"finishReason": "SAFETY"}], "usageMetadata": {"promptTokenCount": 9}}}]}
    yield "retry-blocked-prompt", {**call, "replies": [{"body": {"promptFeedback": {"blockReason": "PROHIBITED_CONTENT"}}}]}
    yield "retry-deadline-once", {**call, "replies": [{"fail": "timeout"}, ok]}
    yield "retry-deadline-budget", {**call, "max_retries": 10, "replies": [{"fail": "timeout"}]}
    yield "retry-reconnect", {**call, "replies": [{"fail": "disconnect"}, ok]}
    yield "retry-reconnect-failed", {**call, "replies": [{"fail": "disconnect"}]}
    yield "settings-bank-safety", {**call, "safety": SAFETY, "bank_safety": [{"category": "HARM_CATEGORY_HATE_SPEECH", "threshold": "OFF"}], "replies": [ok]}
    yield "settings-extra-body", {**call, "temperature": 0.2, "service_tier": "flex", "replies": [ok],
                                  "extra_body": {"temperature": 0.9, "top_p": 1, "topK": 40, "seed": 7, "thinking_config": {"thinking_budget": 0}}}

    cached = {**retain, "prompt_cache": True}
    kept = {"body": {"name": "cachedContents/abc", "model": "models/gemini-2.5-flash", "usageMetadata": {"totalTokenCount": 1200}}}
    hit = answer('{"facts": []}', usage=USAGE)
    yield "cache-reused", {**cached, "calls": 3, "safety": SAFETY, "replies": [kept, hit]}
    yield "cache-no-schema", {**call, "prompt_cache": True, "replies": [kept, ok]}
    yield "cache-too-small", {**cached, "replies": [failure(400, "INVALID_ARGUMENT", "Cached content is too small. total_token_count=8, min_total_token_count=1024"), facts]}
    yield "cache-create-refused", {**cached, "replies": [failure(403, "PERMISSION_DENIED"), facts]}
    yield "cache-gone", {**cached, "calls": 2, "replies": [kept, failure(403, "PERMISSION_DENIED", "CachedContent not found (or permission denied)"),
                                                         facts, {"body": {"name": "cachedContents/new"}}, hit]}
    yield "cache-call-400", {**cached, "replies": [kept, failure(400, "INVALID_ARGUMENT"), failure(400, "INVALID_ARGUMENT")]}
    yield "cache-invalid-json", {**cached, "replies": [kept, answer("not json"), answer("still not"), hit]}
    yield "cache-429", {**cached, "replies": [kept, failure(429, "RESOURCE_EXHAUSTED"), hit]}


def main():
    logging.disable(logging.CRITICAL)
    check = sys.argv[1:] == ["--check"]
    want = {}
    for name, args in cases():
        call = {k: v for k, v in args.items() if k != "turn"}
        if "turn" in args:
            call["tools"] = json.loads((TOOLS / args["turn"]).read_text(encoding="utf-8"))["input"]
        report = REGISTRY["gemini.call"](json.loads(json.dumps(call)))
        want[f"{name}.json"] = json.dumps({"args": args, "want": report}, ensure_ascii=False, indent=1) + "\n"
    if not check:
        OUT.mkdir(parents=True, exist_ok=True)
        for old in OUT.glob("*.json"):
            old.unlink()
        for name, text in want.items():
            (OUT / name).write_text(text, encoding="utf-8")
        print(f"{len(want)} goldens in {OUT.relative_to(ROOT)}")
        return 0
    have = {p.name: p.read_text(encoding="utf-8") for p in OUT.glob("*.json")}
    bad = sorted(n for n in want.keys() | have.keys() if want.get(n) != have.get(n))
    for n in bad:
        print(f"differs: {n}")
    print(f"{len(want)} goldens, {len(bad)} differ")
    return 1 if bad else 0


if __name__ == "__main__":
    sys.exit(main())
