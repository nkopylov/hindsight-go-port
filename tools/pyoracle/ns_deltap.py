"""Delta refresh prompt builders for plan P5.9.

deltap.fit_parts runs _fit_structured_delta_prompt_parts and returns the fitted sections;
deltap.structured_delta_prompt and deltap.structured_retraction_prompt render the user prompts.
Facts are plain objects with optional id/type/text and dates; ``tz`` names the zone the delta
prompt shows fact dates in ("" keeps the default, UTC).
"""

from oracle_fns import _arg, _hs, fn


def _prompts():
    return _hs("engine.reflect.prompts")


@fn("deltap.fit_parts")
def _fit_parts(a):
    f = _prompts()._fit_structured_delta_prompt_parts(
        source_query=_arg(a, "source_query", str),
        current_document_json=_arg(a, "current_document_json", str),
        candidate_markdown=_arg(a, "candidate_markdown", str),
        facts_block=_arg(a, "facts_block", str),
        budget_hint=_arg(a, "budget_hint", str),
        task_footer=_arg(a, "task_footer", str),
        max_input_tokens=_arg(a, "max_input_tokens", int),
    )
    return {"document_json": f.document_json, "candidate": f.candidate, "facts": f.facts, "truncated": f.truncated}


@fn("deltap.structured_delta_prompt")
def _structured_delta_prompt(a):
    from zoneinfo import ZoneInfo

    zone = a.get("tz")
    extra = {"tz": ZoneInfo(zone)} if zone else {}
    return _prompts().build_structured_delta_prompt(
        **extra,
        current_document_json=_arg(a, "current_document_json", str),
        supporting_facts=_arg(a, "supporting_facts", list),
        source_query=_arg(a, "source_query", str),
        max_output_tokens=a.get("max_output_tokens"),
        max_input_tokens=a.get("max_input_tokens"),
        document_tokens=a.get("document_tokens"),
        document_budget=a.get("document_budget"),
    )


@fn("deltap.structured_retraction_prompt")
def _structured_retraction_prompt(a):
    return _prompts().build_structured_retraction_prompt(
        current_document_json=_arg(a, "current_document_json", str),
        retracted_facts=_arg(a, "retracted_facts", list),
        surviving_facts=_arg(a, "surviving_facts", list),
        source_query=_arg(a, "source_query", str),
        max_output_tokens=a.get("max_output_tokens"),
        max_input_tokens=a.get("max_input_tokens"),
    )


def seeds():
    doc = '{"version":2,"sections":[{"id":"s","heading":"S","level":2,"blocks":[{"id":"b1","text":"Anna {x}"}]}]}'
    return [
        ("deltap.fit_parts", {"source_query": "q", "current_document_json": doc * 400, "candidate_markdown": "",
                              "facts_block": "- [world:f1] fact", "budget_hint": "", "task_footer": "## Task",
                              "max_input_tokens": 2000}, "ok"),
        ("deltap.structured_delta_prompt", {"current_document_json": doc, "supporting_facts": [{"id": "f1", "type": "world", "text": " a\nb "}, {}],
                                            "source_query": "{q}", "max_output_tokens": 1200, "document_tokens": 900,
                                            "document_budget": 1000}, "ok"),
        ("deltap.structured_retraction_prompt", {"current_document_json": doc, "retracted_facts": [{"text": "gone"}],
                                                 "surviving_facts": [], "source_query": "q", "max_input_tokens": 0}, "ok"),
    ]
