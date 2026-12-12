"""Rules shared by the phase-5 rulebooks.

Retain and consolidation are answered from the request itself (one fact per sentence of the chunk, one
observation per new fact), so they are no rulebook's subject. A reflect conversation is scripted with
``agent``: forced turns call the offered tool, free turns follow the rulebook's plan, the closing turn
calls ``done`` citing every alias the conversation was shown. Deterministic: the same prompt gets the
same answer.
"""

from __future__ import annotations

import json
import re
from collections.abc import Callable, Sequence
from dataclasses import dataclass
from typing import Any

from hindsight_system_tests.payloads import Consolidation, Observation, extracted, fact
from hindsight_system_tests.rulebook import ChatRequest, StubbedReply, Stubs, _assistant_message, _tool_call
from hindsight_system_tests.steps import anchor_for

_CONTENT_RX = re.compile(r"\nContent:\n(.*?)\n\nWrite each fact", re.DOTALL)
_SENTENCE_RX = re.compile(r"(?<=[.!?])\s+")
_NAME_RX = re.compile(r"\b[A-Z][a-z]+(?:[ -][A-Z][a-z]+)*\b")
_NEW_FACT_RX = re.compile(r"^\[(F\d+)\] (.*?)(?: \| | \(|$)", re.MULTILINE)
_ALIAS_RX = re.compile(r'"id": "([fop]\d+)"')

Reply = Callable[[ChatRequest], StubbedReply]


@dataclass(frozen=True)
class FnRule:
    """A rule whose match is a predicate over the request, beside the usual substrings."""

    contains: tuple[str, ...]
    respond: Reply
    when: Callable[[ChatRequest], bool] = lambda _r: True
    tool: str | None = None
    requires_tools: bool = False
    budget: list[int] | None = None

    def matches(self, request: ChatRequest) -> bool:
        if self.budget is not None and self.budget[0] <= 0:
            return False
        return all(n in request.all_text for n in self.contains) and self.when(request)


def rule(stubs: Stubs, respond: Reply, *, step: str | None = "reflect", contains: Sequence[str] = (),
         when: Callable[[ChatRequest], bool] = lambda _r: True, times: int | None = None) -> None:
    needles = ((anchor_for(step),) if step else ()) + tuple(contains)
    budget = None if times is None else [times]

    def counted(request: ChatRequest) -> StubbedReply:
        if budget is not None:
            budget[0] -= 1
        return respond(request)

    stubs.llm.add_rule(FnRule(contains=needles, respond=counted, when=when, budget=budget))


# --- replies -------------------------------------------------------------------------------------


def text(content: str) -> Reply:
    return lambda _r: _assistant_message(content)


def call(name: str, **arguments: Any) -> Reply:
    return lambda _r: _tool_call(name, arguments)


def fail(status: int, message: str | None = None) -> Reply:
    """A provider error; ``message`` replaces the stub's generic error text (run_stub.py)."""
    msg = {"error_message": message} if message else {}
    return lambda _r: StubbedReply(message=msg, finish_reason="error", error_status=status)


def native(*calls: tuple[str, str, dict[str, Any]]) -> Reply:
    """Native tool calls ``(wire id, name, arguments)`` in one assistant message, kept native on a schema turn."""
    tool_calls = [
        {"id": wid, "type": "function", "function": {"name": name, "arguments": json.dumps(args)}}
        for wid, name, args in calls
    ]
    return lambda _r: StubbedReply(
        message={"role": "assistant", "content": None, "tool_calls": tool_calls},
        finish_reason="tool_calls",
        native=True,
    )


def aliases(request: ChatRequest) -> list[str]:
    seen: list[str] = []
    for a in _ALIAS_RX.findall(request.user_text):
        if a not in seen:
            seen.append(a)
    return seen


def done(answer: str, **extra: Any) -> Reply:
    def build(request: ChatRequest) -> StubbedReply:
        shown = aliases(request)
        args = {
            "answer": answer,
            "memory_ids": [a for a in shown if a[0] == "f"],
            "observation_ids": [a for a in shown if a[0] == "o"],
            "mental_model_ids": [a for a in shown if a[0] == "p"],
            "answer_found": True,
            **extra,
        }
        return _tool_call("done", args)

    return build


# --- turn shapes ---------------------------------------------------------------------------------


def is_free(request: ChatRequest) -> bool:
    return "answer_ready" in request.tools


def is_forced(request: ChatRequest, name: str | None = None) -> bool:
    if len(request.tools) != 1 or request.tools[0] == "done":
        return False
    return name is None or request.tools[0] == name


def is_closing(request: ChatRequest) -> bool:
    return request.tools == ("done",)


_LADDER = ("search_mental_models", "search_observations", "recall")
_RESULT_RX = re.compile(r"^Result of `([^`]+)`:", re.MULTILINE)


def free_turns_done(request: ChatRequest) -> int:
    """Calls this conversation made after its forced ladder, rejected replies of a re-ask included.

    The history renders every call alike, so the ladder is read off the results: the longest
    leading run of results that follows the ladder's order.
    """
    calls = sum(
        1
        for m in request.messages
        if m.get("role") == "assistant" and str(m.get("content") or "").lstrip().startswith('{"call"')
    )
    pos = forced = 0
    for name in _RESULT_RX.findall(request.user_text):
        if name not in _LADDER[pos:]:
            break
        pos = _LADDER.index(name) + 1
        forced += 1
    return calls - forced


def search(name: str, query: str) -> Reply:
    return call(name, reason="scripted", query=query)


def agent(stubs: Stubs, *, answer: str, query: str, contains: Sequence[str] = (),
          plan: Sequence[Reply] = (), ready: Reply | None = None, closing: Reply | None = None) -> None:
    """One reflect conversation: forced turns search, free turns follow ``plan`` then ``ready``."""
    finish = ready or call("answer_ready", answer_found=True)
    rule(stubs, closing or done(answer), contains=contains, when=is_closing)
    if plan:
        rule(stubs, lambda r: (plan[free_turns_done(r)] if free_turns_done(r) < len(plan) else finish)(r),
             contains=contains, when=is_free)
    else:
        rule(stubs, finish, contains=contains, when=is_free)
    rule(stubs, lambda r: search(r.tools[0], query)(r), contains=contains, when=is_forced)


# --- delta edits ---------------------------------------------------------------------------------

_DOCUMENT_RX = re.compile(r"```json\n(.*?)\n```", re.DOTALL)
_REFUSED = ("That reply could not be used", "Some operations in that reply")


def is_correction(request: ChatRequest) -> bool:
    """The edit call's second turn, which quotes what was wrong with the first reply."""
    return any(t in request.user_text for t in _REFUSED)


def block_saying(request: ChatRequest, needle: str) -> dict[str, str]:
    """``{section_id, block_id}`` of the shown page's block that contains ``needle``."""
    page = json.loads(_DOCUMENT_RX.search(request.user_text).group(1))
    return next(
        {"section_id": s["id"], "block_id": b["id"]}
        for s in page["sections"]
        for b in s["blocks"]
        if needle in b["text"]
    )


def ops(*operations: dict[str, Any] | Callable[[ChatRequest], dict[str, Any]]) -> Reply:
    """An operation list; a callable operation is built from the request (block ids)."""
    return lambda r: _assistant_message(
        json.dumps({"operations": [o(r) if callable(o) else o for o in operations]}, ensure_ascii=False)
    )


def in_turn(*replies: Reply) -> Reply:
    """The n-th call gets the n-th reply, the last one from then on."""
    left = list(replies)
    return lambda r: (left.pop(0) if len(left) > 1 else left[0])(r)


# --- retain --------------------------------------------------------------------------------------


def sentences(request: ChatRequest) -> list[str]:
    match = _CONTENT_RX.search(request.user_text)
    content = match.group(1) if match else ""
    return [s.strip() for s in _SENTENCE_RX.split(content) if s.strip()]


def _extract(request: ChatRequest):
    facts = []
    for s in sentences(request):
        names = sorted(set(_NAME_RX.findall(s)))
        facts.append(fact(s, who=", ".join(names) or "N/A", entities=names))
    return extracted(*facts)


def _consolidate(request: ChatRequest) -> Consolidation:
    text_ = request.user_text
    batch = text_[text_.rfind("### New facts") : text_.rfind("### Existing observations")]
    creates = [
        Observation(text=body.strip(), source_fact_ids=[fid], reason="scripted")
        for fid, body in _NEW_FACT_RX.findall(batch)
    ]
    return Consolidation(creates=creates)


def retain_rules(stubs: Stubs, *, consolidate: bool = True) -> None:
    stubs.llm.on_step("extract_facts").answers_with(_extract)
    if consolidate:
        stubs.llm.on_step("consolidate").answers_with(_consolidate)
