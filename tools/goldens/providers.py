"""Goldens of the providers checked through their environment: testdata/llm/providers/*.json.

Run: python -I tools/goldens/providers.py            # write the goldens
     python -I tools/goldens/providers.py --check    # regenerate, compare byte for byte

Each file is {"args": ..., "want": ...}: the arguments and the report of the oracle function providers.call
(tools/pyoracle/ns_providers.py), which runs the reference provider on its own HTTP client against a scripted
server. File names start with the provider's. "turn" names the testdata/llm/callwithtools file whose input is the
tool turn.
"""

import json
import os
import pathlib
import sys

ROOT = pathlib.Path(__file__).resolve().parents[2]
VENV_PY = ROOT / ".venv-ref" / "bin" / "python"
OUT = ROOT / "testdata" / "llm" / "providers"
TOOLS = ROOT / "testdata" / "llm" / "callwithtools"

try:
    import hindsight_api  # noqa: F401
except ImportError:
    if VENV_PY.exists() and pathlib.Path(sys.executable).resolve() != VENV_PY.resolve():
        os.execv(str(VENV_PY), [str(VENV_PY), "-I", __file__, *sys.argv[1:]])
    sys.exit("provider goldens: hindsight_api is not importable; create .venv-ref first")

sys.path.insert(0, str(ROOT / "tools" / "pyoracle"))

import logging  # noqa: E402

import ns_providers  # noqa: E402, F401
from oracle_fns import REGISTRY  # noqa: E402

P = "HINDSIGHT_API_LLM_"
MESSAGES = [{"role": "system", "content": "You extract facts."}, {"role": "user", "content": "Anna moved to Munich. Вчера шёл дождь."}]
CALL = {"messages": MESSAGES, "max_retries": 2}
RETAIN = {**CALL, "format": {"kind": "retain"}, "scope": "retain_extract_facts", "temperature": 0.1, "max_completion_tokens": 64000}
FACTS = '{"facts": []}'
TOOL_TURNS = ("R01-021", "R08-021", "R08-036")


def turns(prefix, env, answer, **more):
    """Reflect's tool turns: the first (one function forced), a middle one and the closing one."""
    for stem in TOOL_TURNS:
        g = json.loads((TOOLS / f"{stem}.json").read_text(encoding="utf-8"))
        texts = [r["choices"][0]["message"]["content"] for r in g["replies"]]
        yield f"{prefix}-{stem}", {"env": env, "turn": f"{stem}.json", "max_retries": 1, "replies": [answer(t) for t in texts], **more}


def failures(name, env, ok, error):
    """What every provider is asked about HTTP errors; error(code, message) is its error body."""
    call = {**CALL, "env": env}

    def fail(code, message="it's down", **headers):
        return {"status": code, "body": error(code, message), **({"headers": headers} if headers else {})}

    yield f"{name}-error-400", {**call, "replies": [fail(400), ok]}
    yield f"{name}-error-401", {**call, "replies": [fail(401), ok]}
    yield f"{name}-error-403", {**call, "replies": [fail(403), ok]}
    yield f"{name}-error-404", {**call, "replies": [fail(404), ok]}
    yield f"{name}-error-429-then-ok", {**call, "replies": [fail(429), fail(503), ok]}
    yield f"{name}-error-429-far-reset", {**call, "replies": [fail(429, **{"Retry-After": "7200"}), ok]}
    yield f"{name}-error-500-exhausted", {**call, "max_backoff": 1.5, "replies": [fail(500)]}
    yield f"{name}-error-502-html", {**call, "max_retries": 0, "replies": [
        {"status": 502, "body": "<html>Bad Gateway</html>", "headers": {"Content-Type": "text/html"}}]}
    yield f"{name}-error-disconnect", {**call, "replies": [{"fail": "disconnect"}, ok]}
    yield f"{name}-error-disconnect-exhausted", {**call, "max_retries": 1, "replies": [{"fail": "disconnect"}]}
    yield f"{name}-error-timeout", {**call, "replies": [{"fail": "timeout"}, ok]}
    yield f"{name}-verify", {"env": env, "verify": True, "replies": [ok]}
    yield f"{name}-verify-auth", {"env": env, "verify": True, "replies": [fail(401, "bad key")]}


def structured(name, env, answer):
    """The structured calls of every operation, soft and strict, and unusable JSON."""
    facts = answer(FACTS)
    yield f"{name}-text", {**CALL, "env": env, "scope": "reflect", "max_completion_tokens": 4096, "temperature": 0.3, "replies": [answer("ok")]}
    yield f"{name}-retain-soft", {**RETAIN, "env": env, "strict": False, "replies": [facts]}
    yield f"{name}-retain-strict", {**RETAIN, "env": env, "strict": True, "replies": [facts]}
    yield f"{name}-no-system", {**RETAIN, "env": env, "messages": MESSAGES[1:], "strict": False, "replies": [facts]}
    yield f"{name}-consolidation", {**CALL, "env": env, "format": {"kind": "consolidation", "fact_ids": ["F1", "F2"]}, "scope": "consolidation",
                                    "strict": True, "replies": [facts]}
    yield f"{name}-delta", {**CALL, "env": env, "format": {"kind": "delta"}, "scope": "mental_model_delta_ops",
                            "replies": [answer('{"operations": []}')]}
    yield f"{name}-bad-json", {**RETAIN, "env": env, "replies": [answer("not json"), answer('```json\n{"facts": [],}\n```')]}
    yield f"{name}-bad-json-exhausted", {**RETAIN, "env": env, "max_retries": 1, "replies": [answer("no facts found")]}


def openai_error(code, message):
    return {"error": {"message": message, "type": "server_error", "code": None}}


def responses():
    name = "openai-responses"
    env = {P + "PROVIDER": name, P + "API_KEY": "test-key", P + "BASE_URL": "{url}/v1"}
    usage = {"input_tokens": 90, "output_tokens": 36, "total_tokens": 126, "input_tokens_details": {"cached_tokens": 64},
             "output_tokens_details": {"reasoning_tokens": 25}}

    def message(text, **more):
        return {"type": "message", "role": "assistant", "content": [{"type": "output_text", "text": text, "annotations": []}], **more}

    def answer(*items, status="completed", **more):
        output = [message(i) if isinstance(i, str) else i for i in items]
        return {"body": {"id": "resp_1", "object": "response", "status": status, "output": output, "usage": usage, **more}}

    ok, facts = answer({"type": "reasoning", "id": "rs_1", "summary": []}, "ok"), answer(FACTS)
    yield from structured(name, env, answer)
    yield from turns(f"{name}-tools", env, answer)
    yield from turns(f"{name}-tools-soft", env, answer, strict=False)
    yield from failures(name, env, ok, openai_error)
    call = {**CALL, "env": env}
    yield f"{name}-commentary", {**call, "replies": [answer(message("Let me think.", phase="commentary"), message("the answer", phase="final_answer"),
                                                             message("more", phase="commentary"))]}
    yield f"{name}-two-messages", {**call, "replies": [answer("first", "second")]}
    yield f"{name}-empty", {**call, "replies": [answer()]}
    yield f"{name}-truncated", {**call, "replies": [answer("the ans", status="incomplete", incomplete_details={"reason": "max_output_tokens"})]}
    yield f"{name}-content-filter", {**call, "replies": [answer(status="incomplete", incomplete_details={"reason": "content_filter"})]}
    yield f"{name}-refusal", {**call, "replies": [answer({"type": "message", "role": "assistant", "content": [{"type": "refusal", "refusal": "no"}]})]}
    plain = {**env, P + "MODEL": "gpt-4.1-mini"}
    yield f"{name}-plain-model", {**RETAIN, "env": plain, "strict": True, "replies": [facts]}
    yield f"{name}-settings", {**RETAIN, "env": {
        **env, P + "BASE_URL": "{url}/openai/v1?api-version=2026-01-01", P + "MODEL": "gpt-6-sol", P + "REASONING_EFFORT": "low", P + "OPENAI_SERVICE_TIER": "flex",
        P + "CACHE_AFFINITY": "openai_prompt_cache_key", P + "DEFAULT_HEADERS": '{"X-Team": "memory"}',
        P + "EXTRA_BODY": '{"text": {"verbosity": "low"}, "reasoning": {"summary": "auto"}, "max_output_tokens": 9}',
    }, "strict": True, "replies": [facts]}
    yield f"{name}-no-key", {"env": {P + "PROVIDER": name}, "messages": MESSAGES, "replies": [ok]}


def fireworks():
    name = "fireworks"
    env = {P + "PROVIDER": name, P + "API_KEY": "test-key", P + "BASE_URL": "{url}/inference/v1"}

    def answer(text, finish="stop"):
        return {"body": {"choices": [{"index": 0, "message": {"role": "assistant", "content": text}, "finish_reason": finish}],
                         "usage": {"prompt_tokens": 90, "completion_tokens": 36, "total_tokens": 126, "prompt_tokens_details": {"cached_tokens": 64}}}}

    ok = answer("ok")
    yield from structured(name, env, answer)
    yield from turns(f"{name}-tools", env, answer)
    yield from failures(name, env, ok, openai_error)
    yield f"{name}-truncated", {**CALL, "env": env, "replies": [answer("the ans", "length")]}
    yield f"{name}-settings", {**RETAIN, "env": {**env, P + "MODEL": "accounts/fireworks/models/gpt-oss-120b", P + "REASONING_EFFORT": "low",
                                                 P + "DEFAULT_HEADERS": '{"X-Team": "memory"}', P + "EXTRA_BODY": '{"top_k": 5}'},
                               "strict": True, "replies": [answer(FACTS)]}
    yield f"{name}-no-key", {"env": {P + "PROVIDER": name}, "messages": MESSAGES, "replies": [ok]}


def cases():
    yield from responses()
    yield from fireworks()


def main():
    logging.disable(logging.CRITICAL)
    check = sys.argv[1:] == ["--check"]
    want = {}
    for name, args in cases():
        call = {k: v for k, v in args.items() if k != "turn"}
        if "turn" in args:
            call["tools"] = json.loads((TOOLS / args["turn"]).read_text(encoding="utf-8"))["input"]
        report = REGISTRY["providers.call"](json.loads(json.dumps(call)))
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
