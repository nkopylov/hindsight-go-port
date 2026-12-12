"""call_with_tools goldens from the reflect cassettes R01 and R08 (plan phase 5, P5.3).

Run: python -I tools/goldens/call_with_tools.py            # write the goldens
     python -I tools/goldens/call_with_tools.py --check    # regenerate, compare byte for byte

Every reflect tool turn of testdata/cassettes/p5/{R01,R08}/ that starts a turn (not a re-ask) is
turned back into the call_with_tools input that produced it: the functions from the system
prompt's declarations, the conversation from the text turns (a {"call": ...} line is an
assistant call, "Result of `x`:" a tool result), the tool choice from the closing request and,
on a free turn, the callable functions from the reply schema (a closing `done` gets the cited-id
limits reflect puts on it, with the handles its reply schema lists). The real LLMProvider.call_with_tools
of the production venv (.venv-ref) then runs on it three ways:

  openrouter-strict  the scripted upstream answers each request only from the cassette (a request
                     the cassette does not hold fails the run), so the input is the recorded one
  openrouter-soft    strict_schema=False, the upstream replays the replies the strict run got
  mock               the MockLLM provider

and testdata/llm/callwithtools/<cassette>-<seq>.json keeps the input, the request bodies, the
replies and the result of each (the mock: its call log). Tool call ids are kept with their random
12 hex digits zeroed. Backoff sleeps are skipped.

It also writes testdata/llm/toolschema/reflect_tools.json: for every tool set in
prompts/reflect/tools/, the sha256 of what tools_via_schema renders for it (declarations, the free
turn's schema and requests, each named turn's schema and requests) as json.dumps(indent=1).
"""

import argparse
import asyncio
import copy
import hashlib
import json
import os
import pathlib
import re
import sys

ROOT = pathlib.Path(__file__).resolve().parents[2]
VENV_PY = ROOT / ".venv-ref" / "bin" / "python"
OUT = ROOT / "testdata" / "llm" / "callwithtools"
TURNS = ROOT / "testdata" / "llm" / "toolschema" / "reflect_tools.json"
CASSETTES = ["R01-low-observations", "R08-format-reask"]
MARK = "\n\n## Functions\n\nYou act by calling these functions:\n\n"
REASK = "That reply does not fit the required format: "
FREE = 'Decide your next step: call exactly ONE of the declared functions. Reply with one JSON object, {"call": {"name": <function name>, "arguments": {...}}}.'
NAMED = re.compile(r"Call `([^`]+)` now(?: \([^\n]*\))?\. Reply with only its arguments, as one JSON object\.$")
RESULT = re.compile(r"(?:^|\n\n)Result of `([^`]+)`:\n")
MODEL = "openai/gpt-6-luna"
SCOPE = "reflect"
RETRY = {"max_retries": 3, "initial_backoff": 0.001, "max_backoff": 0.001}

try:
    import hindsight_api  # noqa: F401
except ImportError:
    if VENV_PY.exists() and pathlib.Path(sys.executable).resolve() != VENV_PY.resolve():
        os.execv(str(VENV_PY), [str(VENV_PY), "-I", __file__, *sys.argv[1:]])
    sys.exit("call_with_tools: hindsight_api is not importable; create .venv-ref first")

import httpx2  # noqa: E402
from hindsight_api.engine import llm_wrapper  # noqa: E402
from hindsight_api.engine.llm_interface import LLMToolChoice, LLMToolChoiceMode  # noqa: E402
from hindsight_api.engine.providers import openai_compatible_llm, tools_via_schema  # noqa: E402
from hindsight_api.engine.reflect import agent  # noqa: E402

DROPPED = ("prompt_cache_key", "stream_options", "metadata")


def chat_records(name):
    base = ROOT / "testdata" / "cassettes" / "p5" / name
    out = []
    for line in (base / "session.jsonl").read_text(encoding="utf-8").splitlines():
        s = json.loads(line)
        path = base / "chat" / f"{s['key']}.json"
        if s["endpoint"] == "chat" and path.exists():
            out.append((s, json.loads(path.read_text(encoding="utf-8"))))
    return out


def split_results(text):
    """A joined user turn as (leading text or None, [(function, result), ...])."""
    marks = list(RESULT.finditer(text))
    if not marks:
        return text, []
    lead = text[: marks[0].start()] if marks[0].start() > 0 else None
    results = []
    for i, m in enumerate(marks):
        end = marks[i + 1].start() if i + 1 < len(marks) else len(text)
        results.append((m.group(1), text[m.end() : end]))
    return lead, results


def reconstruct(body):
    msgs = body["messages"]
    system, decl = msgs[0]["content"].split(MARK, 1)
    declared = [{"type": "function", "function": fn} for fn in json.loads(decl)]
    last = msgs[-1]["content"]
    m = NAMED.search(last)
    if m:
        choice = {"mode": "named", "function_name": m.group(1)}
        tools = declared
        if m.group(1) == "done":
            tools = agent._with_cited_handles(declared, _Handles(body["response_format"]["json_schema"]["schema"]))
        head = last[: m.start()]
    else:
        assert last.endswith(FREE), last[-200:]
        choice = {"mode": "required"}
        names = [o["properties"]["name"]["enum"][0] for o in body["response_format"]["json_schema"]["schema"]["properties"]["call"]["anyOf"]]
        tools = [t for n in names for t in declared if t["function"]["name"] == n]
        head = last[: -len(FREE)]
    assert head.endswith("\n\n"), repr(head[-20:])
    turns = [*msgs[1:-1], {"role": "user", "content": head[:-2]}]
    messages = [{"role": "system", "content": system}]
    seq = 0
    pending = {}
    for t in turns:
        if t["role"] == "assistant":
            calls = []
            for line in t["content"].split("\n"):
                call = json.loads(line)["call"]
                cid = f"call_{seq}"
                seq += 1
                pending.setdefault(call["name"], []).append(cid)
                calls.append({"id": cid, "type": "function",
                              "function": {"name": call["name"], "arguments": json.dumps(call["arguments"], ensure_ascii=False)}})
            messages.append({"role": "assistant", "tool_calls": calls})
            continue
        lead, results = split_results(t["content"])
        if lead is not None:
            messages.append({"role": "user", "content": lead})
        for name, content in results:
            messages.append({"role": "tool", "tool_call_id": pending[name].pop(0), "content": content})
    inp = {"messages": messages, "tools": tools, "tool_choice": choice, "scope": SCOPE, **RETRY}
    if tools != declared:
        inp["declared_tools"] = declared
    if "max_completion_tokens" in body:
        inp["max_completion_tokens"] = body["max_completion_tokens"]
    return inp


class _Handles:
    """The presenter's handles, read back from the enum each cited-id field of the reply schema holds."""

    def __init__(self, schema):
        self.props = schema["properties"]

    def aliases(self, prefix):
        field = {v: k for k, v in agent._CITED_ID_PREFIXES.items()}[prefix]
        return self.props[field]["items"].get("enum", [])


def canon(body):
    return {k: v for k, v in body.items() if k not in DROPPED}


def zero_ids(result):
    for c in result["tool_calls"]:
        if c["id"].startswith("call_"):
            c["id"] = c["id"][:-12] + "0" * 12
    return result


async def run_provider(inp, strict, serve):
    requests = []

    async def send(self, request, **kwargs):
        body = json.loads(request.content)
        requests.append(body)
        reply = serve(body)
        return httpx2.Response(200, headers={"content-type": "application/json"},
                               content=json.dumps(reply).encode(), request=request)

    async def no_sleep(_d):
        return None

    saved = (httpx2.AsyncClient.send, openai_compatible_llm.asyncio.sleep)
    httpx2.AsyncClient.send = send
    openai_compatible_llm.asyncio.sleep = no_sleep
    try:
        llm = llm_wrapper.LLMProvider(provider="openrouter", api_key="k", base_url="", model=MODEL)
        result = await call(llm, inp, strict)
    finally:
        httpx2.AsyncClient.send, openai_compatible_llm.asyncio.sleep = saved
    return requests, result


async def call(llm, inp, strict):
    c = inp["tool_choice"]
    choice = LLMToolChoice(mode=LLMToolChoiceMode(c["mode"]), function_name=c.get("function_name"))
    res = await llm.call_with_tools(
        messages=copy.deepcopy(inp["messages"]),
        tools=inp["tools"],
        max_completion_tokens=inp.get("max_completion_tokens"),
        scope=inp["scope"],
        max_retries=inp["max_retries"],
        initial_backoff=inp["initial_backoff"],
        max_backoff=inp["max_backoff"],
        tool_choice=choice,
        declared_tools=inp.get("declared_tools"),
        strict_schema=strict,
    )
    return zero_ids(res.model_dump(mode="json"))


def case(cassette, seq, record, records):
    inp = reconstruct(record["key_obj"]["body"])
    served, counts = [], {}

    def from_cassette(body):
        for s, rec in records:
            if rec["key_obj"]["body"] == canon(body):
                n = counts.get(s["key"], 0)
                counts[s["key"]] = n + 1
                reply = rec["responses"][min(n, len(rec["responses"]) - 1)]
                assert reply["status"] == 200, reply["status"]
                served.append(reply["body"])
                return reply["body"]
        raise SystemExit(f"{cassette} seq {seq}: a request the cassette does not hold")

    strict_requests, strict_result = asyncio.run(run_provider(inp, True, from_cassette))
    replay = iter(list(served))
    soft_requests, soft_result = asyncio.run(run_provider(inp, False, lambda _b: next(replay)))

    mock = llm_wrapper.LLMProvider(provider="mock", api_key="", base_url="", model="mock-model")
    mock_result = asyncio.run(call(mock, inp, True))
    mock_calls = mock._provider_impl.get_mock_calls()
    return {
        "cassette": cassette,
        "seq": seq,
        "input": inp,
        "replies": served,
        "openrouter_strict": {"requests": strict_requests, "result": strict_result},
        "openrouter_soft": {"requests": soft_requests, "result": soft_result},
        "mock": {"calls": mock_calls, "result": mock_result},
    }


def tool_turns(tools):
    """Everything tools_via_schema renders for one set of reflect tools, in one JSON text."""
    free = LLMToolChoice(mode=LLMToolChoiceMode.REQUIRED)
    held = tools_via_schema.response_schema(tools, free)
    named = {}
    for t in tools:
        choice = LLMToolChoice.named(t["function"]["name"])
        h = tools_via_schema.response_schema(tools, choice)
        named[t["function"]["name"]] = {
            "schema": h.schema,
            "request": tools_via_schema.turn_request(tools, choice),
            "request_as_call": tools_via_schema.turn_request(tools, choice, as_call=True),
        }
    obj = {
        "declarations": tools_via_schema._declarations(tools),
        "free": {"name": held.name, "schema": held.schema, "request": tools_via_schema.turn_request(tools, free),
                 "request_as_call": tools_via_schema.turn_request(tools, free, as_call=True)},
        "named": named,
    }
    return json.dumps(obj, ensure_ascii=False, indent=1)


def reflect_tools():
    """testdata/llm/toolschema/reflect_tools.json: sha256 of tool_turns for every prompts/reflect/tools set."""
    out = {}
    for f in sorted((ROOT / "prompts" / "reflect" / "tools").glob("*.json")):
        text = tool_turns(json.loads(f.read_text(encoding="utf-8")))
        out[f.name] = hashlib.sha256(text.encode("utf-8")).hexdigest()
    return json.dumps(out, indent=1) + "\n"


def goldens():
    out = {}
    for cassette in CASSETTES:
        records = chat_records(cassette)
        for s, rec in records:
            body = rec["key_obj"]["body"]
            if MARK not in body["messages"][0]["content"] or s["occurrence"] != 1:
                continue
            if body["messages"][-1]["content"].startswith(REASK):
                continue
            name = f"{cassette.split('-')[0]}-{s['seq']:03d}.json"
            out[name] = json.dumps(case(cassette, s["seq"], rec, records), ensure_ascii=False, indent=1) + "\n"
    return out


def main() -> None:
    p = argparse.ArgumentParser()
    p.add_argument("--check", action="store_true")
    args = p.parse_args()
    files = goldens()
    turns = reflect_tools()
    if args.check:
        if not TURNS.exists() or TURNS.read_text(encoding="utf-8") != turns:
            raise SystemExit(f"stale: {TURNS.relative_to(ROOT)}")
        have = {f.name for f in OUT.glob("*.json")} if OUT.exists() else set()
        stale = [n for n, t in files.items() if not (OUT / n).exists() or (OUT / n).read_text(encoding="utf-8") != t]
        if stale or have != set(files):
            raise SystemExit(f"stale: {sorted(set(stale) | (have ^ set(files)))}")
        print(f"ok: {len(files)} goldens in {OUT.relative_to(ROOT)}")
        return
    OUT.mkdir(parents=True, exist_ok=True)
    for f in OUT.glob("*.json"):
        if f.name not in files:
            f.unlink()
    for n, t in files.items():
        (OUT / n).write_text(t, encoding="utf-8")
    TURNS.parent.mkdir(parents=True, exist_ok=True)
    TURNS.write_text(turns, encoding="utf-8")
    print(f"wrote {len(files)} goldens to {OUT.relative_to(ROOT)} and {TURNS.relative_to(ROOT)}")


if __name__ == "__main__":
    main()
