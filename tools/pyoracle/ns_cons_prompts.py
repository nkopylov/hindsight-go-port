"""Consolidation request building and the schema re-ask for gate G4.2 (plan P4.18).

consolidation.call_with_one_reask runs the real _call_with_one_reask against a fake LLM whose first
answer is the given reply, with "incomplete" the lines its completeness check returns for a validated
answer: it reports the validated answer, the re-ask request it sent, or the TypeError a text
validator raised. consolidation.render_batch runs _consolidate_batch_with_llm up to
its first LLM call and reports that call's messages.
"""

import asyncio
import copy
import datetime as dt
import json
import types

from oracle_fns import _arg, _hs, fn


def _cons():
    return _hs("engine.consolidation.consolidator")


_BASE_MESSAGES = [{"role": "system", "content": "S"}, {"role": "user", "content": "U"}]


class _Second:
    def __init__(self, first):
        self.first = first
        self.calls = 0

    async def call(self, messages=None, **kwargs):
        self.calls += 1
        if self.calls == 1:
            return types.SimpleNamespace(content=self.first)
        return types.SimpleNamespace(content={"$reask": copy.deepcopy(messages)})


@fn("consolidation.call_with_one_reask")
def _call_with_one_reask(a):
    reply = json.loads(_arg(a, "reply_json", str))
    c = _cons()
    model = c._build_fact_response_model(_arg(a, "fact_ids", list, []))
    llm = _Second(reply)
    lines = _arg(a, "incomplete", list, [])

    def incomplete(answer):
        return list(lines) if isinstance(answer, c._FactBatchResponse) else []

    try:
        out = asyncio.run(c._call_with_one_reask(llm, {"messages": copy.deepcopy(_BASE_MESSAGES)}, model, incomplete))
    except TypeError as e:
        return {"outcome": "type_error", "message": str(e)}
    if isinstance(out, dict) and "$reask" in out:
        return {"outcome": "reask", "messages": out["$reask"]}
    return {"outcome": "accepted", "response": out.model_dump(mode="json")}


class _Captured(BaseException):
    def __init__(self, messages):
        super().__init__("captured")
        self.messages = messages


class _Capture:
    async def call(self, messages=None, **kwargs):
        raise _Captured(copy.deepcopy(messages))


def _decode(v):
    if isinstance(v, dict) and len(v) == 1 and "$dt" in v:
        return dt.datetime.fromisoformat(v["$dt"])
    return v


@fn("consolidation.render_batch")
def _render_batch(a):
    c = _cons()
    MemoryFact = _hs("engine.response_models").MemoryFact
    memories = [{k: _decode(v) for k, v in m.items()} for m in _arg(a, "memories", list)]
    observations = [MemoryFact(fact_type="observation", **o) for o in _arg(a, "observations", list)]
    sources = {k: MemoryFact(id=k, fact_type="world", **v) for k, v in _arg(a, "source_facts", dict).items()}
    cfg = _arg(a, "config", dict)
    config = types.SimpleNamespace(
        llm_output_language=cfg.get("llm_output_language"),
        observations_mission=cfg.get("observations_mission"),
        default_timezone=cfg.get("default_timezone"),
        consolidation_max_attempts=1,
        consolidation_llm_max_retries=None,
        llm_temperature_consolidation=0.0,
        llm_strict_schema_consolidation=False,
        consolidation_max_completion_tokens=None,
    )
    try:
        asyncio.run(
            c._consolidate_batch_with_llm(
                _Capture(),
                memories,
                observations,
                sources,
                config,
                remaining_observation_slots=a.get("remaining_observation_slots"),
                max_observations_per_scope=_arg(a, "max_observations_per_scope", int),
                closest=a.get("closest"),
            )
        )
    except _Captured as cap:
        return {"messages": cap.messages}
    raise RuntimeError("no LLM call")


def seeds():
    return [
        ("consolidation.call_with_one_reask", {"reply_json": "[]"}, "ok"),
        ("consolidation.call_with_one_reask", {"reply_json": '{"facts": "oops", "deletes": [{}]}'}, "ok"),
        ("consolidation.call_with_one_reask", {"reply_json": '{"facts": [{"new": [1]}]}'}, "ok"),
        ("consolidation.call_with_one_reask", {"reply_json": '{"facts": [{"fact_id": "F1", "new": ["a"]}]}'}, "ok"),
        ("consolidation.call_with_one_reask", {"reply_json": '{"facts": "[]", "deletes": []}'}, "ok"),
        ("consolidation.call_with_one_reask", {"reply_json": '{"facts": []}', "incomplete": ["- fact F1, observation O1"]},
         "ok"),
        ("consolidation.render_batch", {
            "memories": [{"id": "m1", "text": "Ana moved {x}.", "mentioned_at": {"$dt": "2026-03-05T09:00:00+00:00"}}],
            "observations": [{"id": "o1", "text": "Ana lives in Lyon.", "source_fact_ids": ["s1", "s1"],
                              "mentioned_at": "2026-03-06T09:00:00+00:00"}],
            "source_facts": {"s1": {"text": "Ana said Lyon."}},
            "config": {"default_timezone": "Asia/Shanghai"},
            "max_observations_per_scope": -1,
            "closest": {"m1": ["o1", "zz"]},
        }, "ok"),
        ("consolidation.render_batch", {"memories": [], "observations": [], "source_facts": {},
                                        "config": {"observations_mission": "{{{c}}}"},
                                        "max_observations_per_scope": -1}, "ok"),
    ]
