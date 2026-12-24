"""Write bank_routes.json: what Hindsight's bank-llm-routing extension answers for settings and targets.

Run with Hindsight 1.4.1's Python and PYTHONPATH=<reference>/hindsight-extensions/bank-llm-routing."""

import asyncio
import json
import pathlib

from hindsight_api.extensions.llm_request import LLMRequestTarget
from hindsight_ext_bank_llm_routing import BankLLMRoutingExtension

ROUTES = [
    {"bank": "acme-admin", "api_key": "sk-admin"},
    {"bank": "acme-*", "operation": "reflect", "llm": {"provider": "openai", "model": "strong", "api_key": "sk-r"}},
    {"bank": "acme-*", "operation": "consolidation*", "llm": {"provider": "openai", "model": "mid"}, "api_key": "sk-c"},
    {"bank": "acme-*", "schema": "tenant_a", "api_key": "sk-a", "headers": {"x-team": "a", "X-Два": "б"}},
    {"bank": "user-?", "provider": "openai", "model": "gpt-*", "api_key": "sk-gw"},
    {"bank": "[ab]1", "headers": {"x-b": "1"}},
    {"bank": "none-op", "operation": "?*", "api_key": "sk-op"},
]
CONFIGS = [
    {"routes": json.dumps(ROUTES)},
    {"routes": json.dumps(ROUTES), "unmatched": " Server "},
    {"routes": '[{"bank": "*", "api_key": "k", "schema": null, "llm": null, "operation": null}]', "unmatched": ""},
    {"routes": '[{"bank": "x", "bank": "a*", "api_key": "k"}]', "unmatched": "server"},
    {},
    {"routes": "  "},
    {"routes": "not json sk-leak"},
    {"routes": '[{"bank": "a",\n "api_key": sk-leak}]'},
    {"routes": "[]"},
    {"routes": "{}"},
    {"routes": '["sk-leak"]'},
    {"routes": '[{"bank": "ok", "api_key": "k"}, {"bank": "a-*", "api_ky": "sk-leak"}]'},
    {"routes": '[{"api_key": "sk-leak"}]'},
    {"routes": '[{"bank": null, "api_key": 5, "schema": "", "zz": 1, "aa": 2}]'},
    {"routes": '[{"bank": "a-*"}]'},
    {"routes": '[{"bank": "a-*", "headers": {}}]'},
    {"routes": '[{"bank": "a-*", "headers": null}]'},
    {"routes": '[{"bank": "a-*", "headers": ["sk-leak"], "llm": "sk-leak"}]'},
    {"routes": '[{"bank": "a-*", "headers": {"x": 1, "y": null}}]'},
    {"routes": '[{"bank": "a-*", "llm": {"provider": "openai", "api_key": "sk-leak"}}]'},
    {"routes": '[{"bank": "a-*", "llm": {"provider": "", "model": 1, "key": "sk-leak", "base_url": ""}}]'},
    {"routes": '[{"bank": "", "api_key": "sk-leak"}]'},
    {"routes": '[{"bank": "a", "api_key": "  "}]'},
    {"routes": '[{"bank": "a", "api_key": "sk-leak", "headers": {"x": "a\\r\\nb: sk-leak"}}]'},
    {"routes": '[{"bank": "a", "headers": {"x\\u0000": "a"}}]'},
    {"routes": '[{"bank": "*", "api_key": "sk"}]', "unmatched": "allow"},
    {"routes": '[{"bank": "*", "api_key": "sk"}]', "unmatched": "  "},
]
TARGETS = [
    [schema, bank, operation, provider, model]
    for schema in ("public", "tenant_a")
    for bank in (None, "", "acme-admin", "acme-1", "ACME-1", "user-1", "user-12", "a1", "none-op", "it's")
    for operation in (None, "retain", "reflect", "consolidation_dedup")
    for provider, model in (("openai", "gpt-4o"), ("anthropic", "gpt-4o"), ("openai", "o3"))
]


async def answer(ext, t):
    try:
        got = await ext.resolve(LLMRequestTarget(*t))
    except Exception as e:
        return {"refused": str(e)}
    if got is None:
        return None
    m = got.llm
    return {
        "llm": None if m is None else [m.provider, m.model, m.base_url, m.api_key],
        "api_key": got.api_key,
        "headers": [list(h) for h in got.headers.items()],
    }


async def main():
    out = []
    for c in CONFIGS:
        try:
            ext = BankLLMRoutingExtension(c)
        except ValueError as e:
            out.append({"config": c, "error": str(e)})
            continue
        out.append({"config": c, "log": f"{[r.describe() for r in ext.routes]}", "answers": [await answer(ext, t) for t in TARGETS]})
    text = json.dumps({"targets": TARGETS, "cases": out}, ensure_ascii=False, indent=0)
    pathlib.Path(__file__).with_name("bank_routes.json").write_text(text + "\n")


asyncio.run(main())
