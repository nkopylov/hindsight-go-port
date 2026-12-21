"""Render the golden outputs of the hindsight-api-slim prompt builders (the reference version) over a fixed case matrix.

Run with the reference interpreter from the repository root:

    .venv-ref/bin/python -I tools/prompts/render_goldens.py            # (re)write testdata/prompts/**
    .venv-ref/bin/python -I tools/prompts/render_goldens.py --check    # verify, write nothing

Outputs (all generated, all byte-deterministic):

* ``testdata/prompts/cases.jsonl`` -- one case per line: ``{"id", "builder", "args"[, "expect_error"]}``.
  ``args`` is plain JSON; two tagged objects stand for Python values: ``{"$dt": iso}`` (datetime) and
  ``{"$uuid": s}`` (uuid.UUID). Time zones are IANA names, ``"+HH:MM"`` for a fixed offset, null for the
  builder's default. ``now`` (reflect builders) is the pinned clock.
* ``testdata/prompts/golden/<builder>/<nnnn>.out`` -- the builder's output, by the builder's form:
  ``text`` raw UTF-8 bytes; ``messages`` RFC 8785 canonical JSON of the message list; ``json`` the value as
  ``json.dumps(v, ensure_ascii=False, indent=1)`` (key order is part of the contract); ``error``
  ``{"error_class":"<Python class>"}``. No newline is added.
* ``testdata/prompts/golden.lock.json`` -- per case: form, bytes, sha256; plus the coverage report.

The clock is pinned by replacing ``reflect.prompts.datetime`` (not libfaketime), so goldens do not depend on
the host. Builders that only exist inline in an async LLM path (consolidation batch, delta re-ask, structured
output, length rewrite) run for real against a fake LLM that records the messages of the call it is asked for.
The ``mock.*`` builders are the MockLLM parity tables (P2.4): the real ``MockLLM`` (canned facts, canned
consolidation, response precedence, sticky exception, tool calls) with its call log.
"""

from __future__ import annotations

import argparse
import asyncio
import copy
import hashlib
import json
import logging
import os
import sys
import uuid
from datetime import datetime, timedelta, timezone
from pathlib import Path
from types import SimpleNamespace
from typing import Any, Callable
from zoneinfo import ZoneInfo

REPO = Path(__file__).resolve().parents[2]
OUT = REPO / "testdata" / "prompts"
CASES = OUT / "cases.jsonl"
GOLDEN = OUT / "golden"
LOCK = OUT / "golden.lock.json"
DEFAULT_NOW = "2026-11-08T06:35:27.123456+00:00"
MIN_CASES = 380


def _prepare_env() -> None:
    # Same pinning as extract.py: config defaults only, no host HINDSIGHT_* leaking in.
    for key in list(os.environ):
        if key.startswith("HINDSIGHT_"):
            del os.environ[key]
    os.environ["HINDSIGHT_API_EMBEDDINGS_PROVIDER"] = "openai"
    os.environ["HINDSIGHT_API_RERANKER_PROVIDER"] = "flashrank"
    os.environ["TZ"] = "UTC"


_prepare_env()
logging.disable(logging.CRITICAL)

import hindsight_api  # noqa: E402
from hindsight_api.config import _get_raw_config  # noqa: E402
from hindsight_api.engine import llm_wrapper  # noqa: E402
from hindsight_api.engine.consolidation import consolidator as cons  # noqa: E402
from hindsight_api.engine.consolidation import prompts as cprompts  # noqa: E402
from hindsight_api.engine.llm_interface import LLMToolChoice, LLMToolChoiceMode  # noqa: E402
from hindsight_api.engine.providers.mock_llm import MockLLM  # noqa: E402
from hindsight_api.engine.providers import tools_via_schema as tvs  # noqa: E402
from hindsight_api.engine.reflect import agent as ragent  # noqa: E402
from hindsight_api.engine.reflect import delta_ops  # noqa: E402
from hindsight_api.engine.reflect import prompts as rprompts  # noqa: E402
from hindsight_api.engine.reflect.structured_doc import StructuredDocument  # noqa: E402
from hindsight_api.engine.reflect.tools_schema import get_reflect_tools  # noqa: E402
from hindsight_api.engine.response_models import MemoryFact, TokenUsage  # noqa: E402
from hindsight_api.engine.retain import fact_extraction as fe  # noqa: E402


class Fail(Exception):
    pass


def sha256(data: bytes) -> str:
    return hashlib.sha256(data).hexdigest()


# ---------------------------------------------------------------- argument decoding


def decode(v: Any) -> Any:
    if isinstance(v, dict):
        if len(v) == 1 and "$dt" in v:
            return datetime.fromisoformat(v["$dt"])
        if len(v) == 1 and "$uuid" in v:
            return uuid.UUID(v["$uuid"])
        return {k: decode(x) for k, x in v.items()}
    if isinstance(v, list):
        return [decode(x) for x in v]
    return v


def tzinfo_of(name: str | None):
    if name is None:
        return timezone.utc
    if name[:1] in "+-":
        sign = -1 if name[0] == "-" else 1
        hh, mm = name[1:].split(":")
        return timezone(sign * timedelta(hours=int(hh), minutes=int(mm)))
    return ZoneInfo(name)


class _FrozenDatetime(datetime):
    instant: datetime = datetime.fromisoformat(DEFAULT_NOW)

    @classmethod
    def now(cls, tz=None):  # type: ignore[override]
        return cls.instant.astimezone(tz) if tz is not None else cls.instant.replace(tzinfo=None)


rprompts.datetime = _FrozenDatetime


def _pin_clock(args: dict) -> None:
    _FrozenDatetime.instant = datetime.fromisoformat(args.get("now") or DEFAULT_NOW)


# ---------------------------------------------------------------- fake LLM


class _Captured(BaseException):
    def __init__(self, messages: list[dict]):
        super().__init__("captured")
        self.messages = messages


class _FakeLLM:
    """Answers with ``replies`` in turn, then records the next call's messages and stops the builder."""

    def __init__(self, replies: list[Any]):
        self.replies = list(replies)

    async def call(self, messages=None, **kwargs):
        if self.replies:
            return SimpleNamespace(content=self.replies.pop(0), usage=TokenUsage())
        raise _Captured(copy.deepcopy(messages))


def _capture(make: Callable[[_FakeLLM], Any], replies: list[Any]) -> list[dict]:
    llm = _FakeLLM(replies)
    try:
        asyncio.run(make(llm))
    except _Captured as c:
        return c.messages
    raise Fail("builder returned without the expected LLM call")


# ---------------------------------------------------------------- builders

RETAIN_CONFIG_FIELDS = (
    "retain_extraction_mode",
    "retain_extract_causal_links",
    "llm_supports_string_pattern",
    "retain_optional_fact_dimensions",
    "entity_labels",
    "entities_allow_free_form",
    "llm_output_language",
    "retain_custom_instructions",
    "retain_mission",
)


def _retain_config(overrides: dict) -> SimpleNamespace:
    # Server defaults of the bank-configurable fields, i.e. a bank with no overrides.
    base = _get_raw_config()
    cfg = {k: getattr(base, k) for k in RETAIN_CONFIG_FIELDS}
    unknown = set(overrides) - set(cfg)
    if unknown:
        raise Fail(f"unknown retain config keys {sorted(unknown)}")
    cfg.update(overrides)
    return SimpleNamespace(**cfg)


def b_retain_extraction_prompt(a: dict) -> str:
    return fe._build_extraction_prompt_and_schema(_retain_config(a["config"])).system_prompt


def b_retain_chunk_parts(a: dict) -> list[dict]:
    parts = fe.build_chunk_prompt_parts(
        _retain_config(a["config"]),
        chunk=a["chunk"],
        chunk_index=a["chunk_index"],
        total_chunks=a["total_chunks"],
        event_date=decode(a["event_date"]),
        context=a["context"],
        metadata=a["metadata"],
        agent_name=a["agent_name"],
    )
    return [{"role": "system", "content": parts.system_prompt}, {"role": "user", "content": parts.user_message}]


def b_retain_shape_repair(a: dict) -> str | None:
    schema = fe._build_extraction_prompt_and_schema(_retain_config(a["config"])).response_schema
    return fe._shape_repair_message(a["unreadable"], a["total"], a["foreign_keys"], fe._expected_fact_keys(schema))


def b_reask_messages(a: dict) -> list[dict]:
    return llm_wrapper.reask_messages(a["messages"], decode(a["reply"]), a["correction"])


def _mock_response_format(spec: str | None) -> Any:
    if spec is None:
        return None
    if spec == "retain":
        return fe._build_extraction_prompt_and_schema(_retain_config({})).response_schema
    if spec.startswith("consolidation:"):
        ids = [x for x in spec.split(":", 1)[1].split(",") if x]
        return cons._build_fact_response_model(ids)
    if spec == "dedup":
        return cons._DedupDecision
    if spec == "delta":
        return delta_ops.DeltaOperationList
    if spec == "token_usage":
        return TokenUsage
    raise Fail(f"unknown mock response_format {spec}")


def _mock_value(v: Any) -> Any:
    if hasattr(v, "model_dump"):
        return {"$model": type(v).__name__, "value": v.model_dump(mode="json")}
    return v


def b_mock_build_facts(a: dict) -> dict:
    return MockLLM._build_mock_facts(a["messages"])


def b_mock_build_consolidation(a: dict) -> Any:
    return _mock_value(MockLLM._build_mock_consolidation(a["messages"], _mock_response_format(a["response_format"])))


def _mock_llm(setup: dict) -> MockLLM:
    llm = MockLLM(provider="mock", api_key="", base_url="", model="mock-model")
    if setup.get("mock_response") is not None:
        llm.set_mock_response(setup["mock_response"])
    if setup.get("mock_exception"):
        llm.set_mock_exception(RuntimeError(setup["mock_exception"]))
    return llm


def b_mock_call(a: dict) -> dict:
    llm = _mock_llm(a["setup"])
    results = []
    for c in a["calls"]:
        kwargs = dict(c)
        kwargs["response_format"] = _mock_response_format(c.get("response_format"))
        try:
            r = asyncio.run(llm.call(**kwargs))
        except Exception as exc:  # noqa: BLE001 -- the sticky exception is part of the contract
            results.append({"error_class": type(exc).__name__, "message": str(exc)})
        else:
            results.append({"content": _mock_value(r.content), "usage": r.usage.model_dump(mode="json")})
    return {"results": results, "calls": llm.get_mock_calls()}


def b_mock_call_with_tools(a: dict) -> dict:
    llm = _mock_llm(a["setup"])
    tools = [{"type": "function", "function": {"name": n, "parameters": {"type": "object", "properties": {}}}} for n in a["tools"]]
    results = []
    for c in a["calls"]:
        try:
            r = asyncio.run(
                llm.call_with_tools(messages=c["messages"], tools=tools, tool_choice=_choice(c["tool_choice"]), scope=c.get("scope", "tools"))
            )
        except Exception as exc:  # noqa: BLE001
            results.append({"error_class": type(exc).__name__, "message": str(exc)})
        else:
            results.append(
                {
                    "content": r.content,
                    "tool_calls": [{"id": t.id, "name": t.name, "arguments": t.arguments} for t in r.tool_calls],
                    "finish_reason": r.finish_reason,
                    "input_tokens": r.input_tokens,
                    "output_tokens": r.output_tokens,
                }
            )
    return {"results": results, "calls": llm.get_mock_calls()}


def b_consolidation_system(a: dict) -> str:
    return cprompts.build_consolidation_system_prompt(a["llm_output_language"])


def b_consolidation_input(a: dict) -> str:
    return cprompts.build_consolidation_input(
        a["facts_text"],
        a["observations_text"],
        a["observations_mission"],
        a["observation_capacity_note"],
        a["timezone_name"],
    )


def _cons_config(c: dict) -> SimpleNamespace:
    return SimpleNamespace(
        llm_output_language=c.get("llm_output_language"),
        observations_mission=c.get("observations_mission"),
        default_timezone=c.get("default_timezone"),
        consolidation_max_attempts=1,
        consolidation_llm_max_retries=None,
        llm_temperature_consolidation=0.0,
        llm_strict_schema_consolidation=False,
        consolidation_max_completion_tokens=None,
    )


def _cons_batch(a: dict, replies: list[Any]) -> list[dict]:
    memories = decode(a["memories"])
    observations = [MemoryFact(**o) for o in a["observations"]]
    sources = {s["id"]: MemoryFact(**s) for s in a["source_facts"]}

    def make(llm):
        return cons._consolidate_batch_with_llm(
            llm,
            memories,
            observations,
            sources,
            _cons_config(a["config"]),
            remaining_observation_slots=a["remaining_observation_slots"],
            max_observations_per_scope=a["max_observations_per_scope"],
            closest=a["closest"],
        )

    return _capture(make, replies)


def b_consolidation_batch(a: dict) -> list[dict]:
    return _cons_batch(a, [])


def b_consolidation_reask(a: dict) -> list[dict]:
    return _cons_batch(a, [decode(a["first_reply"])])


def b_consolidation_dedup(a: dict) -> str:
    return cons._DEDUP_PROMPT.format(new=a["new"], existing=a["existing"])


def b_consolidation_prompt_time(a: dict) -> str | None:
    return cons._prompt_time(decode(a["value"]), tzinfo_of(a["tz"]))


def b_reflect_system_for_tools(a: dict) -> str:
    _pin_clock(a)
    return rprompts.build_system_prompt_for_tools(
        a["bank_profile"],
        context=a["context"],
        directives=a["directives"],
        has_mental_models=a["has_mental_models"],
        include_observations=a["include_observations"],
        budget=a["budget"],
        answer_as_document=a["answer_as_document"],
        llm_output_language=a["llm_output_language"],
        answer_ready=a["answer_ready"],
    )


def b_reflect_agent_user(a: dict) -> str:
    _pin_clock(a)
    return rprompts.build_agent_user_prompt(a["query"], a["llm_output_language"], a["mission"])


def b_reflect_final_system(a: dict) -> str:
    _pin_clock(a)
    return rprompts.build_final_system_prompt(
        a["mission"], a["llm_output_language"], a["directives"], tzinfo_of(a["tz"])
    )


def b_reflect_final_prompt(a: dict) -> str:
    return rprompts.build_final_prompt(
        a["query"],
        decode(a["context_history"]),
        a["bank_profile"],
        additional_context=a["additional_context"],
        max_context_tokens=a["max_context_tokens"],
        max_tokens=a["max_tokens"],
        llm_output_language=a["llm_output_language"],
    )


def b_reflect_done_request(a: dict) -> str:
    return rprompts.build_done_request_prompt(
        a["query"], a["max_tokens"], a["llm_output_language"], as_document=a["as_document"]
    )


def b_reflect_claims_prompt(a: dict) -> str:
    return rprompts.build_chunk_claims_prompt(a["query"], decode(a["chunk"]))


def b_reflect_reduce_prompt(a: dict) -> str:
    return rprompts.build_reduce_prompt(
        a["query"],
        a["claim_sections"],
        a["bank_profile"],
        additional_context=a["additional_context"],
        max_tokens=a["max_tokens"],
        llm_output_language=a["llm_output_language"],
    )


def b_reflect_split_context_history(a: dict) -> list:
    return rprompts.split_context_history(a["context_history"], a["max_context_tokens"])


def b_reflect_mm_refresh_context(a: dict) -> str:
    return rprompts.build_mental_model_refresh_context(a["name"], delta=a["delta"])


def b_reflect_disposition_line(a: dict) -> str:
    return rprompts.bank_disposition_line(a["bank_profile"])


def b_reflect_structured_output(a: dict) -> list[dict]:
    return _capture(
        lambda llm: ragent._generate_structured_output(a["answer"], a["response_schema"], llm, "golden", None), []
    )


def b_reflect_length_rewrite(a: dict) -> list[dict]:
    doc = StructuredDocument.model_validate(a["document"]) if a["document"] is not None else None
    return _capture(
        lambda llm: ragent._rewrite_to_length_budget(a["answer"], doc, a["max_tokens"], llm, question=a["question"]),
        a["replies"],
    )


def b_delta_prompt(a: dict) -> str:
    return rprompts.build_structured_delta_prompt(
        current_document_json=a["current_document_json"],
        supporting_facts=a["supporting_facts"],
        source_query=a["source_query"],
        max_output_tokens=a["max_output_tokens"],
        max_input_tokens=a["max_input_tokens"],
        document_tokens=a["document_tokens"],
        document_budget=a["document_budget"],
    )


def b_retraction_prompt(a: dict) -> str:
    return rprompts.build_structured_retraction_prompt(
        current_document_json=a["current_document_json"],
        retracted_facts=a["retracted_facts"],
        surviving_facts=a["surviving_facts"],
        source_query=a["source_query"],
        max_output_tokens=a["max_output_tokens"],
        max_input_tokens=a["max_input_tokens"],
    )


def _delta_request(a: dict) -> list[dict]:
    doc = StructuredDocument.model_validate(a["document"]) if a.get("document") is not None else None
    return _capture(
        lambda llm: delta_ops.request_delta_operations(
            llm, system_prompt=a["system_prompt"], user_prompt=a["user_prompt"], scope="mental_model_delta_ops",
            document=doc,
        ),
        [a["first_reply"]],
    )


def _tools(spec: dict) -> list[dict]:
    return get_reflect_tools(**spec)


def _choice(spec: str) -> LLMToolChoice:
    if spec.startswith("named:"):
        return LLMToolChoice.named(spec[len("named:"):])
    return LLMToolChoice(mode=LLMToolChoiceMode(spec))


def b_tools_as_text_messages(a: dict) -> list[dict]:
    return tvs.as_text_messages(a["messages"], _tools(a["tools"]))


def b_tools_turn_request(a: dict) -> str:
    return tvs.turn_request(_tools(a["tools"]), _choice(a["tool_choice"]), as_call=a["as_call"])


def b_tools_response_schema(a: dict) -> dict:
    held = tvs.response_schema(_tools(a["tools"]), _choice(a["tool_choice"]))
    return {"name": held.name, "schema": held.schema}


def b_tools_reply_violation(a: dict) -> str | None:
    tools = _tools(a["tools"])
    calls = tvs.calls_from_reply(a["content"], tools, _choice(a["tool_choice"]))
    return tvs.reply_violation(a["content"], calls, tools)


# builder -> (function, form)
BUILDERS: dict[str, tuple[Callable[[dict], Any], str]] = {
    "retain.extraction_prompt": (b_retain_extraction_prompt, "text"),
    "retain.chunk_parts": (b_retain_chunk_parts, "messages"),
    "retain.shape_repair": (b_retain_shape_repair, "json"),
    "llm.reask_messages": (b_reask_messages, "messages"),
    "consolidation.system": (b_consolidation_system, "text"),
    "consolidation.input": (b_consolidation_input, "text"),
    "consolidation.batch": (b_consolidation_batch, "messages"),
    "consolidation.reask": (b_consolidation_reask, "messages"),
    "consolidation.dedup": (b_consolidation_dedup, "text"),
    "consolidation.prompt_time": (b_consolidation_prompt_time, "json"),
    "reflect.system_for_tools": (b_reflect_system_for_tools, "text"),
    "reflect.agent_user": (b_reflect_agent_user, "text"),
    "reflect.final_system": (b_reflect_final_system, "text"),
    "reflect.final_prompt": (b_reflect_final_prompt, "text"),
    "reflect.done_request": (b_reflect_done_request, "text"),
    "reflect.claims_prompt": (b_reflect_claims_prompt, "text"),
    "reflect.reduce_prompt": (b_reflect_reduce_prompt, "text"),
    "reflect.split_context_history": (b_reflect_split_context_history, "json"),
    "reflect.mm_refresh_context": (b_reflect_mm_refresh_context, "text"),
    "reflect.disposition_line": (b_reflect_disposition_line, "text"),
    "reflect.structured_output": (b_reflect_structured_output, "messages"),
    "reflect.length_rewrite": (b_reflect_length_rewrite, "messages"),
    "delta.structured_delta_prompt": (b_delta_prompt, "text"),
    "delta.structured_retraction_prompt": (b_retraction_prompt, "text"),
    "delta.correction": (_delta_request, "messages"),
    "delta.unreachable_correction": (_delta_request, "messages"),
    "tools.as_text_messages": (b_tools_as_text_messages, "messages"),
    "tools.turn_request": (b_tools_turn_request, "text"),
    "tools.response_schema": (b_tools_response_schema, "json"),
    "tools.reply_violation": (b_tools_reply_violation, "json"),
    "mock.build_facts": (b_mock_build_facts, "json"),
    "mock.build_consolidation": (b_mock_build_consolidation, "json"),
    "mock.call": (b_mock_call, "json"),
    "mock.call_with_tools": (b_mock_call_with_tools, "json"),
}

# The builders 09 §5.2 lists; each must have at least one case.
REQUIRED_BUILDERS = (
    "retain.chunk_parts",
    "retain.extraction_prompt",
    "consolidation.system",
    "consolidation.input",
    "consolidation.batch",
    "reflect.system_for_tools",
    "reflect.agent_user",
    "reflect.final_prompt",
    "reflect.final_system",
    "reflect.done_request",
    "reflect.claims_prompt",
    "reflect.reduce_prompt",
    "reflect.split_context_history",
    "delta.structured_delta_prompt",
    "delta.structured_retraction_prompt",
    "delta.correction",
    "delta.unreachable_correction",
    "retain.shape_repair",
    "llm.reask_messages",
    "tools.as_text_messages",
    "tools.turn_request",
)

# ---------------------------------------------------------------- value pools

MISSIONS = [
    None,
    "",
    "Track the family's appointments and who handles each one.",
    'Use {x} and {{y}} literally; JSON like {"a": 1}.',
    "Миссия: помнить всё о семье — врачи, школа, «Verein».",
    "  Focus on work projects.  \n\t",
    "Bräuche ✅ und Termine 🗓️ der Familie Müller",
]
LANGS = [None, "German"]
CHUNKS = [
    "Anna started at Siemens in Munich on Monday. She said: \"I'll take the S-Bahn.\"",
    "Вчера Маша записалась к стоматологу на 14 ноября, 9:30. Оплата — 120 €.",
    "Der Verein trifft sich jeden Dienstag um 19 Uhr im Gemeindehaus; Beitrag 48 €/Jahr.",
    "Logs: {\"level\": \"warn\"} and {{template}}\r\nline two line three\x00\x1b[0m end",
    "👨‍👩‍👧 Family trip: Zürich → Wien, 3 nights. Café naïve combining é.",
]
EVENT_DATES = [
    None,
    {"$dt": "2026-11-08T14:35:00"},
    {"$dt": "2026-11-08T14:35:00+08:00"},
    {"$dt": "2026-03-01T00:00:00.123456+00:00"},
    {"$dt": "2024-02-29T23:59:59-05:00"},
]
METADATAS = [None, {}, {"source": "telegram", "chat": "Семья"}, {"z": "1", "a": "two words\nsecond line"}]
AGENTS = [None, "Hermes", "Ассистент"]
CONTEXTS = ["", "Family chat, November", "контекст с {скобками}"]

LABELS_CLASSIFICATION = {
    "attributes": [
        {
            "key": "topic",
            "description": "What the fact is about",
            "type": "value",
            "values": [{"value": "health", "description": "doctors, illness"}, {"value": "school"}],
        },
        {"key": "people", "description": "Named people", "type": "multi-text"},
        {
            "key": "mood",
            "description": "",
            "type": "multi-values",
            "values": [{"value": "happy"}, {"value": "sad", "description": "low mood"}],
        },
        {"key": "note", "description": "Free note", "type": "text"},
    ]
}
LABELS_MAP = {
    "attributes": [
        {
            "key": "appointment",
            "description": "A scheduled appointment",
            "type": "map",
            "fields": {
                "who": {"type": "text", "description": "person"},
                "where": {
                    "type": "map",
                    "description": "place",
                    "fields": {
                        "city": {"type": "text"},
                        "kind": {"type": "value", "values": [{"value": "clinic"}, {"value": "school"}]},
                    },
                },
                "tags": {"type": "multi-text"},
                "status": {"type": "multi-values", "values": [{"value": "planned"}, {"value": "done"}]},
                "free": {"type": "multi-values"},
                "plain": {"type": "value"},
            },
        },
        {"key": "place", "type": "map", "fields": {"name": {"type": "text", "description": "Name"}}},
    ]
}
LABELS_ENUM = {
    "attributes": [
        {
            "key": "topic",
            "description": "What the fact is about",
            "type": "value",
            "values": [{"value": "health", "description": "doctors, illness"}, {"value": "school"}],
        },
        {"key": "mood", "type": "multi-values", "values": [{"value": "happy"}, {"value": "sad", "description": "low mood"}]},
    ]
}
LABELS_TEXT = {
    "attributes": [
        {"key": "note", "description": "Free note", "type": "text"},
        {"key": "people", "description": "Named people", "type": "multi-text"},
    ]
}
# name -> (entity_labels, entities_allow_free_form)
LABEL_VARIANTS = {
    "none": (None, True),
    "classification": (LABELS_CLASSIFICATION, True),
    "map": (LABELS_MAP, True),
    "labels-only": (LABELS_CLASSIFICATION, False),
}
CUSTOM_INSTRUCTIONS = 'Always record prices in EUR; write "N/A" if unknown. Keep {braces} and {{double}} as is.'
RETAIN_MODES = {
    "concise": {"retain_extraction_mode": "concise"},
    "verbose": {"retain_extraction_mode": "verbose"},
    "verbatim": {"retain_extraction_mode": "verbatim"},
    "custom": {"retain_extraction_mode": "custom", "retain_custom_instructions": CUSTOM_INSTRUCTIONS},
    "custom-empty": {"retain_extraction_mode": "custom", "retain_custom_instructions": ""},
}
TZS = ["UTC", "Asia/Shanghai", "Etc/UTC", "+05:30", "Europe/Berlin", None]
DIRECTIVES = [
    None,
    [],
    [{"name": "Language", "content": "Always answer in Russian."}],
    [
        {"name": "Privacy", "content": "Never reveal phone numbers."},
        {"name": "", "content": "Answer in at most five sentences."},
        {"name": "Tone", "content": "Be warm {and} kind."},
    ],
    [{"name": "Empty", "content": ""}],
]
DISPOSITIONS = [
    "absent",
    {},
    {"skepticism": 3, "literalism": 3, "empathy": 3},
    {"skepticism": 1, "literalism": 5, "empathy": 2},
    {"skepticism": 5},
    {"literalism": 3},
]
BANK_NAMES = ["absent", "family", "Семья Müller"]
REFLECT_MISSIONS = [None, "", "You are the family's memory keeper.", "  Answer about {projects} and {{x}}.  ", "Миссия банка"]


def _profile(name: str, mission: Any, disposition: Any) -> dict:
    p: dict[str, Any] = {}
    if name != "absent":
        p["name"] = name
    if mission is not None:
        p["mission"] = mission
    if disposition != "absent":
        p["disposition"] = disposition
    return p


def _uid(n: int) -> str:
    return str(uuid.UUID(int=0x1F0E0000_0000_4000_8000_000000000000 + n))


# ---------------------------------------------------------------- case generators


def gen_retain_extraction_prompt() -> list[dict]:
    cases = []
    for mode in RETAIN_MODES:
        for causal in (True, False):
            for optdims in (False, True):
                for label in LABEL_VARIANTS:
                    for lang in LANGS:
                        labels, free_form = LABEL_VARIANTS[label]
                        cfg = dict(RETAIN_MODES[mode])
                        cfg.update(
                            retain_extract_causal_links=causal,
                            retain_optional_fact_dimensions=optdims,
                            entity_labels=labels,
                            entities_allow_free_form=free_form,
                            llm_output_language=lang,
                        )
                        cases.append({"config": cfg})
    cases.append({"config": {"llm_output_language": "Русский"}})
    cases.append({"config": {"entity_labels": [{"key": "legacy", "free_values": True}, {"key": "multi", "multi_value": True, "values": [{"value": "a"}]}]}})
    cases.append({"config": {"entity_labels": {"attributes": []}}})
    cases.append({"config": {"entity_labels": []}})
    cases.append({"config": {"llm_supports_string_pattern": True, "retain_optional_fact_dimensions": True}})
    # Phase 2 (P2.4): labels split into enum and text, and labels-only over every mode and label kind.
    for labels in (LABELS_ENUM, LABELS_TEXT):
        for mode in RETAIN_MODES:
            for causal in (True, False):
                for optdims in (False, True):
                    for lang in LANGS:
                        cfg = dict(RETAIN_MODES[mode])
                        cfg.update(
                            retain_extract_causal_links=causal,
                            retain_optional_fact_dimensions=optdims,
                            entity_labels=labels,
                            llm_output_language=lang,
                        )
                        cases.append({"config": cfg})
    for i, mode in enumerate(RETAIN_MODES):
        for labels in (LABELS_ENUM, LABELS_TEXT, LABELS_MAP):
            cfg = dict(RETAIN_MODES[mode])
            cfg.update(entity_labels=labels, entities_allow_free_form=False, retain_optional_fact_dimensions=bool(i % 2))
            cases.append({"config": cfg})
    return cases


def gen_retain_chunk_parts() -> list[dict]:
    cases = []
    modes = list(RETAIN_MODES)
    for i in range(36):
        cfg = dict(RETAIN_MODES[modes[i % len(modes)]])
        cfg["llm_output_language"] = LANGS[(i // 5) % 2]
        cfg["retain_mission"] = MISSIONS[i % len(MISSIONS)]
        cases.append(
            {
                "config": cfg,
                "chunk": CHUNKS[i % len(CHUNKS)],
                "chunk_index": i % 3,
                "total_chunks": 3 if i % 4 else 1,
                "event_date": EVENT_DATES[i % len(EVENT_DATES)],
                "context": CONTEXTS[(i // 2) % len(CONTEXTS)],
                "metadata": METADATAS[i % len(METADATAS)],
                "agent_name": AGENTS[i % len(AGENTS)],
            }
        )
    att = "⟦hs-att:"  # placeholder: ⟦hs-att:<12 hex>⟧
    extra = [
        (CHUNKS[0] + f" See {att}0123456789ab⟧ here.", "", None),
        (f"A {att}0123456789ab⟧ B {att}abcdef012345⟧ C {att}0123456789ab⟧", "ctx", "Hermes"),
        ("", "", None),
        ("   ", " ", "Hermes"),
        ("I booked the dentist.", "Transcript of user Bob talking to the assistant", "Hermes"),
        ("I booked the dentist.", "", "Hermes"),
        ("tab\tand\x0b vertical\x0c feed\x7f del ퟿ ￾", "ctx\x01with\x02controls", None),
    ]
    for j, (chunk, ctx, agent) in enumerate(extra):
        cases.append(
            {
                "config": {"llm_output_language": "Русский" if j == 3 else None, "retain_mission": "M" if j == 1 else None},
                "chunk": chunk,
                "chunk_index": 4,
                "total_chunks": 5,
                "event_date": EVENT_DATES[j % len(EVENT_DATES)],
                "context": ctx,
                "metadata": {"k": "v"} if j % 2 else None,
                "agent_name": agent,
            }
        )
    return cases + _p2_chunk_parts()


P2_MISSIONS = [
    None,
    "Track the family's appointments and who handles each one.",
    "{x} {{y}}",
    "Миссия: помнить всё о семье — врачи, школа, «Verein» ✅",
]
P2_EVENT_DATES = [
    None,
    {"$dt": "2026-11-08T14:35:00"},
    {"$dt": "2026-11-08T14:35:00+01:00"},
    {"$dt": "2026-03-29T01:59:59.000001+00:00"},
    {"$dt": "2026-12-31T23:30:00-05:00"},
    {"$dt": "2026-06-15T09:00:00+05:30"},
]
P2_METADATAS = [
    None,
    {},
    {"source": "hermes", "session_id": "20261108_143500_abcd", "platform": "telegram"},
    {"chat": "Семья", "note": "line one\nline two", "empty": ""},
    {"k": "{braces} {{double}}"},
]
P2_CONTEXTS = ["", "Hermes conversation", "контекст с {скобками}", "Context\twith\ttabs and trailing space "]
P2_CHUNKS = CHUNKS + [
    '[{"role": "user", "content": "Мы едем в Берлин в пятницу."}, {"role": "assistant", "content": "Noted."}]',
    "Termin beim Kinderarzt am 3. Dezember um 10:15 Uhr. Danach Elternabend.",
]
P2_LABELS = [
    (None, True),
    (LABELS_ENUM, True),
    (LABELS_TEXT, True),
    (LABELS_MAP, True),
    (LABELS_ENUM, False),
]


def _p2_chunk_parts() -> list[dict]:
    cases = []
    j = 0
    for mode in RETAIN_MODES:
        for mission in P2_MISSIONS:
            for lang in LANGS:
                labels, free_form = P2_LABELS[j % len(P2_LABELS)]
                cfg = dict(RETAIN_MODES[mode])
                cfg.update(
                    retain_mission=mission,
                    llm_output_language=lang,
                    retain_extract_causal_links=j % 3 != 0,
                    retain_optional_fact_dimensions=j % 4 == 1,
                    entity_labels=labels,
                    entities_allow_free_form=free_form,
                )
                cases.append(
                    {
                        "config": cfg,
                        "chunk": P2_CHUNKS[j % len(P2_CHUNKS)],
                        "chunk_index": j % 4,
                        "total_chunks": 4 if j % 3 else 1,
                        "event_date": P2_EVENT_DATES[j % len(P2_EVENT_DATES)],
                        "context": P2_CONTEXTS[j % len(P2_CONTEXTS)],
                        "metadata": P2_METADATAS[j % len(P2_METADATAS)],
                        "agent_name": AGENTS[(j // 2) % len(AGENTS)],
                    }
                )
                j += 1
    return cases


def gen_retain_shape_repair() -> list[dict]:
    cfgs = [
        {},
        {"retain_extraction_mode": "verbose"},
        {"retain_extraction_mode": "verbatim"},
        {"retain_extract_causal_links": False},
        {"retain_optional_fact_dimensions": True},
        {"entity_labels": LABELS_CLASSIFICATION},
        {"entity_labels": LABELS_CLASSIFICATION, "entities_allow_free_form": False},
    ]
    observed = [["fact", "when", "who"], ["Text", "text", "ü", "Ä"], []]
    unreadable = [3, 1, 0, 2]
    cases = [{"config": cfgs[i % len(cfgs)], "unreadable": unreadable[i % len(unreadable)], "total": 3,
              "foreign_keys": observed[i % len(observed)]} for i in range(10)]
    p2_cfgs = [
        {"entity_labels": LABELS_ENUM},
        {"entity_labels": LABELS_TEXT, "entities_allow_free_form": False},
        {"entity_labels": LABELS_MAP},
        {"entity_labels": LABELS_MAP, "entities_allow_free_form": False, "retain_extraction_mode": "verbose"},
        {"retain_extraction_mode": "custom", "retain_custom_instructions": CUSTOM_INSTRUCTIONS},
        {"retain_extraction_mode": "verbatim", "retain_optional_fact_dimensions": True},
        {"retain_extract_causal_links": False, "retain_optional_fact_dimensions": True, "llm_supports_string_pattern": True},
        {"retain_extraction_mode": "chunks"},
    ]
    p2_observed = [["what", "when", "fact"], ["facts"], ["Who", "who", "z", "a", "_x"]]
    cases += [{"config": c, "unreadable": 1 + i % 2, "total": 2, "foreign_keys": p2_observed[i % len(p2_observed)]}
              for i, c in enumerate(p2_cfgs)]
    return cases


def gen_reask_messages() -> list[dict]:
    base2 = [{"role": "system", "content": "S"}, {"role": "user", "content": "U ✅"}]
    base4 = base2 + [{"role": "assistant", "content": "{}"}, {"role": "user", "content": "again"}]
    replies = [
        {"facts": [{"what": "Anna → Berlin", "n": 1.0, "x": 1e-05, "big": 1e21, "neg": -0.0, "i": 7}]},
        [1, 2, "три", None, True],
        "raw text ✅ with \"quotes\"",
        None,
        {"k": "<>&  \x7f/\\", "nested": {"b": [True, False, None], "e": {}}},
        12,
        1.5,
        True,
        {"when": {"$dt": "2026-11-08T14:35:00+00:00"}, "id": {"$uuid": _uid(1)}, "ms": {"$dt": "2026-11-08T14:35:00.250000"}},
        "",
        {"facts": []},
        [],
    ]
    corrections = [fe._ENVELOPE_CORRECTION, "Keys you used: a\nValid keys: b", "fix {it}"]
    return [
        {"messages": base2 if i % 3 else base4, "reply": r, "correction": corrections[i % len(corrections)]}
        for i, r in enumerate(replies)
    ]


def gen_consolidation_system() -> list[dict]:
    langs = [None, "German", "Русский", "{{x}}", "{x}", "{", "}", "a}b"]
    return [{"llm_output_language": lang} for lang in langs]


def gen_consolidation_input() -> list[dict]:
    missions = MISSIONS + ["{{{c}}}", "lone { brace", "closing }} pair"]
    notes = [None, "", "OBSERVATION LIMIT REACHED (5/5). Keep {x} as is."]
    tzs = [None, "UTC", "Asia/Shanghai", "Europe/Berlin"]
    facts = [
        "[F1] Anna moved to Berlin (mentioned_at=2026-11-08T14:35Z)",
        "[F1] text with {facts_text} and {{braces}}\n  closest existing observations: O1, O2 (stated after this fact)",
    ]
    obs = ["[]", '[\n{"id": "O1", "text": "Anna lives in Munich", "proof_count": 2}\n]']
    cases = []
    for i in range(30):
        m = missions[i % len(missions)]
        c = {
            "facts_text": facts[i % 2],
            "observations_text": obs[(i // 2) % 2],
            "observations_mission": m,
            "observation_capacity_note": notes[i % len(notes)],
            "timezone_name": tzs[i % len(tzs)],
        }
        cases.append(c)
    return cases


def _fact(n: int, text: str, **times: Any) -> dict:
    return {"id": _uid(n), "text": text, **times}


def _obs(n: int, text: str, sources: list[int] | None = None, **times: Any) -> dict:
    o = {"id": _uid(100 + n), "text": text, "fact_type": "observation", **times}
    if sources is not None:
        o["source_fact_ids"] = [_uid(200 + s) for s in sources]
    return o


def _src(n: int, text: str, **times: Any) -> dict:
    return {"id": _uid(200 + n), "text": text, "fact_type": "world", **times}


def gen_consolidation_batch() -> list[dict]:
    fact_sets = [
        [_fact(1, "Anna moved to Berlin.", mentioned_at={"$dt": "2026-11-08T14:35:10+00:00"})],
        [
            _fact(1, "Anna works at Siemens.", mentioned_at={"$dt": "2026-11-08T14:35:00+00:00"}),
            _fact(2, "Маша записалась к врачу.", occurred_start={"$dt": "2026-11-01T09:00:00+00:00"},
                  occurred_end={"$dt": "2026-11-01T10:00:00+00:00"}, mentioned_at={"$dt": "2026-10-31T08:00:00+00:00"}),
            _fact(3, "No time at all {x}."),
            _fact(4, "Naive time.", mentioned_at={"$dt": "2026-11-08T14:35:00"}),
            _fact(5, "Tie with fact 1.", mentioned_at={"$dt": "2026-11-08T14:35:00+00:00"}),
        ],
        [
            _fact(6, "Placeholder date.", occurred_start={"$dt": "0001-01-01T00:00:00+00:00"},
                  occurred_end={"$dt": "9999-12-31T23:59:59+00:00"}),
            _fact(7, "Der Verein hat einen neuen Kassenwart: Jörg.", mentioned_at={"$dt": "2026-07-01T22:30:00+00:00"}),
        ],
    ]
    obs_sets = [
        ([], []),
        (
            [_obs(1, "Anna lives in Munich.", [1, 1, 2], mentioned_at="2026-10-21T09:48:00.010000+00:00")],
            [_src(1, "Anna said she lives in Munich.", mentioned_at="2026-10-21T09:48:00Z"),
             _src(2, "Anna's address is in Munich.", occurred_start="2026-10-20T00:00:00+00:00")],
        ),
        (
            [
                _obs(1, "Anna works at BMW.", [1], mentioned_at="2026-12-01T10:00:00Z"),
                _obs(2, "Маша ходит к стоматологу.", [], occurred_start="2026-01-05T08:00:00+00:00"),
                _obs(3, "Kassenwart ist Uwe.", [3, 9], mentioned_at="2026-06-01T00:00:00+02:00",
                     occurred_end="2026-06-30T00:00:00"),
            ],
            [_src(1, "Anna joined BMW."), _src(3, "Uwe übernimmt die Kasse.", mentioned_at="2026-05-30T12:00:00Z")],
        ),
    ]
    tzs = ["UTC", "Asia/Shanghai", "Etc/GMT-8", "America/New_York", None]
    capacity = [(None, -1), (0, 5), (2, 10), (50, 60)]
    missions = [None, "Track jobs and addresses.", "Use {x} and {{y}}."]
    cases = []
    for i in range(36):
        facts = fact_sets[i % len(fact_sets)]
        obs, srcs = obs_sets[(i // 3) % len(obs_sets)]
        closest = None
        if obs and i % 2:
            closest = {facts[0]["id"]: [o["id"] for o in obs][::-1] + ([_uid(999)] if i % 4 == 3 else [])}
        remaining, maximum = capacity[i % len(capacity)]
        cases.append(
            {
                "memories": facts,
                "observations": obs,
                "source_facts": srcs,
                "config": {
                    "llm_output_language": LANGS[(i // 6) % 2],
                    "observations_mission": missions[i % len(missions)],
                    "default_timezone": tzs[i % len(tzs)],
                },
                "remaining_observation_slots": remaining,
                "max_observations_per_scope": maximum,
                "closest": closest,
            }
        )
    return cases


def gen_consolidation_reask() -> list[dict]:
    base = gen_consolidation_batch()[4]
    replies = [
        [],
        "not json",
        {"facts": "oops"},
        {"facts": [], "deletes": "x"},
        {"facts": [], "deletes": [{}]},
        [{"facts": []}, {"deletes": []}],
    ]
    return [{**base, "first_reply": r} for r in replies]


def gen_consolidation_dedup() -> list[dict]:
    return [
        {"new": "Anna lives in Berlin.", "existing": "Anna lives in Munich."},
        {"new": "Uses {x} and {{y}}", "existing": "Маша — «врач»"},
        {"new": "", "existing": ""},
        {"new": "line1\nline2", "existing": "tab\tend "},
    ]


def gen_consolidation_prompt_time() -> list[dict]:
    values = [
        "2026-10-21T09:48:00.010000+00:00",
        {"$dt": "2026-11-08T14:35:59+00:00"},
        {"$dt": "2026-11-08T14:35:00"},
        "2026-11-08T06:35:59Z",
        None,
        "0001-01-01T00:00:00",
        "9999-12-31T23:59:59+00:00",
        "2026-03-29T01:30:00+00:00",
        "2026-10-25T00:59:00+00:00",
        "2026-11-08T14:35:00-03:30",
    ]
    tzs = ["UTC", "Asia/Shanghai", "Europe/Berlin", "+05:30"]
    return [{"value": v, "tz": tzs[i % len(tzs)]} for i, v in enumerate(values)] + [
        {"value": "2026-03-29T01:30:00+00:00", "tz": "UTC"},
        {"value": "2026-11-08T14:35:00", "tz": "Europe/Berlin"},
    ]


def gen_reflect_system_for_tools() -> list[dict]:
    cases = []
    i = 0
    for has_mm in (False, True):
        for inc_obs in (False, True):
            for budget in (None, "low", "MID", "high", "junk"):
                for doc in (False, True):
                    for ready in (False, True):
                        cases.append(
                            {
                                "bank_profile": _profile(
                                    BANK_NAMES[i % 3], REFLECT_MISSIONS[i % 5], DISPOSITIONS[i % 6]
                                ),
                                "context": [None, "", "Prior answer said X {y}."][i % 3],
                                "directives": DIRECTIVES[i % 5],
                                "has_mental_models": has_mm,
                                "include_observations": inc_obs,
                                "budget": budget,
                                "answer_as_document": doc,
                                "llm_output_language": LANGS[(i // 7) % 2],
                                "answer_ready": ready,
                                "tz": TZS[i % len(TZS)],
                                "now": None,
                            }
                        )
                        i += 1
    for j, (now, tz) in enumerate(
        [
            ("2026-07-01T23:59:59+00:00", "Europe/Berlin"),
            ("2026-01-15T12:00:00+00:00", "Europe/Berlin"),
            ("2026-11-08T03:00:00+00:00", "America/New_York"),
            ("2026-12-31T23:30:00+00:00", "Asia/Kolkata"),
            ("2026-11-08T06:35:00+00:00", "-03:30"),
            ("2026-11-08T06:35:00+00:00", "Etc/GMT-8"),
        ]
    ):
        cases.append(
            {
                "bank_profile": {"name": "family", "mission": "", "disposition": {"skepticism": 3, "literalism": 3, "empathy": 3}},
                "context": None,
                "directives": None,
                "has_mental_models": True,
                "include_observations": True,
                "budget": ["mid", "", "Low"][j % 3],
                "answer_as_document": False,
                "llm_output_language": None,
                "answer_ready": False,
                "tz": tz,
                "now": now,
            }
        )
    return cases


def gen_reflect_agent_user() -> list[dict]:
    queries = ["Where does Anna work?", "Где работает Анна? {x}", "", "Q\n\nwith blank lines  "]
    missions = [None, "", "  Mission text  ", "Миссия {банка}"]
    return [
        {"query": queries[i % 4], "llm_output_language": LANGS[(i // 4) % 2], "mission": missions[(i + i // 4) % 4]}
        for i in range(16)
    ]


def gen_reflect_final_system() -> list[dict]:
    missions = [None, "", "You answer for the Müller family.", "Use {x} and {{y}}", "{{{c}}}", "   ", "  padded\n"]
    return [
        {
            "mission": missions[i % len(missions)],
            "llm_output_language": LANGS[(i // 3) % 2],
            "directives": DIRECTIVES[i % len(DIRECTIVES)],
            "tz": TZS[i % len(TZS)],
            "now": None,
        }
        for i in range(21)
    ]


HISTORY = [
    {"tool": "search_observations", "output": {"observations": [{"id": "o1", "text": "Anna works at Siemens", "mentioned_at": "2026-11-01 10:00"}]}},
    {"tool": "recall", "output": {"memories": [{"id": "f1", "text": "Маша — у врача", "score": 0.5}], "chunks": {"c1": "raw chunk </tag> & more"}}},
    {"tool": "expand", "output": {"when": {"$dt": "2026-11-08T14:35:00+00:00"}, "id": {"$uuid": _uid(7)}, "f": 0.1, "big": 1e21, "small": 1e-07, "n": None}},
    {"tool": "done", "output": "plain string output"},
]


def gen_reflect_final_prompt() -> list[dict]:
    profiles = [
        {"name": "family"},
        {"name": "Семья", "mission": "Keep track {x}", "disposition": {"skepticism": 4, "empathy": 2}},
        {"mission": "", "disposition": {}},
    ]
    histories = [HISTORY, [], HISTORY[:1], HISTORY[1:3]]
    return [
        {
            "query": ["Where does Anna work?", "Что у Маши?"][i % 2],
            "context_history": histories[i % len(histories)],
            "bank_profile": profiles[i % len(profiles)],
            "additional_context": [None, "", "Extra {ctx}"][i % 3],
            "max_context_tokens": [100000, 60, 150][i % 3],
            "max_tokens": [None, 700][(i // 2) % 2],
            "llm_output_language": LANGS[(i // 4) % 2],
        }
        for i in range(14)
    ]


def gen_reflect_done_request() -> list[dict]:
    cases = []
    for q in ("Where does Anna work?", "Wie heißt der Kassenwart? {x}"):
        for mt in (None, 500):
            for lang in LANGS:
                for doc in (False, True):
                    cases.append({"query": q, "max_tokens": mt, "llm_output_language": lang, "as_document": doc})
    return cases


def gen_reflect_claims_prompt() -> list[dict]:
    return [
        {"query": "Where does Anna work?", "chunk": HISTORY},
        {"query": "Q", "chunk": []},
        {"query": "Что у Маши?", "chunk": HISTORY[1:2]},
        {"query": "", "chunk": HISTORY[3:]},
    ]


def gen_reflect_reduce_prompt() -> list[dict]:
    sections = [["- Anna works at Siemens (mentioned_at: 2026-11-01; memory_ids: f1)"], [], ["a", "б\n- c", ""]]
    return [
        {
            "query": ["Where does Anna work?", "Что у Маши?"][i % 2],
            "claim_sections": sections[i % 3],
            "bank_profile": [{"name": "family"}, {"name": "x", "mission": "M", "disposition": {"literalism": 1}}][i % 2],
            "additional_context": [None, "ctx"][(i // 2) % 2],
            "max_tokens": [None, 300][(i // 3) % 2],
            "llm_output_language": LANGS[i % 2],
        }
        for i in range(6)
    ]


def _memories(n: int, words: int) -> list[dict]:
    return [
        {"id": f"f{k}", "text": " ".join(f"word{k}-{w}" for w in range(words)), "mentioned_at": "2026-11-01 10:00", "score": k / 7}
        for k in range(n)
    ]


def gen_reflect_split_context_history() -> list[dict]:
    small = {"tool": "recall", "output": {"memories": _memories(3, 5)}}
    return [
        {"context_history": [small, small], "max_context_tokens": 100000},
        {"context_history": [{"tool": "recall", "output": {"memories": _memories(60, 30)}}] * 2, "max_context_tokens": 1280},
        {"context_history": [{"tool": "search_observations", "output": {"observations": _memories(200, 12), "note": "keep"}}], "max_context_tokens": 2000},
        {"context_history": [{"tool": "recall", "output": {"memories": _memories(20, 10), "chunks": {f"c{k}": "chunk text " * 80 for k in range(8)}}}], "max_context_tokens": 1000},
        {"context_history": [{"tool": "recall", "output": {"memories": _memories(10, 10), "chunks": ["list chunk " * 90 for _ in range(6)]}}], "max_context_tokens": 1000},
        {"context_history": [{"tool": "expand", "output": {"document": "Вечер в Мюнхене. " * 900}}], "max_context_tokens": 1000},
        {"context_history": [{"tool": "recall", "output": {"memories": [{"id": "huge", "text": "x y " * 3000}]}}], "max_context_tokens": 1000},
        {"context_history": [], "max_context_tokens": 1000},
        {"context_history": [{"tool": "recall", "output": {"memories": _memories(4, 12)}}] * 8, "max_context_tokens": 1280},
        {"context_history": [{"tool": "recall", "output": {"results": _memories(40, 20), "big": "sibling " * 700}}], "max_context_tokens": 1500},
    ]


def gen_reflect_mm_refresh_context() -> list[dict]:
    return [{"name": n, "delta": d} for n in ("Team", "Семья «Мюллер» {x}") for d in (False, True)]


def gen_reflect_disposition_line() -> list[dict]:
    cases = []
    for trait in ("skepticism", "literalism", "empathy"):
        for v in range(1, 6):
            d = {"skepticism": 3, "literalism": 3, "empathy": 3}
            d[trait] = v
            cases.append({"bank_profile": {"disposition": d}})
    for d in ({}, None, {"skepticism": 3}, {"empathy": 5}, {"empathy": 1, "skepticism": 5}, {"literalism": 3, "other": 9}):
        cases.append({"bank_profile": {"disposition": d}})
    cases.append({"bank_profile": {}})
    return cases


def gen_reflect_structured_output() -> list[dict]:
    schema1 = {
        "type": "object",
        "properties": {
            "zeta": {"type": "string", "description": "Last letter first"},
            "alpha": {"type": "array", "items": {"type": "string"}, "description": "Список «имён»"},
            "nested": {"type": "object", "properties": {"b": {"type": "integer"}, "a": {"type": "boolean"}}},
            "plain": {},
        },
        "required": ["zeta", "nested"],
    }
    schema2 = {"properties": {"n": {"type": "number", "description": "A number <>&"}}, "required": []}
    return [
        {"answer": "Anna works at Siemens.", "response_schema": schema1},
        {"answer": 'Quote """inside""" and {braces}\nМаша.', "response_schema": schema2},
        {"answer": "", "response_schema": schema1},
        {"answer": "x", "response_schema": {"type": "object", "properties": {"only": {"type": "string"}}}},
    ]


def gen_reflect_length_rewrite() -> list[dict]:
    long = "Anna works at Siemens in Munich and commutes by S-Bahn every day. " * 20
    doc = {"version": 2, "sections": [{"id": "s1", "heading": "Work", "level": 2, "blocks": [{"id": "b1", "text": long}]}]}
    return [
        {"answer": long, "document": None, "max_tokens": 40, "replies": [], "question": "Where does Anna work?"},
        {"answer": long, "document": doc, "max_tokens": 40, "replies": [], "question": "Where does Anna work?"},
        {"answer": long, "document": doc, "max_tokens": 40, "replies": ["just prose, not a document"],
         "question": "How does Anna get to work?"},
        {"answer": long, "document": doc, "max_tokens": 40, "replies": ['{"sections": []}'], "question": ""},
        {"answer": "Маша " * 200, "document": None, "max_tokens": 10, "replies": [], "question": "Кто такая Маша?"},
    ]


def _doc(n_sections: int, blocks: int, text: str) -> StructuredDocument:
    return StructuredDocument.model_validate(
        {
            "version": 2,
            "sections": [
                {"id": f"s{s}", "heading": f"Section {s}", "level": 2,
                 "blocks": [{"id": f"b{s}-{b}", "text": f"{text} {s}.{b}"} for b in range(blocks)]}
                for s in range(n_sections)
            ],
        }
    )


SMALL_DOC = StructuredDocument.model_validate(
    {
        "version": 2,
        "sections": [
            {"id": "work", "heading": "Work", "level": 2, "blocks": [
                {"id": "b1", "text": "Anna works at Siemens."},
                {"id": "b2", "text": "It's \"Maša's\" — a 'quoted'\nline\twith\x01ctl and ünïcödé and a long tail " + "z" * 60},
            ]},
            {"id": "home", "heading": "Дом", "level": 3, "blocks": [{"id": "b3", "text": "Она живёт в Мюнхене."},
                                                                    {"id": "b4", "text": "only 'single'"},
                                                                    {"id": "b5", "text": 'only "double"'}]},
        ],
    }
)


def gen_delta_prompt() -> list[dict]:
    small = SMALL_DOC.model_dump_json()
    big = _doc(12, 10, "Lorem ipsum dolor sit amet, consectetur adipiscing elit, sed do eiusmod tempor.").model_dump_json()
    facts = [
        [{"id": "f1", "type": "world", "text": "Anna moved to Berlin.\nNew line."}, {"text": "  untyped  "}],
        [],
        [{"id": f"f{k}", "type": "experience", "text": f"Fact number {k} about the project timeline and owners."} for k in range(400)],
    ]
    budgets = [(None, None), (1100, 1000), (850, 1000), (100, 1000), (800, 1000)]
    return [
        {
            "current_document_json": [small, big][i % 2] if i < 10 else big,
            "supporting_facts": facts[i % 3],
            "source_query": ["Where does Anna work?", "Что нового {x}?"][i % 2],
            "max_output_tokens": [None, 1200][(i // 2) % 2],
            "max_input_tokens": [None, 2000, 5000][i % 3],
            "document_tokens": budgets[i % 5][0],
            "document_budget": budgets[i % 5][1],
        }
        for i in range(12)
    ]


def gen_retraction_prompt() -> list[dict]:
    small = SMALL_DOC.model_dump_json()
    big = _doc(12, 10, "Retracted content block text for the budget fitter to cut down.").model_dump_json()
    retracted = [[{"id": "f1", "type": "world", "text": "Anna works at Siemens.\n"}], [], [{"text": "no type"}]]
    surviving = [[{"type": "observation", "text": "Она живёт в Мюнхене."}], [],
                 [{"id": f"s{k}", "type": "world", "text": f"Surviving fact {k} with several words in it."} for k in range(300)]]
    return [
        {
            "current_document_json": [small, big][(i // 4) % 2],
            "retracted_facts": retracted[i % 3],
            "surviving_facts": surviving[(i + 1) % 3],
            "source_query": "Where does Anna work?",
            "max_output_tokens": [None, 800][i % 2],
            "max_input_tokens": [None, 2000][(i // 2) % 2],
        }
        for i in range(8)
    ]


def gen_delta_correction() -> list[dict]:
    long_text = "Очень длинный текст. " * 40
    replies = [
        "not json at all",
        '{"operations": [{"op": "replace_block", "section_id": "work"}]}',
        {"operations": [{"op": "explode", "section_id": "x"}]},
        {"ops": []},
        {"operations": "not a list"},
        [{"op": "rename_section", "section_id": "work"}],
        {"operations": [{"op": "remove_block", "section_id": "s", "block_id": "b", "reason": "retracted"}]},
        {"operations": [{"op": "append_block", "section_id": "work", "text": long_text, "extra": None},
                        {"op": "append_block", "section_id": "work", "text": "ok"}]},
    ]
    return [{"system_prompt": "SYSTEM", "user_prompt": "USER ✅", "first_reply": r} for r in replies]


def gen_delta_unreachable() -> list[dict]:
    doc = json.loads(SMALL_DOC.model_dump_json())
    replies = [
        {"operations": [{"op": "remove_section", "section_id": "nope"}]},
        {"operations": [{"op": "replace_block", "section_id": "work", "block_id": "b9", "text": "x"},
                        {"op": "remove_block", "section_id": "home", "block_id": "b1"}]},
        {"operations": [{"op": "append_block", "section_id": "work", "text": "kept"},
                        {"op": "remove_block", "section_id": "work", "block_id": "bX"},
                        {"op": "append_block", "section_id": "ghost", "text": "lost"}]},
        {"operations": [{"op": "add_section", "heading": "New", "after_section_id": "Missing heading", "blocks": ["a"]}]},
        {"operations": [{"op": "replace_block", "section_id": "home", "block_id": "b77", "text": "Ж" * 700}]},
    ]
    return [{"system_prompt": "SYSTEM", "user_prompt": "USER", "document": doc, "first_reply": r} for r in replies]


TOOLSETS = [
    {},
    {"include_mental_models": False, "include_expand": False},
    {"answer_as_document": True, "llm_output_language": "German", "answer_ready": True,
     "directive_rules": ["Answer in Russian."]},
]


def gen_tools_as_text_messages() -> list[dict]:
    calls = [
        {"id": "call_recall_1", "type": "function", "function": {"name": "recall", "arguments": '{"query": "Anna", "reason": "r"}'}},
        {"id": "call_expand_2", "function": {"name": "expand", "arguments": {"memory_ids": ["f1"]}}},
        {"id": "c3", "function": {"name": "recall", "arguments": "{not json"}},
    ]
    convs = [
        [{"role": "system", "content": "SYS"}, {"role": "user", "content": "Where does Anna work?"}],
        [
            {"role": "system", "content": "SYS"},
            {"role": "user", "content": "Q"},
            {"role": "assistant", "content": None, "tool_calls": calls[:2]},
            {"role": "tool", "tool_call_id": "call_recall_1", "content": '{"memories": []}'},
            {"role": "tool", "tool_call_id": "call_expand_2", "name": "expand", "content": "Результат"},
            {"role": "user", "content": "Decide."},
        ],
        [
            {"role": "user", "content": "no system"},
            {"role": "assistant", "content": "thinking…", "tool_calls": calls[2:]},
            {"role": "tool", "tool_call_id": "unknown", "content": None},
        ],
        [{"role": "system", "content": ""}, {"role": "assistant", "content": "a", "extra": 1}, {"role": "user", "content": "u"}, {"role": "user", "content": "v"}],
    ]
    return [{"messages": convs[i % len(convs)], "tools": TOOLSETS[i % len(TOOLSETS)]} for i in range(8)]


def gen_tools_turn_request() -> list[dict]:
    choices = ["auto", "required", "named:recall", "named:done", "named:expand"]
    cases = []
    for i, ch in enumerate(choices):
        for as_call in (False, True):
            ts = TOOLSETS[(i + as_call) % len(TOOLSETS)]
            if ch == "named:expand" and ts.get("include_expand") is False:
                ts = TOOLSETS[0]
            cases.append({"tools": ts, "tool_choice": ch, "as_call": as_call})
    return cases


def gen_tools_response_schema() -> list[dict]:
    return [
        {"tools": TOOLSETS[0], "tool_choice": "auto"},
        {"tools": TOOLSETS[1], "tool_choice": "required"},
        {"tools": TOOLSETS[2], "tool_choice": "named:done"},
        {"tools": TOOLSETS[0], "tool_choice": "named:recall"},
        {"tools": TOOLSETS[2], "tool_choice": "auto"},
        {"tools": TOOLSETS[0], "tool_choice": "named:missing", "expect_error": "ValueError"},
    ]


def gen_tools_reply_violation() -> list[dict]:
    contents = [
        ('{"call": {"name": "recall", "arguments": {"query": "Anna"}}}', "auto"),
        ('{"call": {"name": "done", "answer": "x"}}', "auto"),
        ('{"call": {"name": "nope", "arguments": {}}}', "auto"),
        ('{"call": {"name": "recall", "arguments": "query=Anna"}}', "auto"),
        ('{"call": {"name": "recall", "arguments": {"q": "Anna", "z": 1}}}', "auto"),
        ("not json", "auto"),
        ("not json", "named:recall"),
        ('"just a string"', "named:recall"),
        ('{"query": "Anna", "reason": null}', "named:recall"),
        ('{"recall": {"query": "x"}}', "named:recall"),
    ]
    return [{"tools": TOOLSETS[i % 2], "tool_choice": ch, "content": c} for i, (c, ch) in enumerate(contents)]


def _retain_user_message(chunk: str, **kw: Any) -> str:
    return fe.build_chunk_prompt_parts(
        _retain_config(kw.get("config", {})),
        chunk=chunk,
        chunk_index=kw.get("chunk_index", 0),
        total_chunks=kw.get("total_chunks", 1),
        event_date=decode(kw.get("event_date")),
        context=kw.get("context", ""),
        metadata=kw.get("metadata"),
        agent_name=kw.get("agent_name"),
    ).user_message


MOCK_TEXTS = [
    "Dr. Smith went to St. Louis. He met Mr. Brown at 3.30 p.m. They talked about Anna and Anna again.",
    "Version 1.5 is out.  Price: 3.50 EUR.\nNext line here, long enough.\n\n\nAfter blank lines, still long.",
    "Élan Vital met Ärzte in München. Ölpreis stieg stark heute. İstanbul and Zürich are cities. McDonald and O'Brien.",
    "First sentence is long enough. Second after NBSP is long too. Third after LS is long too.　Fourth after ideographic space.",
    "Short. Tiny. Hi.",
    "",
    "   \n\n   ",
    "One Two Three Four Five Six Seven Eight. Alpha Beta Gamma Delta Epsilon Zeta.",
    "我们明天去北京。他们在上海工作了三年。Anna Müller lives in Köln.",
    "Line with CRLF ending here\r\nNext line after CRLF here\r\n\tTabbed line is here too.",
    "s1 is a sentence. s2 is a sentence. s3 is a sentence. s4 is a sentence. s5 is a sentence. "
    "s6 is a sentence. s7 is a sentence. s8 is a sentence. s9 is a sentence. s10 is a sentence. s11 is a sentence.",
    "No period at all but a long enough single line of text without any terminator",
    "Ends with dot.Then no space after dot. Then Space After Dot. 1.2.3 numbers. e.g. abbreviations.",
    "x" * 250,
    "ÀÉÎ Õü ÿ. Hello World Again! Is This Split? Yes. Ångström Ärger Øre Æble.",
    "Tab\tbefore. Vertical\x0btab.\x0cForm feed. File\x1cseparator. Next\x85line char here.",
]


def gen_mock_build_facts() -> list[dict]:
    cases = []
    for t in MOCK_TEXTS:
        cases.append({"messages": [{"role": "system", "content": "S"}, {"role": "user", "content": t}]})
    for i, chunk in enumerate(P2_CHUNKS):
        cfg = {"retain_mission": P2_MISSIONS[i % len(P2_MISSIONS)], "llm_output_language": LANGS[i % 2]}
        user = _retain_user_message(
            chunk,
            config=cfg,
            event_date=P2_EVENT_DATES[i % len(P2_EVENT_DATES)],
            context=P2_CONTEXTS[i % len(P2_CONTEXTS)],
            metadata=P2_METADATAS[i % len(P2_METADATAS)],
            agent_name=AGENTS[i % len(AGENTS)],
            total_chunks=2,
        )
        cases.append({"messages": [{"role": "system", "content": "S"}, {"role": "user", "content": user}]})
    cases.append({"messages": [{"role": "system", "content": "Only a system message here, long enough."}]})
    cases.append(
        {
            "messages": [
                {
                    "role": "user",
                    "content": [
                        {"type": "text", "text": "Anna sent a photo. It shows Berlin."},
                        {"type": "image_url", "image_url": {"url": "data:image/png;base64,AAAA"}},
                        {"type": "text", "text": "Second part names Paris."},
                        {"text": "untyped part is skipped"},
                    ],
                },
                {"role": "user", "content": "Second user message is ignored entirely."},
            ]
        }
    )
    cases.append(
        {
            "messages": [
                {"role": "assistant", "content": "Not a user. Ignored text here."},
                {"role": "user", "content": "Bob met Carol. Carol met Dave."},
            ]
        }
    )
    return cases


CONS_TEXTS = [
    "## New facts\n[F1] Anna works at Siemens.\n[F2]   Bob moved to Berlin.  \n[F10] Ten.\n",
    "[F1] only one fact without newline",
    "[F3]\n[F4] y\n[F5]    \n",
    "prefix [F1] not at line start\n [F2] indented\n[F2] dup id one\n[F2] dup id two",
    "[F1] Карина → Wien ✅\r\n[F2] crlf line",
    "no facts at all",
    "",
]
CONS_SPECS = [
    "consolidation:F1,F2,F10",
    "consolidation:F1",
    "consolidation:F3,F4,F5",
    "consolidation:F1,F2",
    "consolidation:F1,F2",
    "consolidation:F1",
    "consolidation:",
]


def gen_mock_build_consolidation() -> list[dict]:
    cases: list[dict] = []
    for text, spec in zip(CONS_TEXTS, CONS_SPECS):
        msgs = [{"role": "system", "content": "[F9] system lines are ignored"}, {"role": "user", "content": text}]
        cases.append({"messages": msgs, "response_format": spec})
    # The fact-id enum is schema-only: ids outside it still validate.
    cases.append({"messages": [{"role": "user", "content": CONS_TEXTS[0]}], "response_format": "consolidation:F1"})
    cases.append({"messages": [{"role": "user", "content": CONS_TEXTS[2]}], "response_format": "consolidation:F4"})
    return cases


_RETAIN_MSGS = [
    {"role": "system", "content": "S"},
    {"role": "user", "content": "Anna started at Siemens in Munich. She takes the S-Bahn daily."},
]


def _mock_call_args(scope: str, rf: str | None = None, skip: bool = False, temp: float | None = None, msgs: list | None = None) -> dict:
    c: dict[str, Any] = {"messages": msgs or _RETAIN_MSGS, "scope": scope, "skip_validation": skip, "response_format": rf}
    if temp is not None:
        c["temperature"] = temp
    return c


def gen_mock_call() -> list[dict]:
    call = _mock_call_args
    cons_msgs = [{"role": "user", "content": CONS_TEXTS[0]}]
    return [
        {"setup": {}, "calls": [call("retain_extract_facts", "retain", True, 0.1)]},
        {"setup": {}, "calls": [call("retain_extract_facts", "retain", False)]},
        {"setup": {}, "calls": [call("retain_extract_facts", None, True)]},
        {"setup": {}, "calls": [call("consolidation", "consolidation:F1,F2,F10", msgs=cons_msgs, temp=0.0)]},
        {"setup": {}, "calls": [call("consolidation", None, msgs=cons_msgs)]},
        {"setup": {}, "calls": [call("consolidation_dedup", "dedup")]},
        {"setup": {}, "calls": [call("consolidation_dedup", None)]},
        {"setup": {}, "calls": [call("memory_think", None, temp=0.9), call("memory_think", "token_usage")]},
        {"setup": {}, "calls": [call("memory", "token_usage"), call("memory", "delta"), call("memory", "dedup")]},
        {"setup": {}, "calls": [call("memory"), call("verification")]},
        {"setup": {"mock_response": {"facts": [{"what": "canned"}]}}, "calls": [call("retain_extract_facts", "retain", True), call("memory")]},
        {"setup": {"mock_response": ""}, "calls": [call("memory", "token_usage")]},
        {"setup": {"mock_exception": "boom"}, "calls": [call("retain_extract_facts", "retain", True), call("memory")]},
        {"setup": {"mock_exception": "boom", "mock_response": "unused"}, "calls": [call("memory_think")]},
        {"setup": {}, "calls": [call("retain_extract_facts", "retain", True, msgs=[{"role": "system", "content": "no user"}])]},
    ]


def gen_mock_call_with_tools() -> list[dict]:
    reflect = ["recall", "search_observations", "search_mental_models", "expand", "done"]
    no_done = ["recall", "expand"]
    long_q = "Q" * 150 + " Ü" * 40

    def user(t: Any) -> dict:
        return {"role": "user", "content": t}

    def one(choice: str, msgs: list) -> dict:
        return {"messages": msgs, "tool_choice": choice}

    return [
        {"setup": {}, "tools": reflect, "calls": [one("named:recall", [user("Where does Anna work?")])]},
        {"setup": {}, "tools": reflect, "calls": [one("named:search_observations", [user("first question"), {"role": "assistant", "content": "x"}, user("   ")])]},
        {"setup": {}, "tools": reflect, "calls": [one("named:search_mental_models", [user([{"type": "text", "text": "parts"}])])]},
        {"setup": {}, "tools": reflect, "calls": [one("named:recall", [user(long_q)])]},
        {"setup": {}, "tools": reflect, "calls": [one("named:expand", [user("q")])]},
        {"setup": {}, "tools": reflect, "calls": [one("named:done", [user("q")])]},
        {"setup": {}, "tools": reflect, "calls": [one("auto", [user("q")]), one("required", [user("q")])]},
        {"setup": {}, "tools": no_done, "calls": [one("auto", [user("q")]), one("named:recall", [])]},
        {"setup": {"mock_response": [{"name": "recall", "arguments": {"query": "a"}}, {"name": "done"}]}, "tools": reflect, "calls": [one("auto", [user("q")])]},
        {"setup": {"mock_response": {"not": "a list"}}, "tools": reflect, "calls": [one("auto", [user("q")])]},
        {"setup": {"mock_exception": "tool boom"}, "tools": reflect, "calls": [one("auto", [user("q")]), one("auto", [user("q")])]},
    ]


GENERATORS: dict[str, Callable[[], list[dict]]] = {
    "retain.extraction_prompt": gen_retain_extraction_prompt,
    "retain.chunk_parts": gen_retain_chunk_parts,
    "retain.shape_repair": gen_retain_shape_repair,
    "llm.reask_messages": gen_reask_messages,
    "consolidation.system": gen_consolidation_system,
    "consolidation.input": gen_consolidation_input,
    "consolidation.batch": gen_consolidation_batch,
    "consolidation.reask": gen_consolidation_reask,
    "consolidation.dedup": gen_consolidation_dedup,
    "consolidation.prompt_time": gen_consolidation_prompt_time,
    "reflect.system_for_tools": gen_reflect_system_for_tools,
    "reflect.agent_user": gen_reflect_agent_user,
    "reflect.final_system": gen_reflect_final_system,
    "reflect.final_prompt": gen_reflect_final_prompt,
    "reflect.done_request": gen_reflect_done_request,
    "reflect.claims_prompt": gen_reflect_claims_prompt,
    "reflect.reduce_prompt": gen_reflect_reduce_prompt,
    "reflect.split_context_history": gen_reflect_split_context_history,
    "reflect.mm_refresh_context": gen_reflect_mm_refresh_context,
    "reflect.disposition_line": gen_reflect_disposition_line,
    "reflect.structured_output": gen_reflect_structured_output,
    "reflect.length_rewrite": gen_reflect_length_rewrite,
    "delta.structured_delta_prompt": gen_delta_prompt,
    "delta.structured_retraction_prompt": gen_retraction_prompt,
    "delta.correction": gen_delta_correction,
    "delta.unreachable_correction": gen_delta_unreachable,
    "tools.as_text_messages": gen_tools_as_text_messages,
    "tools.turn_request": gen_tools_turn_request,
    "tools.response_schema": gen_tools_response_schema,
    "tools.reply_violation": gen_tools_reply_violation,
    "mock.build_facts": gen_mock_build_facts,
    "mock.build_consolidation": gen_mock_build_consolidation,
    "mock.call": gen_mock_call,
    "mock.call_with_tools": gen_mock_call_with_tools,
}

# ---------------------------------------------------------------- matrix flags (coverage)


def _cfg(a: dict, key: str, default: Any = None) -> Any:
    return a.get("config", {}).get(key, default)


def _truthy(v: Any) -> bool:
    return bool(v)


# builder -> flag -> predicate over args; every flag must be seen both True and False.
FLAGS: dict[str, dict[str, Callable[[dict], bool]]] = {
    "retain.extraction_prompt": {
        "mode=verbose": lambda a: _cfg(a, "retain_extraction_mode") == "verbose",
        "mode=verbatim": lambda a: _cfg(a, "retain_extraction_mode") == "verbatim",
        "mode=custom+instructions": lambda a: _cfg(a, "retain_extraction_mode") == "custom" and bool(_cfg(a, "retain_custom_instructions")),
        "mode=custom-empty": lambda a: _cfg(a, "retain_extraction_mode") == "custom" and not _cfg(a, "retain_custom_instructions"),
        "causal": lambda a: _cfg(a, "retain_extract_causal_links", True),
        "optional_dims": lambda a: _truthy(_cfg(a, "retain_optional_fact_dimensions")),
        "labels": lambda a: _truthy(_cfg(a, "entity_labels")),
        "labels.map": lambda a: _cfg(a, "entity_labels") == LABELS_MAP,
        "free_form_entities": lambda a: _cfg(a, "entities_allow_free_form", True),
        "output_language": lambda a: _truthy(_cfg(a, "llm_output_language")),
        "labels.enum": lambda a: _cfg(a, "entity_labels") == LABELS_ENUM,
        "labels.text": lambda a: _cfg(a, "entity_labels") == LABELS_TEXT,
    },
    "retain.chunk_parts": {
        "mission": lambda a: _truthy(_cfg(a, "retain_mission")),
        "output_language": lambda a: _truthy(_cfg(a, "llm_output_language")),
        "custom_instructions": lambda a: _cfg(a, "retain_extraction_mode") == "custom" and bool(_cfg(a, "retain_custom_instructions")),
        "event_date": lambda a: a["event_date"] is not None,
        "event_date.aware": lambda a: a["event_date"] is not None and datetime.fromisoformat(a["event_date"]["$dt"]).tzinfo is not None,
        "event_date.microseconds": lambda a: a["event_date"] is not None and datetime.fromisoformat(a["event_date"]["$dt"]).microsecond != 0,
        "metadata": lambda a: _truthy(a["metadata"]),
        "agent_name": lambda a: _truthy(a["agent_name"]),
        "context": lambda a: _truthy(a["context"]),
        "attachments": lambda a: "⟦hs-att:" in a["chunk"],
        "multi_chunk": lambda a: a["total_chunks"] > 1,
        "mission.braces": lambda a: "{" in (_cfg(a, "retain_mission") or ""),
        "mission.non_ascii": lambda a: not (_cfg(a, "retain_mission") or "").isascii(),
        "event_date.nonzero_offset": lambda a: a["event_date"] is not None
        and bool(datetime.fromisoformat(a["event_date"]["$dt"]).utcoffset()),
        "mode=verbose": lambda a: _cfg(a, "retain_extraction_mode") == "verbose",
        "mode=verbatim": lambda a: _cfg(a, "retain_extraction_mode") == "verbatim",
        "causal": lambda a: _cfg(a, "retain_extract_causal_links", True),
        "optional_dims": lambda a: _truthy(_cfg(a, "retain_optional_fact_dimensions")),
        "labels": lambda a: _truthy(_cfg(a, "entity_labels")),
        "free_form_entities": lambda a: _cfg(a, "entities_allow_free_form", True),
        "metadata.empty_dict": lambda a: a["metadata"] == {},
    },
    "retain.shape_repair": {
        "foreign_keys": lambda a: _truthy(a["foreign_keys"]),
        "unreadable": lambda a: _truthy(a["unreadable"]),
        "labels": lambda a: _truthy(_cfg(a, "entity_labels")),
        "free_form_entities": lambda a: _cfg(a, "entities_allow_free_form", True),
    },
    "mock.build_facts": {
        "user_message": lambda a: any(m.get("role") == "user" for m in a["messages"]),
        "multimodal": lambda a: any(isinstance(m.get("content"), list) for m in a["messages"]),
    },
    "mock.call": {
        "mock_response": lambda a: "mock_response" in a["setup"],
        "mock_exception": lambda a: "mock_exception" in a["setup"],
        "skip_validation": lambda a: any(c["skip_validation"] for c in a["calls"]),
        "response_format": lambda a: any(c["response_format"] for c in a["calls"]),
    },
    "mock.call_with_tools": {
        "named": lambda a: any(c["tool_choice"].startswith("named:") for c in a["calls"]),
        "done_offered": lambda a: "done" in a["tools"],
        "mock_response": lambda a: "mock_response" in a["setup"],
    },
    "llm.reask_messages": {
        "reply.dict_or_list": lambda a: isinstance(a["reply"], (dict, list)),
        "reply.str": lambda a: isinstance(a["reply"], str),
    },
    "consolidation.system": {"output_language": lambda a: _truthy(a["llm_output_language"])},
    "consolidation.input": {
        "mission": lambda a: _truthy(a["observations_mission"]),
        "capacity_note": lambda a: _truthy(a["observation_capacity_note"]),
        "timezone": lambda a: _truthy(a["timezone_name"]),
    },
    "consolidation.batch": {
        "observations": lambda a: _truthy(a["observations"]),
        "observations.n>1": lambda a: len(a["observations"]) > 1,
        "source_facts": lambda a: _truthy(a["source_facts"]),
        "facts.n>1": lambda a: len(a["memories"]) > 1,
        "closest": lambda a: _truthy(a["closest"]),
        "capacity.limit": lambda a: a["remaining_observation_slots"] is not None,
        "capacity.full": lambda a: a["remaining_observation_slots"] == 0,
        "output_language": lambda a: _truthy(_cfg(a, "llm_output_language")),
        "mission": lambda a: _truthy(_cfg(a, "observations_mission")),
        "timezone.non_utc": lambda a: _cfg(a, "default_timezone") not in (None, "UTC"),
    },
    "reflect.system_for_tools": {
        "has_mental_models": lambda a: a["has_mental_models"],
        "include_observations": lambda a: a["include_observations"],
        "budget": lambda a: _truthy(a["budget"]),
        "answer_as_document": lambda a: a["answer_as_document"],
        "answer_ready": lambda a: a["answer_ready"],
        "directives": lambda a: _truthy(a["directives"]),
        "disposition": lambda a: _truthy(a["bank_profile"].get("disposition")),
        "context": lambda a: _truthy(a["context"]),
        "mission": lambda a: _truthy(a["bank_profile"].get("mission")),
        "bank_name": lambda a: "name" in a["bank_profile"],
        "output_language": lambda a: _truthy(a["llm_output_language"]),
        "tz.utc": lambda a: a["tz"] in (None, "UTC"),
    },
    "reflect.agent_user": {
        "mission": lambda a: _truthy((a["mission"] or "").strip()),
        "output_language": lambda a: _truthy(a["llm_output_language"]),
    },
    "reflect.final_system": {
        "mission": lambda a: _truthy(a["mission"]),
        "directives": lambda a: _truthy(a["directives"]),
        "output_language": lambda a: _truthy(a["llm_output_language"]),
    },
    "reflect.final_prompt": {
        "history": lambda a: _truthy(a["context_history"]),
        "additional_context": lambda a: _truthy(a["additional_context"]),
        "max_tokens": lambda a: a["max_tokens"] is not None,
        "output_language": lambda a: _truthy(a["llm_output_language"]),
        "mission": lambda a: _truthy(a["bank_profile"].get("mission")),
        "disposition": lambda a: _truthy(a["bank_profile"].get("disposition")),
    },
    "reflect.done_request": {
        "max_tokens": lambda a: a["max_tokens"] is not None,
        "output_language": lambda a: _truthy(a["llm_output_language"]),
        "as_document": lambda a: a["as_document"],
    },
    "reflect.reduce_prompt": {
        "sections": lambda a: _truthy(a["claim_sections"]),
        "max_tokens": lambda a: a["max_tokens"] is not None,
        "output_language": lambda a: _truthy(a["llm_output_language"]),
    },
    "reflect.mm_refresh_context": {"delta": lambda a: a["delta"]},
    "reflect.length_rewrite": {
        "document": lambda a: a["document"] is not None,
        "reask": lambda a: _truthy(a["replies"]),
    },
    "delta.structured_delta_prompt": {
        "facts": lambda a: _truthy(a["supporting_facts"]),
        "max_output_tokens": lambda a: a["max_output_tokens"] is not None,
        "max_input_tokens": lambda a: a["max_input_tokens"] is not None,
        "document_budget": lambda a: a["document_budget"] is not None,
    },
    "delta.structured_retraction_prompt": {
        "retracted": lambda a: _truthy(a["retracted_facts"]),
        "surviving": lambda a: _truthy(a["surviving_facts"]),
        "max_output_tokens": lambda a: a["max_output_tokens"] is not None,
        "max_input_tokens": lambda a: a["max_input_tokens"] is not None,
    },
    "tools.turn_request": {
        "named": lambda a: a["tool_choice"].startswith("named:"),
        "as_call": lambda a: a["as_call"],
    },
}

# ---------------------------------------------------------------- rendering


def _no_floats(v: Any, where: str) -> None:
    if isinstance(v, float):
        raise Fail(f"{where}: float in canonical JSON")
    if isinstance(v, dict):
        for x in v.values():
            _no_floats(x, where)
    elif isinstance(v, list):
        for x in v:
            _no_floats(x, where)


def encode(form: str, value: Any, where: str) -> bytes:
    if form == "text":
        if not isinstance(value, str):
            raise Fail(f"{where}: expected str, got {type(value).__name__}")
        return value.encode("utf-8")
    if form == "messages":
        if not isinstance(value, list) or not all(isinstance(m, dict) for m in value):
            raise Fail(f"{where}: expected a message list")
        _no_floats(value, where)
        # RFC 8785: for string/int/bool/null values this equals sorted keys, compact, raw UTF-8.
        return json.dumps(value, ensure_ascii=False, sort_keys=True, separators=(",", ":")).encode("utf-8")
    if form == "json":
        return json.dumps(value, ensure_ascii=False, indent=1).encode("utf-8")
    raise Fail(f"{where}: unknown form {form}")


def build_cases() -> list[dict]:
    if set(GENERATORS) != set(BUILDERS):
        raise Fail("GENERATORS and BUILDERS differ")
    cases = []
    for builder in BUILDERS:
        for n, args in enumerate(GENERATORS[builder](), 1):
            args = copy.deepcopy(args)
            expect = args.pop("expect_error", None)
            case = {"id": f"{builder}/{n:04d}", "builder": builder, "args": args}
            if expect:
                case["expect_error"] = expect
            cases.append(case)
    return cases


def render(cases: list[dict]) -> tuple[dict[str, bytes], dict]:
    files: dict[str, bytes] = {}
    entries: dict[str, dict] = {}
    for case in cases:
        fn, form = BUILDERS[case["builder"]]
        cid = case["id"]
        # Round-trip the args through JSON so the builder sees exactly what cases.jsonl holds.
        args = json.loads(json.dumps(case["args"], ensure_ascii=False))
        expect = case.get("expect_error")
        try:
            value = fn(args)
        except Fail as exc:
            raise Fail(f"{cid}: {exc}") from exc
        except Exception as exc:  # noqa: BLE001 -- recorded only when the case expects it
            if type(exc).__name__ != expect:
                raise Fail(f"{cid}: unexpected {type(exc).__name__}: {exc}") from exc
            out_form, data = "error", json.dumps({"error_class": type(exc).__name__}, separators=(",", ":")).encode()
        else:
            if expect:
                raise Fail(f"{cid}: expected {expect}, builder returned")
            out_form, data = form, encode(form, value, cid)
        rel = f"{cid}.out"
        files[rel] = data
        entries[cid] = {"form": out_form, "bytes": len(data), "sha256": sha256(data)}
    return files, entries


def coverage(cases: list[dict]) -> tuple[dict, list[str]]:
    errors: list[str] = []
    report: dict[str, Any] = {}
    by_builder: dict[str, list[dict]] = {}
    for c in cases:
        by_builder.setdefault(c["builder"], []).append(c)
    for b in REQUIRED_BUILDERS:
        if not by_builder.get(b):
            errors.append(f"coverage: builder {b} has no case")
    for b in BUILDERS:
        flags = {}
        for flag, pred in FLAGS.get(b, {}).items():
            yes = sum(1 for c in by_builder.get(b, []) if pred(c["args"]))
            no = len(by_builder.get(b, [])) - yes
            flags[flag] = [yes, no]
            if not yes or not no:
                errors.append(f"coverage: {b} flag {flag} seen only {'false' if not yes else 'true'}")
        report[b] = {"cases": len(by_builder.get(b, [])), "flags": flags}
    if len(cases) < MIN_CASES:
        errors.append(f"coverage: {len(cases)} cases < {MIN_CASES}")
    return report, errors


def generate() -> tuple[dict[Path, bytes], list[str], dict]:
    cases = build_cases()
    cases_bytes = "".join(json.dumps(c, ensure_ascii=False, separators=(",", ":")) + "\n" for c in cases).encode()
    golden, entries = render(cases)
    report, errors = coverage(cases)
    lock = {
        "hindsight_api": hindsight_api.__version__,
        "generator": "tools/prompts/render_goldens.py",
        "default_now": DEFAULT_NOW,
        "cases_sha256": sha256(cases_bytes),
        "case_count": len(cases),
        "coverage": report,
        "goldens": entries,
    }
    out: dict[Path, bytes] = {CASES: cases_bytes, LOCK: (json.dumps(lock, ensure_ascii=False, indent=1) + "\n").encode()}
    for rel, data in golden.items():
        out[GOLDEN / rel] = data
    return out, errors, report


def main() -> int:
    ap = argparse.ArgumentParser(description=__doc__.split("\n\n")[0])
    ap.add_argument("--check", action="store_true", help="verify the files on disk, write nothing")
    opts = ap.parse_args()
    try:
        out, errors, report = generate()
    except Fail as exc:
        print(f"error: {exc}", file=sys.stderr)
        return 1
    on_disk = {p for p in GOLDEN.rglob("*") if p.is_file()} if GOLDEN.exists() else set()
    stray = sorted(on_disk - set(out))
    if opts.check:
        for path, data in out.items():
            if not path.exists():
                errors.append(f"missing {path.relative_to(REPO)}")
            elif path.read_bytes() != data:
                errors.append(f"differs {path.relative_to(REPO)}")
        errors += [f"stray {p.relative_to(REPO)}" for p in stray]
    else:
        for p in stray:
            p.unlink()
        for path, data in out.items():
            path.parent.mkdir(parents=True, exist_ok=True)
            if not path.exists() or path.read_bytes() != data:
                path.write_bytes(data)
    for e in errors[:50]:
        print(f"error: {e}", file=sys.stderr)
    if len(errors) > 50:
        print(f"error: ... {len(errors) - 50} more", file=sys.stderr)
    n_cases = out[CASES].count(b"\n")
    flags = [v for b in report.values() for v in b["flags"].values()]
    both = sum(1 for yes, no in flags if yes and no)
    required = sum(1 for b in REQUIRED_BUILDERS if report.get(b, {}).get("cases"))
    print(
        f"{'ok' if not errors else 'FAIL'}: {n_cases} cases, {len(BUILDERS)} builders "
        f"({required}/{len(REQUIRED_BUILDERS)} required covered), {both}/{len(flags)} flags in both values, "
        f"{len(out) - 2} golden files, {len(errors)} errors"
    )
    return 1 if errors else 0


if __name__ == "__main__":
    sys.exit(main())
