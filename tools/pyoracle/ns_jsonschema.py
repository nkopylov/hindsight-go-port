"""jsonschema.* oracle functions (plan phase 2, P2.7): the response schemas of
engine/structured_output.py for the retain extraction model built by
fact_extraction._build_extraction_prompt_and_schema, and for consolidation's per-batch model.

Results are {"name": model class name, "strict": text, "provider": text}; both texts are
json.dumps(schema, indent=2, ensure_ascii=False), the bytes the provider sends.
"""

import json
import typing
from types import SimpleNamespace

from oracle_fns import _arg, _hs, fn


def _pretty(schema):
    return json.dumps(schema, indent=2, ensure_ascii=False)


def _texts(model):
    so = _hs("engine.structured_output")
    return {
        "name": model.__name__,
        "strict": _pretty(so.strict_json_schema(model)),
        "provider": _pretty(so.provider_json_schema(model)),
    }


@fn("jsonschema.retain")
def _retain(a):
    # typing caches Optional[Literal[...]] by the Literal's value set, so a permutation seen
    # earlier in the process would leak its order; answer as a fresh process does.
    for clear in typing._cleanups:
        clear()
    fe = _hs("engine.retain.fact_extraction")
    cfg = SimpleNamespace(
        retain_extraction_mode=_arg(a, "mode", str),
        retain_custom_instructions=_arg(a, "custom_instructions", str, ""),
        retain_extract_causal_links=_arg(a, "causal", bool),
        llm_supports_string_pattern=_arg(a, "pattern", bool),
        retain_optional_fact_dimensions=_arg(a, "optdims", bool),
        entity_labels=_arg(a, "entity_labels", None, None),
        entities_allow_free_form=_arg(a, "free_form", bool, True),
        llm_output_language=None,
        retain_mission=None,
    )
    return _texts(fe._build_extraction_prompt_and_schema(cfg).response_schema)


@fn("jsonschema.consolidation_facts")
def _consolidation_facts(a):
    cons = _hs("engine.consolidation.consolidator")
    return _texts(cons._build_fact_response_model(_arg(a, "fact_ids", list)))


class _CaptureLLM:
    model = None

    async def call(self, **kw):
        self.model = kw["response_format"]
        raise RuntimeError("captured")


@fn("jsonschema.structured_response")
def _structured_response(a):
    """reflect's StructuredResponse model for a caller's response_schema, built by
    _generate_structured_output itself; {"error": ...} when it refuses the schema first."""
    import asyncio

    agent = _hs("engine.reflect.agent")
    llm = _CaptureLLM()
    res = asyncio.run(agent._generate_structured_output("answer", _arg(a, "schema", dict), llm, "oracle"))
    if llm.model is None:
        return {"error": res.error}
    return _texts(llm.model)


def seeds():
    out = []
    base = {"mode": "concise", "causal": True, "pattern": False, "optdims": False}
    out.append(("jsonschema.retain", base, "ok"))
    out.append(("jsonschema.retain", {**base, "mode": "verbatim", "pattern": True, "optdims": True}, "ok"))
    labels = [
        {"key": "x", "type": "map", "fields": {"y": {"type": "text"}}},
        {"key": "X", "type": "map", "fields": {"z": {"type": "text"}}},
        {"key": "default", "type": "multi-values", "values": [{"value": "a"}, {"value": "a"}]},
    ]
    out.append(("jsonschema.retain", {**base, "entity_labels": labels, "free_form": False}, "ok"))
    out.append(("jsonschema.retain", {**base, "entity_labels": [{"key": "_x", "type": "text"}]}, "PydanticUserError"))
    out.append(("jsonschema.consolidation_facts", {"fact_ids": ["F1", "aü"]}, "ok"))
    nested = {"type": "object", "properties": {"n": {"type": "string"}}, "required": ["n"]}
    out.append(("jsonschema.structured_response", {"schema": {"properties": {"a": nested, "b": {"type": "array", "items": nested}}}}, "ok"))
    return out
