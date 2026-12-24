"""config.* oracle functions (internal/config, internal/configresolver, plan P1.14, P1.15)."""

import asyncio
import contextlib
import dataclasses
import json
import os
import subprocess
import sys

from oracle_fns import OracleArgError, _arg, _hs, fn, to_json


@fn("config.configurable_fields")
def _configurable_fields(a):
    return sorted(_hs("config").HindsightConfig.get_configurable_fields())


def _typed(v):
    return {"t": "list" if isinstance(v, frozenset) else type(v).__name__, "v": to_json(sorted(v) if isinstance(v, frozenset) else v)}


@fn("config.from_env")
def _from_env(a):
    """HindsightConfig.from_env() with exactly {"env": {...}} as the process environment.

    Returns {"fields": {name: {"t": type name, "v": value}}} in dataclass order, plus the
    configurable and credential sets; a startup error propagates as the exception.
    """
    env = _arg(a, "env", dict)
    if not all(isinstance(k, str) and isinstance(v, str) for k, v in env.items()):
        raise OracleArgError("env must map str to str")
    cfg_mod = _hs("config")
    saved = dict(os.environ)
    os.environ.clear()
    os.environ.update(env)
    try:
        cfg = cfg_mod.HindsightConfig.from_env()
        decision_models = {op: (d := cfg.decision_model_config(op)) and dataclasses.asdict(d) for op in cfg_mod.DECISION_MODEL_OPERATIONS}
    finally:
        os.environ.clear()
        os.environ.update(saved)
    def typed_fields(c):
        return {f.name: _typed(getattr(c, f.name)) for f in dataclasses.fields(c) if f.name not in sides}

    sides = {"query_embeddings": "QUERY", "passage_embeddings": "PASSAGE", "kb_text_embeddings": "KB_TEXT"}
    fields = typed_fields(cfg) | {name: None for name in sides}
    return {
        "sides": {side: typed_fields(c) for name, side in sides.items() if (c := getattr(cfg, name)) is not None},
        "fields": fields,
        "decision_models": decision_models,
        "configurable": sorted(cfg.get_configurable_fields()),
        "credential": sorted(cfg.get_credential_fields()),
    }


_CONFIG_CACHE = {}
_SEEDED = None


def _seeded(name, a):
    """Run name(a) in a child oracle server with PYTHONHASHSEED=0, as the reference server runs.

    This server runs under -I, which ignores PYTHONHASHSEED; the resolver's messages and public
    dict follow set iteration order, so they are produced where the seed applies.
    """
    global _SEEDED
    if _SEEDED is None or _SEEDED.poll() is not None:
        env = {k: v for k, v in os.environ.items() if not k.startswith("PYTHON")}
        env["PYTHONHASHSEED"] = "0"
        server = os.path.join(os.path.dirname(os.path.abspath(__file__)), "server.py")
        _SEEDED = subprocess.Popen([sys.executable, "-s", "-P", server], stdin=subprocess.PIPE, stdout=subprocess.PIPE, env=env)
    _SEEDED.stdin.write((json.dumps({"id": 0, "fn": name, "args": a}) + "\n").encode())
    _SEEDED.stdin.flush()
    resp = json.loads(_SEEDED.stdout.readline())
    if resp["ok"]:
        return resp["result"]
    raise type(resp["error_class"], (Exception,), {})(resp["error_msg"])


def _config_for(env):
    """HindsightConfig.from_env() under exactly env, memoized per env."""
    if not isinstance(env, dict) or not all(isinstance(k, str) and isinstance(v, str) for k, v in env.items()):
        raise OracleArgError("env must map str to str")
    key = tuple(sorted(env.items()))
    if key not in _CONFIG_CACHE:
        cfg_mod = _hs("config")
        saved = dict(os.environ)
        os.environ.clear()
        os.environ.update(env)
        try:
            _CONFIG_CACHE[key] = cfg_mod.HindsightConfig.from_env()
        finally:
            os.environ.clear()
            os.environ.update(saved)
    return _CONFIG_CACHE[key]


class _Conn:
    def __init__(self, bank_id, stored, rows=None):
        self.bank_id, self.stored, self.executed, self.rows = bank_id, stored, None, rows

    async def fetchrow(self, sql, *args):
        return None if self.stored is None else {"config": self.stored}

    async def fetch(self, sql, *args):
        if self.rows is not None:
            return [{"bank_id": b, "config": c} for b, c in self.rows]
        return [] if self.stored is None else [{"bank_id": self.bank_id, "config": self.stored}]

    async def execute(self, sql, *args):
        self.executed = args


class _Backend:
    def __init__(self, conn):
        self.conn = conn

    @contextlib.asynccontextmanager
    async def transaction(self):
        yield self.conn

    @contextlib.asynccontextmanager
    async def acquire(self):
        yield self.conn


def _resolver(env, bank_id, stored, rows=None):
    """A ConfigResolver over env whose banks table holds one row (bank_id, stored JSON text).

    rows, when given, is what the bulk query returns: [bank_id, stored JSON text or None] in order.
    """
    cfg_mod = _hs("config")
    conn = _Conn(bank_id, stored, rows)
    saved = cfg_mod._config_cache
    cfg_mod._config_cache = _config_for(env)
    try:
        r = _hs("config_resolver").ConfigResolver(_Backend(conn))
    finally:
        cfg_mod._config_cache = saved

    async def load(bank, *, cached=True):
        row = await conn.fetchrow("")
        return r._active_bank_overrides(bank, row["config"]) if row and row["config"] else {}

    r._load_bank_config = load
    return r, conn


def _dumped(v):
    return [type(v).__name__, json.dumps(v, ensure_ascii=False)]


@fn("config.resolver_facts")
def _resolver_facts(a):
    """What the Go resolver hardcodes: set orders (PYTHONHASHSEED=0), field types, names."""
    if sys.flags.hash_randomization:
        return _seeded("config.resolver_facts", a)
    cfg = _hs("config").HindsightConfig
    configurable = cfg.get_configurable_fields()
    return {
        "hash_order": list(configurable),
        "public_order": list(frozenset(configurable - cfg.get_credential_fields())),
        "field_types": [[k, [t.__name__ for t in v]] for k, v in _hs("config_resolver")._configurable_field_types().items()],
        "static": sorted(cfg.get_static_fields()),
        "redaction_labels": sorted(_hs("extensions.memory_defense").REDACTION_LABELS),
        "trigger_fields": list(_hs("engine.response_models").MentalModelTrigger.model_fields),
    }


@fn("config.update_flow")
def _update_flow(a):
    """A bank config PATCH from validation to the UPDATE; returns the persisted JSON payload.

    updates, stored, persist_stored and default_updates are JSON texts; stored is the bank row's
    config at validation (None: no row), persist_stored the row at write time. An
    OperationValidationError comes back as {"op_error": [status, reason]}; any other exception
    propagates.
    """
    if sys.flags.hash_randomization:
        return _seeded("config.update_flow", a)
    env = _arg(a, "env", dict)
    bank_id = _arg(a, "bank_id", str)
    updates = json.loads(_arg(a, "updates", str))
    default_updates = _arg(a, "default_updates", str, None)
    bank_exists = _arg(a, "bank_exists", bool)
    md = _hs("extensions.memory_defense")
    ov = _hs("extensions.operation_validator")

    async def run():
        r, conn = _resolver(env, bank_id, _arg(a, "stored", str, None))
        if "memory_defense" in updates and updates["memory_defense"] is not None:
            try:
                md.parse_policy(updates["memory_defense"])
            except ValueError as exc:
                raise ov.OperationValidationError(f"invalid memory_defense policy: {exc}", status_code=422) from exc
        projected = None
        if not bank_exists and default_updates is not None:
            du = json.loads(default_updates)
            if du:
                projected = (
                    await r.validate_bank_config_updates(bank_id, du, None, projected_bank_overrides={}, check_permissions=False)
                ).updates
        validated = await r.validate_bank_config_updates(bank_id, updates, None, projected_bank_overrides=projected)
        conn.stored = _arg(a, "persist_stored", str, None)
        await r._persist_bank_config(bank_id, validated)
        return {"payload": conn.executed[0], "cross_field": validated.parent_config is not None}

    try:
        return asyncio.run(run())
    except ov.OperationValidationError as e:
        return {"op_error": [e.status_code, e.reason]}


@fn("config.resolve")
def _resolve(a):
    """resolve_full_config, get_bank_config, the stored overrides and get_bank_configs for one bank row."""
    if sys.flags.hash_randomization:
        return _seeded("config.resolve", a)
    env = _arg(a, "env", dict)
    bank_id = _arg(a, "bank_id", str)

    async def run():
        r, _ = _resolver(env, bank_id, _arg(a, "stored", str, None))
        cfg = await r.resolve_full_config(bank_id)
        public = await r.get_bank_config(bank_id, cached=False)
        overrides = await r._load_bank_config(bank_id, cached=False)
        batch = await r.get_bank_configs([bank_id])
        return {
            "values": {k: _dumped(getattr(cfg, k)) for k in sorted(_hs("config").HindsightConfig.get_configurable_fields())},
            "public": [[k, *_dumped(v)] for k, v in public.items()],
            "overrides": [[k, *_dumped(v)] for k, v in overrides.items()],
            "batch": [[k, *_dumped(v)] for k, v in batch[bank_id].items()],
        }

    return asyncio.run(run())


@fn("config.batch")
def _batch(a):
    """get_bank_configs(bank_ids) over the bulk query's rows, in the order the query returned them."""
    if sys.flags.hash_randomization:
        return _seeded("config.batch", a)
    env = _arg(a, "env", dict)
    bank_ids = _arg(a, "bank_ids", list)
    rows = _arg(a, "rows", list)

    async def run():
        r, _ = _resolver(env, "", None, [tuple(row) for row in rows])
        batch = await r.get_bank_configs(bank_ids)
        return {b: [[k, *_dumped(v)] for k, v in batch[b].items()] for b in bank_ids}

    return asyncio.run(run())


@fn("config.cron_valid")
def _cron_valid(a):
    from croniter import croniter

    return croniter.is_valid(_arg(a, "expr", str))


@fn("config.zone_valid")
def _zone_valid(a):
    """Whether the bank-config check accepts default_timezone=key."""
    from zoneinfo import ZoneInfo, ZoneInfoNotFoundError

    try:
        ZoneInfo(_arg(a, "key", str))
    except (ZoneInfoNotFoundError, ValueError, TypeError):
        return False
    return True


@fn("config.parse_policy")
def _parse_policy(a):
    p = _hs("extensions.memory_defense").parse_policy(json.loads(_arg(a, "raw", str)))
    return {"enabled": p.enabled, "rules": [[r.on, r.action.value, sorted(r.exclude)] for r in p.rules]}


def seeds():
    return [
        ("config.configurable_fields", {}, "ok"),
        ("config.from_env", {"env": {}}, "ok"),
        ("config.resolver_facts", {}, "ok"),
        ("config.parse_policy", {"raw": '{"rules": [{"on": "x", "action": "nope"}]}'}, "ValueError"),
        ("config.parse_policy", {"raw": '{"enabled": true, "rules": [{"on": "sensitive_data", "action": "redact"}]}'}, "ok"),
        ("config.resolve", {"env": {}, "bank_id": "b", "stored": '{"retain_chunk_size": 900}'}, "ok"),
        ("config.batch", {"env": {}, "bank_ids": ["a", "b"], "rows": [["a", '{"retain_mission": "m"}'], ["b", "[1]"]]}, "ok"),
        ("config.cron_valid", {"expr": "0 3 * * mon-fri"}, "ok"),
        ("config.zone_valid", {"key": "../etc/passwd"}, "ok"),
        (
            "config.update_flow",
            {"env": {}, "bank_id": "b", "updates": '{"recall_budget_min": 2}', "stored": "{}", "persist_stored": "{}", "bank_exists": True},
            "ok",
        ),
        (
            "config.update_flow",
            {"env": {}, "bank_id": "b", "updates": '{"llm_api_key": "k"}', "stored": "{}", "persist_stored": "{}", "bank_exists": True},
            "ValueError",
        ),
        (
            "config.operation_llms",
            {
                "env": {
                    "HINDSIGHT_API_LLM_PROVIDER": "openai",
                    "HINDSIGHT_API_LLM_API_KEY": "global-key",
                    "HINDSIGHT_API_EMBEDDINGS_PROVIDER": "openai",
                    "HINDSIGHT_API_EMBEDDINGS_OPENAI_API_KEY": "k",
                    "HINDSIGHT_API_RERANKER_PROVIDER": "rrf",
                    "HINDSIGHT_API_DATABASE_URL": "postgresql://x@127.0.0.1:1/x",
                    "HINDSIGHT_API_RETAIN_LLM_MODEL": "cheap",
                    "HINDSIGHT_API_REFLECT_LLM_PROVIDER": "groq",
                    "HINDSIGHT_API_REFLECT_LLM_BASE_URL": "http://reflect/v1",
                }
            },
            "ok",
        ),
        (
            "config.operation_chains",
            {
                "env": {
                    "HINDSIGHT_API_LLM_PROVIDER": "mock",
                    "HINDSIGHT_API_LLM_1_PROVIDER": "mock",
                    "HINDSIGHT_API_LLM_STRATEGY": '{"mode": "failover"}',
                    "HINDSIGHT_API_EMBEDDINGS_PROVIDER": "openai",
                    "HINDSIGHT_API_EMBEDDINGS_OPENAI_API_KEY": "k",
                    "HINDSIGHT_API_RERANKER_PROVIDER": "rrf",
                    "HINDSIGHT_API_DATABASE_URL": "postgresql://x@127.0.0.1:1/x",
                }
            },
            "ok",
        ),
    ]


_OPERATION_LLMS = {
    "retain": "_retain_llm_config",
    "reflect": "_reflect_llm_config",
    "consolidation": "_consolidation_llm_config",
    "mental_model_refresh": "_mental_model_refresh_llm_config",
    "vision": "_vlm_config",
}


@contextlib.contextmanager
def _engine(env):
    """The MemoryEngine built under exactly env; no connection is made: it is constructed, not initialized."""
    cfg_mod = _hs("config")
    saved_env, saved_cache = dict(os.environ), cfg_mod._config_cache
    os.environ.clear()
    os.environ.update(env, LITELLM_OFFLINE_MODE="true")
    try:
        cfg_mod._config_cache = cfg_mod.HindsightConfig.from_env()
        with contextlib.redirect_stdout(sys.stderr):
            engine = _hs("engine.memory_engine").MemoryEngine()
        yield engine
    finally:
        cfg_mod._config_cache = saved_cache
        os.environ.clear()
        os.environ.update(saved_env)


@fn("config.operation_llms")
def _operation_llms(a):
    """The LLM settings MemoryEngine builds for each operation under exactly {"env": {...}} (D-5).

    {op: {provider, model, base_url, api_key, reasoning_effort, extra_body, cache_affinity, the call defaults, supports_vision}}.
    """
    keys = ("provider", "model", "base_url", "api_key", "reasoning_effort", "extra_body", "cache_affinity", "timeout", "max_retries",
            "initial_backoff", "max_backoff")
    with _engine(_arg(a, "env", dict)) as engine:
        llms = {op: getattr(engine, attr) for op, attr in _OPERATION_LLMS.items()}
        return {op: {k: to_json(getattr(m, k)) for k in keys} | {"supports_vision": m.supports_vision()} for op, m in llms.items()}


@fn("config.operation_chains")
def _operation_chains(a):
    """The models of each operation ("default" included) under exactly {"env": {...}}, primary first:
    {op: {"strategy": ... or null, "members": [settings, ...]}}, and "own_refresh": whether the
    mental model refresh has an LLM of its own. "vertexai" is the project, region and key file account of
    a vertexai model."""
    keys = ("provider", "model", "base_url", "api_key", "reasoning_effort", "extra_body", "default_headers", "cache_affinity",
            "groq_service_tier", "openai_service_tier", "bedrock_service_tier", "gemini_service_tier", "ollama_num_ctx", "timeout", "max_retries",
            "initial_backoff", "max_backoff")
    multi = _hs("engine.multi_llm").MultiLLMProvider

    def settings(m):
        out = {k: to_json(getattr(m, k)) for k in keys}
        if m.provider == "fireworks":
            out["base_url"] = m._provider_impl.base_url
        if m.provider == "vertexai":
            api = m._provider_impl._client._api_client
            out["vertexai"] = [api.project, api.location, api._credentials.service_account_email]
        return out

    with _engine(_arg(a, "env", dict)) as engine:
        out = {}
        for op, attr in {"default": "_llm_config", **_OPERATION_LLMS}.items():
            c = getattr(engine, attr)
            chain = isinstance(c, multi)
            out[op] = {
                "strategy": to_json(c.strategy) if chain else None,
                "members": [settings(m) for m in (c.members if chain else [c])],
            }
        return {"ops": out, "own_refresh": engine._mental_model_refresh_llm_config is not engine._reflect_llm_config}
