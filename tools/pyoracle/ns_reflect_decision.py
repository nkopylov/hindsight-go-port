"""reflect.orchestrated: one run of the original's reflect agent with a scripted LLM, tools and decision model."""

import asyncio
import copy
import json
import zlib

from ns_config import _config_for
from oracle_fns import _hs, fn


class _Script:
    """Replies in order, the last one repeating."""

    def __init__(self, items):
        self.items, self.n = items, 0

    def next(self):
        item = self.items[min(self.n, len(self.items) - 1)]
        self.n += 1
        return copy.deepcopy(item)


class _LLM:
    provider, model = "fake", "fake-1"

    def __init__(self, a):
        self.free, self.done, self.named, self.plain = _Script(a["free"]), _Script(a["done"]), _Script(a["named"]), a["plain"]
        self.turns, self.calls = [], []

    async def call_with_tools(self, *, messages, tools, declared_tools, scope, tool_choice, max_completion_tokens, **_):
        rm = _hs("engine.response_models")
        name = tool_choice.function_name
        names = [t["function"]["name"] for t in tools]
        declared = [t["function"]["name"] for t in declared_tools]
        self.turns.append([scope, name or tool_choice.mode.value, names, declared, max_completion_tokens, copy.deepcopy(messages)])
        reply = (self.done if name == "done" else self.named if name else self.free).next()
        if "error" in reply:
            raise RuntimeError(reply["error"])
        calls = [rm.LLMToolCall(id=i, name=n, arguments=args) for i, n, args in reply.get("calls", [])]
        return rm.LLMToolCallResult(
            tool_calls=calls, content=reply.get("text"), finish_reason=reply["finish"], input_tokens=10, output_tokens=1
        )

    async def call(self, *, messages, scope, max_completion_tokens, temperature, **_):
        rm = _hs("engine.response_models")
        self.calls.append([scope, max_completion_tokens, temperature, copy.deepcopy(messages)])
        reply = self.plain[zlib.crc32(json.dumps(messages[-1]["content"]).encode()) % len(self.plain)]
        if reply is None:
            raise RuntimeError("no reply")
        return rm.LLMCallResult(content=reply, usage=rm.TokenUsage(input_tokens=5, output_tokens=2))


@fn("reflect.orchestrated")
def _orchestrated(a):
    cfg_mod = _hs("config")
    saved = cfg_mod._config_cache
    cfg_mod._config_cache = _config_for({"HINDSIGHT_API_LLM_API_KEY": "k"})
    try:
        return asyncio.run(_run(a))
    finally:
        cfg_mod._config_cache = saved


async def _run(a):
    agent, img = _hs("engine.reflect.agent"), _hs("engine.decision_rerank_interface")
    kb = _hs("engine.reflect.tools").KB_IMAGES_KEY
    llm, asked, used = _LLM(a), [], []

    def tool(name):
        script = _Script(a["tools"][name])

        async def run(*args):
            used.append([name, *args])
            out = script.next()
            if "raise" in out:
                raise RuntimeError(out["raise"])
            if pictures := out.pop("pictures", None):
                out[kb] = [img.EvidenceImage(label=p, media_type="image/png", data=p.encode()) for p in pictures]
            return out

        return run

    verdicts = _Script(a["verdicts"])

    async def sufficient(question, evidence, pictures=None):
        asked.append(["sufficient", question, evidence, [p.label for p in pictures or []]])
        verdict = verdicts.next()
        if verdict is None:
            raise RuntimeError("no verdict")
        return verdict

    async def prune(question, texts):
        asked.append(["prune", question, texts])
        if a["prune_fails"]:
            raise RuntimeError("no ranks")
        return [float(zlib.crc32(t.encode()) % 3) for t in texts]

    optional = {}
    if a["decision"]:
        optional = {"evidence_is_sufficient_fn": sufficient, "prune_evidence_fn": prune}
    limits = agent.ReflectToolTokenLimits(
        recall_max_tokens=a["recall_max_tokens"],
        recall_chunk_max_tokens=1000,
        observations_max_tokens=5000,
        mental_models_read_max_tokens=6000,
    )
    result = {}
    try:
        r = await agent.run_reflect_agent(
            llm_config=llm,
            bank_id="b",
            query=a["query"],
            bank_profile={"name": "T", "mission": "M"},
            search_mental_models_fn=tool("search_mental_models"),
            read_mental_models_fn=tool("read_mental_models"),
            search_observations_fn=tool("search_observations"),
            recall_fn=tool("recall"),
            expand_fn=tool("expand"),
            context=a["context"],
            max_iterations=a["max_iterations"],
            has_mental_models=a["pages"],
            include_observations=a["observations"],
            include_recall=a["recall"],
            budget=a["budget"],
            max_context_tokens=a["max_context_tokens"],
            answer_as_document=a["as_document"],
            tool_token_limits=limits,
            abstain=a["abstain"],
            max_llm_calls=a["max_llm_calls"],
            **optional,
        )
        result = {
            "text": r.text,
            "iterations": r.iterations,
            "tools_called": r.tools_called,
            "abstained": r.abstained,
            "scopes": sorted(c.scope for c in r.llm_trace),
            "trace": [[c.tool, c.input, c.output, c.iteration] for c in r.tool_trace],
            "cited": [r.used_memory_ids, r.used_mental_model_ids, r.used_observation_ids],
            "tokens": [r.usage.input_tokens, r.usage.output_tokens],
        }
    except Exception as e:
        result = {"class": type(e).__name__, "error": str(e)}
    return {"turns": llm.turns, "calls": llm.calls, "asked": asked, "used": used, "result": result}


def seeds():
    out = {"mental_models": [], "observations": [], "memories": []}
    names = ("search_mental_models", "read_mental_models", "search_observations", "recall", "expand")
    done = {"calls": [["d", "done", {"answer": "A"}]], "finish": "tool_calls"}
    a = {
        "query": "q", "context": "", "decision": True, "abstain": False, "as_document": False, "pages": True,
        "observations": True, "recall": True, "budget": "low", "max_iterations": 3, "max_context_tokens": 100000,
        "recall_max_tokens": 2048, "max_llm_calls": None, "prune_fails": False, "free": [done], "done": [done],
        "named": [done], "plain": ["q"], "verdicts": [True], "tools": {n: [out] for n in names},
    }
    return [("reflect.orchestrated", a, "ok")]
