"""Write static_keys.json: what Hindsight's static-keys-tenant extension answers for settings and keys.

Run with Hindsight 1.4.1's Python and PYTHONPATH=<reference>/hindsight-extensions/static-keys-tenant."""

import asyncio
import json
import pathlib

from hindsight_api.models import RequestContext
from hindsight_ext_static_keys_tenant import StaticKeysTenantExtension

USERS = "rafael:key-a, Sophie : key-b ,rafael:key-c,,jane-doe:key:with:colons,_x:ключ"
CONFIGS = [
    {"users": USERS},
    {"users": USERS, "schema_prefix": "Team_1"},
    {"users": "Rafael:k1,rafael:k2,RAFAEL:k3"},
    {"users": "a:k1", "mcp_auth_disabled": "false"},
    {"users": "a:k1", "mcp_auth_disabled": "True"},
    {"users": "a:k1", "mcp_auth_disabled": "yes"},
    {"users": "a:k1", "mcp_auth_disabled": "on"},
    {},
    {"users": "  "},
    {"users": ","},
    {"users": "a:k1", "schema_prefix": ""},
    {"users": "a:k1", "schema_prefix": "1a"},
    {"users": "a:k1", "schema_prefix": "a-b"},
    {"users": "a:k1", "schema_prefix": "a;drop schema public"},
    {"users": "a:k1", "schema_prefix": "é"},
    {"users": "a:k1", "schema_prefix": "ok\n"},
    {"users": "sk-leak"},
    {"users": "a:k1,sk-leak"},
    {"users": "a:k1,,sk-leak"},
    {"users": "a:"},
    {"users": ":sk-leak"},
    {"users": ":"},
    {"users": " : sk-leak"},
    {"users": "1a:sk-leak"},
    {"users": "a b:sk-leak"},
    {"users": "a.b:sk-leak"},
    {"users": "é:sk-leak"},
    {"users": "a'b:sk-leak"},
    {"users": "a\nb:sk-leak"},
    {"users": "-a:sk-leak"},
    {"users": "jane-doe:k1,jane_doe:k2"},
    {"users": "Jane-Doe:k1,jane_doe:k2"},
    {"users": "a:sk-leak,b:sk-leak"},
    {"users": "a:sk-leak,a:sk-leak"},
    {"users": "a" * 58 + ":k1"},
    {"users": "a" * 59 + ":k1"},
    {"users": "a" * 59 + ":k1", "schema_prefix": "u"},
    {"users": "\u00a0a\u00a0:\u2003k1\u2003"},
    {"users": "\x1ca\x1f:\x1ck1\x1f"},
]
KEYS = [None, "", "key-a", "key-b", " key-b", "key-c", "key:with:colons", "key", "KEY-A", "ключ", "k1", "k2", "k3", "sk-leak", "\udcff"]


class Context:
    async def run_migration(self, schema):
        pass


async def answers(config):
    try:
        ext = StaticKeysTenantExtension(config)
    except Exception as e:
        return {"error": str(e)}
    ext.set_context(Context())
    out = []
    for key in KEYS:
        rc = RequestContext(api_key=key)
        try:
            tenant = await ext.authenticate(rc)
            out.append([tenant.schema_name, rc.tenant_id, rc.api_key_id])
        except Exception as e:
            out.append(str(e))
    return {"tenants": [[t.schema, t.tenant_id] for t in await ext.list_tenants()], "answers": out}


async def main():
    cases = [{"config": c, **await answers(c)} for c in CONFIGS]
    path = pathlib.Path(__file__).with_name("static_keys.json")
    keys = [None if k is None else k.encode("utf-8", "surrogateescape").decode("latin-1") for k in KEYS]
    path.write_text(json.dumps({"keys": keys, "cases": cases}, ensure_ascii=False, indent=1) + "\n")


asyncio.run(main())
