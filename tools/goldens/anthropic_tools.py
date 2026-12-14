"""call_with_tools goldens of the Anthropic provider (plan phase 2, P2.13).

Run: python -I tools/goldens/anthropic_tools.py            # write the goldens
     python -I tools/goldens/anthropic_tools.py --check    # regenerate, compare byte for byte

The inputs and replies are those of testdata/llm/callwithtools (tools/goldens/call_with_tools.py). Claude holds
every turn of a conversation to one reply shape, so a forced turn's recorded reply (its arguments) is wrapped
as {"call": {"name", "arguments"}}; a forced turn is first answered with another function, which Python
corrects. testdata/llm/callwithtools-anthropic/<case>.json keeps, strict and soft, the request bodies, the
messages of the traced calls and the result. Tool call ids keep their prefix, the 12 random digits zeroed.
"""

import argparse
import asyncio
import copy
import json
import os
import pathlib
import sys
import types

ROOT = pathlib.Path(__file__).resolve().parents[2]
VENV_PY = ROOT / ".venv-ref" / "bin" / "python"
IN = ROOT / "testdata" / "llm" / "callwithtools"
OUT = ROOT / "testdata" / "llm" / "callwithtools-anthropic"
MODEL = "claude-haiku-5-5"

try:
    import hindsight_api  # noqa: F401
except ImportError:
    if VENV_PY.exists() and pathlib.Path(sys.executable).resolve() != VENV_PY.resolve():
        os.execv(str(VENV_PY), [str(VENV_PY), "-I", __file__, *sys.argv[1:]])
    sys.exit("anthropic_tools: hindsight_api is not importable; create .venv-ref first")

import httpx2  # noqa: E402
from hindsight_api import tracing  # noqa: E402
from hindsight_api.engine import llm_wrapper  # noqa: E402
from hindsight_api.engine.llm_interface import LLMToolChoice, LLMToolChoiceMode  # noqa: E402


def reply_texts(golden):
    inp = golden["input"]
    name = inp["tool_choice"].get("function_name")
    texts = []
    if name:
        declared = inp.get("declared_tools") or inp["tools"]
        other = next(t["function"]["name"] for t in declared if t["function"]["name"] != name)
        texts.append(json.dumps({"call": {"name": other, "arguments": {"reason": "r"}}}))
    for r in golden["replies"]:
        text = r["choices"][0]["message"]["content"]
        if name:
            try:
                args = json.loads(text)
            except ValueError:
                args = None
            if isinstance(args, dict) and "call" not in args:
                text = json.dumps({"call": {"name": name, "arguments": args}}, ensure_ascii=False)
        texts.append(text)
    return texts


async def run(inp, texts, strict):
    requests, spans = [], []

    async def send(self, request, **kwargs):
        requests.append(json.loads(request.content))
        text = texts[min(len(requests), len(texts)) - 1]
        body = {"type": "message", "content": [{"type": "text", "text": text}], "stop_reason": "end_turn",
                "usage": {"input_tokens": 11, "output_tokens": 5, "cache_read_input_tokens": 3, "cache_creation_input_tokens": 2}}
        return httpx2.Response(200, headers={"content-type": "application/json"}, content=json.dumps(body).encode(), request=request)

    saved = (httpx2.AsyncClient.send, tracing.get_span_recorder)
    httpx2.AsyncClient.send = send
    tracing.get_span_recorder = lambda: types.SimpleNamespace(record_llm_call=lambda **kw: spans.append(kw["messages"]))
    try:
        llm = llm_wrapper.LLMProvider(provider="anthropic", api_key="k", base_url="", model=MODEL)
        c = inp["tool_choice"]
        res = await llm.call_with_tools(
            messages=copy.deepcopy(inp["messages"]),
            tools=inp["tools"],
            max_completion_tokens=inp.get("max_completion_tokens"),
            scope=inp["scope"],
            max_retries=0,
            tool_choice=LLMToolChoice(mode=LLMToolChoiceMode(c["mode"]), function_name=c.get("function_name")),
            declared_tools=inp.get("declared_tools"),
            strict_schema=strict,
        )
    finally:
        httpx2.AsyncClient.send, tracing.get_span_recorder = saved
    result = res.model_dump(mode="json")
    for call in result["tool_calls"]:
        call["id"] = call["id"][:-12] + "0" * 12
    return {"requests": requests, "traced_messages": spans, "result": result}


def goldens():
    out = {}
    for f in sorted(IN.glob("*.json")):
        g = json.loads(f.read_text(encoding="utf-8"))
        texts = reply_texts(g)
        obj = {"replies": texts, "strict": asyncio.run(run(g["input"], texts, True)), "soft": asyncio.run(run(g["input"], texts, False))}
        out[f.name] = json.dumps(obj, ensure_ascii=False, indent=1) + "\n"
    return out


def main() -> None:
    p = argparse.ArgumentParser()
    p.add_argument("--check", action="store_true")
    files = goldens()
    if p.parse_args().check:
        have = {f.name: f.read_text(encoding="utf-8") for f in OUT.glob("*.json")}
        if have != files:
            raise SystemExit(f"stale: {sorted(n for n in have.keys() | files.keys() if have.get(n) != files.get(n))}")
        print(f"ok: {len(files)} goldens in {OUT.relative_to(ROOT)}")
        return
    OUT.mkdir(parents=True, exist_ok=True)
    for n, t in files.items():
        (OUT / n).write_text(t, encoding="utf-8")
    print(f"wrote {len(files)} goldens to {OUT.relative_to(ROOT)}")


if __name__ == "__main__":
    main()
