"""Reflect prompt builders for the free-slot fuzz of plan P5.8.

Each reflectp.* function renders one builder of engine/reflect/prompts.py, agent.py or
tools_schema.py with the given slots. `tz` is null (UTC), an IANA key or a fixed "+HH:MM"; `now`
is an ISO instant pinned for the call only. History outputs are plain JSON values.
"""

import asyncio
import contextlib
import copy
import datetime as dt

from oracle_fns import _arg, _hs, fn


def _prompts():
    return _hs("engine.reflect.prompts")


def _tz(name):
    if name is None:
        return dt.timezone.utc
    if name[:1] in "+-":
        sign = -1 if name[0] == "-" else 1
        hh, mm = name[1:].split(":")
        return dt.timezone(sign * dt.timedelta(hours=int(hh), minutes=int(mm)))
    from zoneinfo import ZoneInfo

    return ZoneInfo(name)


@contextlib.contextmanager
def _frozen(now):
    mod = _prompts()
    instant = dt.datetime.fromisoformat(now)

    class Frozen(dt.datetime):
        @classmethod
        def now(cls, tz=None):
            return instant.astimezone(tz) if tz is not None else instant.replace(tzinfo=None)

    saved = mod.datetime
    mod.datetime = Frozen
    try:
        yield
    finally:
        mod.datetime = saved


@fn("reflectp.system_for_tools")
def _system_for_tools(a):
    return _prompts().build_system_prompt_for_tools(
        _arg(a, "bank_profile", dict),
        context=a.get("context"),
        directives=a.get("directives"),
        has_mental_models=_arg(a, "has_mental_models", bool),
        include_observations=_arg(a, "include_observations", bool),
        budget=a.get("budget"),
        answer_as_document=_arg(a, "answer_as_document", bool),
        llm_output_language=a.get("llm_output_language"),
        answer_ready=_arg(a, "answer_ready", bool),
        include_recall=_arg(a, "include_recall", bool),
        include_expand=_arg(a, "include_expand", bool),
    )


@fn("reflectp.agent_user")
def _agent_user(a):
    with _frozen(_arg(a, "now", str)):
        return _prompts().build_agent_user_prompt(
            _arg(a, "query", str), a.get("llm_output_language"), a.get("mission"), _tz(a.get("tz"))
        )


@fn("reflectp.final_system")
def _final_system(a):
    with _frozen(_arg(a, "now", str)):
        return _prompts().build_final_system_prompt(
            a.get("mission"), a.get("llm_output_language"), a.get("directives"), _tz(a.get("tz"))
        )


@fn("reflectp.final_prompt")
def _final_prompt(a):
    return _prompts().build_final_prompt(
        _arg(a, "query", str),
        _arg(a, "context_history", list),
        _arg(a, "bank_profile", dict),
        additional_context=a.get("additional_context"),
        max_context_tokens=_arg(a, "max_context_tokens", int),
        max_tokens=a.get("max_tokens"),
        llm_output_language=a.get("llm_output_language"),
        as_document=_arg(a, "as_document", bool),
    )


@fn("reflectp.done_request")
def _done_request(a):
    return _prompts().build_done_request_prompt(
        _arg(a, "query", str), a.get("max_tokens"), a.get("llm_output_language"), as_document=_arg(a, "as_document", bool)
    )


@fn("reflectp.claims_prompt")
def _claims_prompt(a):
    return _prompts().build_chunk_claims_prompt(_arg(a, "query", str), _arg(a, "chunk", list))


@fn("reflectp.reduce_prompt")
def _reduce_prompt(a):
    return _prompts().build_reduce_prompt(
        _arg(a, "query", str),
        _arg(a, "claim_sections", list),
        _arg(a, "bank_profile", dict),
        additional_context=a.get("additional_context"),
        max_tokens=a.get("max_tokens"),
        llm_output_language=a.get("llm_output_language"),
        as_document=_arg(a, "as_document", bool),
    )


@fn("reflectp.disposition_line")
def _disposition_line(a):
    return _prompts().bank_disposition_line(_arg(a, "bank_profile", dict))


@fn("reflectp.mm_refresh_context")
def _mm_refresh_context(a):
    return _prompts().build_mental_model_refresh_context(_arg(a, "name", str), delta=_arg(a, "delta", bool))


@fn("reflectp.get_reflect_tools")
def _get_reflect_tools(a):
    return _hs("engine.reflect.tools_schema").get_reflect_tools(
        directive_rules=a.get("directive_rules"),
        include_mental_models=_arg(a, "include_mental_models", bool),
        include_observations=_arg(a, "include_observations", bool),
        include_recall=_arg(a, "include_recall", bool),
        include_expand=_arg(a, "include_expand", bool),
        answer_as_document=_arg(a, "answer_as_document", bool),
        llm_output_language=a.get("llm_output_language"),
        answer_ready=_arg(a, "answer_ready", bool),
    )


class _Captured(BaseException):
    def __init__(self, messages):
        super().__init__("captured")
        self.messages = messages


class _Capture:
    async def call(self, messages=None, **kwargs):
        raise _Captured(copy.deepcopy(messages))


@fn("reflectp.structured_output")
def _structured_output(a):
    """The extraction request, or the error the reference reports instead of calling the model."""
    agent = _hs("engine.reflect.agent")
    try:
        res = asyncio.run(agent._generate_structured_output(_arg(a, "answer", str), _arg(a, "response_schema", dict), _Capture(), "oracle"))
    except _Captured as c:
        return {"messages": c.messages}
    return {"error": res.error}


def seeds():
    profile = {"name": "Семья", "mission": "Keep {x}", "disposition": {"skepticism": 1, "literalism": 3}}
    return [
        ("reflectp.system_for_tools", {"bank_profile": profile, "context": "c {y}", "directives": [{"name": "N", "content": "C"}],
                                       "has_mental_models": True, "include_observations": False, "budget": "MID",
                                       "answer_as_document": True, "llm_output_language": None, "answer_ready": True,
                                       "include_recall": False, "include_expand": False}, "ok"),
        ("reflectp.disposition_line", {"bank_profile": {"disposition": {"skepticism": 9}}}, "ValidationError"),
        ("reflectp.final_system", {"mission": "{{{c}}}", "directives": None, "tz": "Etc/UTC", "now": "2026-11-08T06:35:27+00:00"}, "ok"),
        ("reflectp.final_prompt", {"query": "q", "context_history": [{"tool": "recall", "output": {"memories": [{"id": "f1"}]}}],
                                   "bank_profile": {}, "max_context_tokens": 10, "as_document": False}, "ok"),
        ("reflectp.structured_output", {"answer": "a", "response_schema": {"properties": {"x": "bad"}}}, "ok"),
        ("reflectp.get_reflect_tools", {"directive_rules": ["r {x}"], "include_mental_models": False, "include_observations": True,
                                        "include_recall": True, "include_expand": False, "answer_as_document": True,
                                        "llm_output_language": "{German}", "answer_ready": True}, "ok"),
        ("reflectp.disposition_line", {"bank_profile": profile}, "ok"),
        ("reflectp.agent_user", {"query": "What did Alice do {x}?", "llm_output_language": "German", "mission": "Track the family",
                                 "tz": "Europe/Berlin", "now": "2026-11-08T06:35:27+00:00"}, "ok"),
        ("reflectp.agent_user", {"query": "q", "tz": "+05:30", "now": "2026-01-02T03:04:05+00:00"}, "ok"),
        ("reflectp.done_request", {"query": "Summarize the week", "max_tokens": 500, "as_document": True}, "ok"),
        ("reflectp.claims_prompt", {"query": "Where does Alice live?",
                                    "chunk": [{"tool": "recall", "output": {"memories": [{"id": "f1", "text": "Alice moved to Berlin."}]}}]}, "ok"),
        ("reflectp.reduce_prompt", {"query": "Where does Alice live?", "claim_sections": ["- Alice lives in Berlin [f1]"],
                                    "bank_profile": profile, "additional_context": "ctx", "llm_output_language": "French",
                                    "as_document": False}, "ok"),
        ("reflectp.mm_refresh_context", {"name": "Team {x}", "delta": True}, "ok"),
        ("reflectp.mm_refresh_context", {"name": "Team", "delta": False}, "ok"),
    ]
