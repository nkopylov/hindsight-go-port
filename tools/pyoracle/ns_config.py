"""config.* oracle functions (internal/config, internal/configresolver, plan P1.14, P1.15)."""

import dataclasses
import os

from oracle_fns import OracleArgError, _arg, _hs, fn, to_json


@fn("config.configurable_fields")
def _configurable_fields(a):
    return sorted(_hs("config").HindsightConfig.get_configurable_fields())


def _typed(v):
    return {"t": type(v).__name__, "v": to_json(sorted(v) if isinstance(v, frozenset) else v)}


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
    finally:
        os.environ.clear()
        os.environ.update(saved)
    fields = {f.name: _typed(getattr(cfg, f.name)) for f in dataclasses.fields(cfg)}
    return {
        "fields": fields,
        "configurable": sorted(cfg.get_configurable_fields()),
        "credential": sorted(cfg.get_credential_fields()),
    }


def seeds():
    return [
        ("config.configurable_fields", {}, "ok"),
        ("config.from_env", {"env": {}}, "ok"),
    ]
