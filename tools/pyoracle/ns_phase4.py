"""Phase-4 pure functions for gate G4.2 (plan P4.1): webhooks.*, cron.*, batch.*, consolidation.*.

Registered here so the Go ports (P4.x) have one oracle to differential-test against. Functions P4.4 and
P4.7 already serve (worker.*, queue.*, llm.reask_messages, config.cron_valid) are not repeated.
Times cross as ISO strings; a datetime result comes back through to_json.
"""

import datetime as dt
import types
import zoneinfo

from oracle_fns import OracleArgError, _arg, _hs, fn


def _cons():
    return _hs("engine.consolidation.consolidator")


def _opt_dt(v):
    if v is None:
        return None
    if not isinstance(v, str):
        raise OracleArgError(f"bad datetime {v!r}")
    return dt.datetime.fromisoformat(v)


def _row(d, keys):
    return types.SimpleNamespace(**{k: d.get(k) for k in keys})


# ---- webhooks ------------------------------------------------------------------------------


def _allowlist(a):
    return _hs("webhooks.url_guard").parse_allowlist(_arg(a, "allowlist", list, []))


@fn("webhooks.parse_allowlist")
def _parse_allowlist(a):
    al = _allowlist(a)
    return {"hostnames": sorted(al.hostnames), "networks": [str(n) for n in al.networks]}


@fn("webhooks.validate_url_syntax")
def _validate_url_syntax(a):
    _hs("webhooks.url_guard").validate_url_syntax(_arg(a, "url", str), _allowlist(a))
    return None


@fn("webhooks.ip_is_blocked")
def _ip_is_blocked(a):
    import ipaddress

    return _hs("webhooks.url_guard")._ip_is_blocked(ipaddress.ip_address(_arg(a, "ip", str)))


@fn("webhooks.sign_payload")
def _sign_payload(a):
    mgr = _hs("webhooks.manager").WebhookManager
    body = _arg(a, "payload", str).encode()
    if "timestamp" in a:
        return mgr._sign_payload_v2(None, _arg(a, "secret", str), body, _arg(a, "timestamp", int))
    return mgr._sign_payload(None, _arg(a, "secret", str), body)


# ---- cron ----------------------------------------------------------------------------------


@fn("cron.get_prev")
def _cron_get_prev(a):
    from croniter import croniter

    return croniter(_arg(a, "expr", str), _opt_dt(_arg(a, "base", str))).get_prev(dt.datetime)


def _fired_since(cron, now, last):
    from croniter import croniter

    if not cron:
        return False
    try:
        prev_fire = croniter(cron, now).get_prev(dt.datetime)
    except (ValueError, KeyError):
        return False
    return last is None or prev_fire > last


@fn("cron.fired_since")
def _cron_fired_since(a):
    """The scheduled-refresh due test (maintenance loop): a nested closure there, so restated over croniter."""
    return _fired_since(_arg(a, "expr", str, "") or None, _opt_dt(_arg(a, "now", str)), _opt_dt(a.get("last")))


@fn("cron.get_prev_iso")
def _cron_get_prev_iso(a):
    from croniter import croniter

    return croniter(_arg(a, "expr", str), _opt_dt(_arg(a, "base", str))).get_prev(dt.datetime).isoformat()


def _cron_subset():
    import importlib.util
    import pathlib

    path = pathlib.Path(__file__).resolve().parents[1] / "oracle" / "cron_subset.py"
    spec = importlib.util.spec_from_file_location("cron_subset", path)
    mod = importlib.util.module_from_spec(spec)
    spec.loader.exec_module(mod)
    return mod


_CRON_SUBSET = None


@fn("cron.in_subset")
def _cron_in_subset(a):
    global _CRON_SUBSET
    if _CRON_SUBSET is None:
        _CRON_SUBSET = _cron_subset()
    return _CRON_SUBSET.in_subset(_arg(a, "expr", str))


@fn("cron.full_due")
def _cron_full_due(a):
    """One mental_models_with_cron row of the scheduled refresh: {"due", "full"}, restated like fired_since."""
    now = _opt_dt(_arg(a, "now", str))
    last_full = _opt_dt(a.get("last_full_refreshed_at"))
    last = _opt_dt(a.get("last_refreshed_at"))
    full = _fired_since(a.get("full_refresh_cron"), now, last_full) and (
        last_full is None or last is None or last > last_full
    )
    return {"due": full or _fired_since(a.get("refresh_cron"), now, last), "full": full}


# ---- batch ---------------------------------------------------------------------------------


@fn("batch.max_fold_peers_for_retry")
def _max_fold_peers(a):
    fold = _hs("engine.retain.fold")
    if "base" in a:
        return fold.max_fold_peers_for_retry(_arg(a, "retry_count", int), _arg(a, "base", int))
    return fold.max_fold_peers_for_retry(_arg(a, "retry_count", int))


@fn("batch.summarise_child_errors")
def _summarise_child_errors(a):
    return _hs("worker.poller")._summarise_child_error_messages(_arg(a, "siblings", list))


# ---- consolidation -------------------------------------------------------------------------


@fn("consolidation.batch_key")
def _batch_key(a):
    return _cons()._consolidation_batch_key(_arg(a, "memory", dict))


@fn("consolidation.resolve_obs_tags_list")
def _resolve_obs_tags_list(a):
    return _cons()._resolve_obs_tags_list(_arg(a, "memory", dict))


@fn("consolidation.expand_scope_globs")
def _expand_scope_globs(a):
    return _cons()._expand_scope_globs(_arg(a, "scopes", list), _arg(a, "tags", list))


@fn("consolidation.resolve_write_scopes")
def _resolve_write_scopes(a):
    return [sorted(s) for s in _cons()._resolve_write_scopes(_arg(a, "memory", dict))]


@fn("consolidation.scope_sort_key")
def _scope_sort_key(a):
    return _cons()._scope_sort_key(frozenset(_arg(a, "scope", list)))


@fn("consolidation.fair_group_slice")
def _fair_group_slice(a):
    mems = [_row(m, ("unit_id", "tags", "observation_scopes")) for m in _arg(a, "memories", list)]
    return [m.unit_id for m in _cons()._fair_group_slice(mems, _arg(a, "limit", int), _arg(a, "quota", int))]


@fn("consolidation.parse_strategies")
def _parse_strategies(a):
    return _cons()._parse_consolidation_strategies(a.get("raw"))


def _bank_config(a):
    c = _arg(a, "config", dict, {})
    return types.SimpleNamespace(
        consolidation_strategies=c.get("consolidation_strategies"),
        observation_scope_limits=c.get("observation_scope_limits"),
        max_observations_per_scope=c.get("max_observations_per_scope", -1),
    )


@fn("consolidation.strategy_for_scope")
def _strategy_for_scope(a):
    return _cons()._strategy_for_scope(_bank_config(a), _arg(a, "fact_tags", list))


@fn("consolidation.effective_scope_limit")
def _effective_scope_limit(a):
    return _cons()._effective_scope_limit(_bank_config(a), _arg(a, "fact_tags", list))


@fn("consolidation.norm_obs_text")
def _norm_obs_text(a):
    return _cons()._norm_obs_text(_arg(a, "text", str))


@fn("consolidation.stated_at")
def _stated_at(a):
    return _cons()._stated_at(a.get("mentioned_at"))


@fn("consolidation.fact_sentence")
def _fact_sentence(a):
    return _hs("engine.consolidation.triage").fact_sentence(_arg(a, "fact", dict))


@fn("consolidation.with_earlier_states")
def _with_earlier_states(a):
    return _cons()._with_earlier_states(_arg(a, "text", str), _arg(a, "notes", list))


@fn("consolidation.with_real_ids")
def _with_real_ids(a):
    resp = _cons()._FactBatchResponse.model_validate(_arg(a, "response", dict))
    return resp.with_real_ids(_arg(a, "real_id", dict))


@fn("consolidation.to_actions")
def _to_actions(a):
    resp = _cons()._FactBatchResponse.model_validate(_arg(a, "response", dict))
    after = {tuple(p) for p in _arg(a, "stated_after", list, [])}
    return resp.to_actions(
        _arg(a, "pool_text", dict),
        _arg(a, "earlier_states", dict),
        lambda f, o: (f, o) in after,
        earlier_state_notes=_arg(a, "earlier_state_notes", bool, True),
    )


_TIME_KEYS = ("event_date", "occurred_start", "occurred_end", "mentioned_at")


@fn("consolidation.aggregate_source_fields")
def _aggregate_source_fields(a):
    sources = [{**m, **{k: _opt_dt(m.get(k)) for k in _TIME_KEYS}} for m in _arg(a, "sources", list)]
    return _cons()._aggregate_source_fields(sources, a.get("tags"))


@fn("consolidation.preview_strategies")
def _preview_strategies(a):
    scopes = [(list(t), int(n)) for t, n in _arg(a, "scopes", list)]
    return _cons().preview_consolidation_strategies(
        _arg(a, "raw", list), scopes, sample_limit=_arg(a, "sample_limit", int), complete=_arg(a, "complete", bool)
    )


@fn("consolidation.validate_answer")
def _validate_answer(a):
    """The batch answer check of the one-re-ask call: the validated answer, or the error lines the re-ask sends."""
    import pydantic

    model = _cons()._build_fact_response_model(_arg(a, "fact_ids", list))
    try:
        return {"answer": model.model_validate(_arg(a, "answer")).model_dump(mode="json")}
    except pydantic.ValidationError as exc:
        lines = [f"- {'.'.join(map(str, e['loc'])) or '(top level)'}: {e['msg']}" for e in exc.errors()[:10]]
        return {"errors": "\n".join(lines)}


def _fact(d):
    return types.SimpleNamespace(
        id=d.get("id"),
        text=d.get("text", ""),
        source_fact_ids=d.get("source_fact_ids"),
        **{k: _opt_dt(d.get(k)) for k in ("occurred_start", "occurred_end", "mentioned_at")},
    )


@fn("consolidation.build_observations_for_llm")
def _build_observations_for_llm(a):
    tz = zoneinfo.ZoneInfo(_arg(a, "tz", str)) if a.get("tz") else dt.UTC
    return _cons()._build_observations_for_llm(
        [_fact(o) for o in _arg(a, "observations", list)],
        {k: _fact(v) for k, v in _arg(a, "source_facts", dict, {}).items()},
        tz,
    )


def seeds():
    t0 = "2026-03-05T09:00:00+00:00"
    mem = {"tags": ["builtin-memory:user", "session:s1", "seed:a"]}
    resp = {
        "facts": [
            {"fact_id": "F1", "about": "Ana", "kind": "durable", "existing": [
                {"observation_id": "O1", "effect": "changes", "text": "Ana lives in Porto."}], "adds": "no", "new": []},
            {"fact_id": "F2", "about": "Ana", "kind": "durable", "existing": [
                {"observation_id": "O1", "effect": "changes", "text": "older"}], "adds": "yes", "new": ["Ana cycles."]},
            {"fact_id": "F3", "about": "lunch", "kind": "momentary", "existing": [], "adds": "yes", "new": ["x"]},
        ],
        "deletes": [],
    }
    return [
        ("webhooks.parse_allowlist", {"allowlist": [" 127.0.0.1 ", "Hooks.Internal", "10.0.0.0/8", ""]}, "ok"),
        ("webhooks.validate_url_syntax", {"url": "http://10.20.30.40/hook"}, "WebhookURLError"),
        ("webhooks.validate_url_syntax", {"url": "http://2130706433/x"}, "WebhookURLError"),
        ("webhooks.validate_url_syntax", {"url": "http://127.0.0.1:9/x", "allowlist": ["127.0.0.1"]}, "ok"),
        ("webhooks.validate_url_syntax", {"url": "ftp://example.com/x"}, "WebhookURLError"),
        ("webhooks.validate_url_syntax", {"url": "https://example.com/x"}, "ok"),
        ("webhooks.ip_is_blocked", {"ip": "::ffff:127.0.0.1"}, "ok"),
        ("webhooks.ip_is_blocked", {"ip": "169.254.169.254"}, "ok"),
        ("webhooks.sign_payload", {"secret": "s3cret", "payload": '{"event":"retain.completed"}'}, "ok"),
        ("webhooks.sign_payload", {"secret": "s3cret", "payload": "{}", "timestamp": 1772701200}, "ok"),
        ("cron.get_prev", {"expr": "30 23 * * *", "base": t0}, "ok"),
        ("cron.get_prev", {"expr": "61 * * * *", "base": t0}, "CroniterBadCronError"),
        ("cron.get_prev_iso", {"expr": "0 0 * * 5#5", "base": t0}, "ok"),
        ("cron.get_prev_iso", {"expr": "0 0 31 2 *", "base": t0}, "CroniterBadDateError"),
        ("cron.in_subset", {"expr": "R * * * *"}, "ok"),
        ("cron.in_subset", {"expr": "@Daily"}, "ok"),
        ("cron.fired_since", {"expr": "0 * * * *", "now": t0, "last": "2026-03-05T08:30:00+00:00"}, "ok"),
        ("cron.fired_since", {"expr": "61 * * * *", "now": t0}, "ok"),
        ("cron.full_due", {"full_refresh_cron": "0 * * * *", "refresh_cron": "*/5 * * * *", "now": t0,
                           "last_full_refreshed_at": "2026-03-05T07:00:00+00:00",
                           "last_refreshed_at": "2026-03-05T08:58:00+00:00"}, "ok"),
        ("cron.full_due", {"full_refresh_cron": "0 * * * *", "refresh_cron": "0 0 * * *", "now": t0,
                           "last_full_refreshed_at": "2026-03-05T07:00:00+00:00",
                           "last_refreshed_at": "2026-03-05T07:00:00+00:00"}, "ok"),
        ("cron.full_due", {"full_refresh_cron": "61 * * * *", "refresh_cron": None, "now": t0}, "ok"),
        ("batch.max_fold_peers_for_retry", {"retry_count": 0}, "ok"),
        ("batch.max_fold_peers_for_retry", {"retry_count": 3, "base": 16}, "ok"),
        ("batch.summarise_child_errors", {"siblings": [
            {"status": "failed", "error_message": " b "}, {"status": "failed", "error_message": "a"},
            {"status": "failed", "error_message": "b"}, {"status": "completed", "error_message": "a"}]}, "ok"),
        ("batch.summarise_child_errors", {"siblings": [{"status": "failed", "error_message": None}]}, "ok"),
        ("consolidation.batch_key", {"memory": mem}, "ok"),
        ("consolidation.batch_key", {"memory": {**mem, "observation_scopes": "per_tag"}}, "ok"),
        ("consolidation.resolve_obs_tags_list", {"memory": {**mem, "observation_scopes": "all_combinations"}}, "ok"),
        ("consolidation.resolve_obs_tags_list", {"memory": {**mem, "observation_scopes": '[["seed:*", "x"]]'}}, "ok"),
        ("consolidation.expand_scope_globs", {"scopes": [["session:*"], ["nomatch:*"], ["a", "b"]], "tags": mem["tags"]}, "ok"),
        ("consolidation.resolve_write_scopes", {"memory": {**mem, "observation_scopes": "shared"}}, "ok"),
        ("consolidation.scope_sort_key", {"scope": ["b", "a"]}, "ok"),
        ("consolidation.fair_group_slice", {"limit": 3, "quota": 1, "memories": [
            {"unit_id": "1", "tags": ["a"]}, {"unit_id": "2", "tags": ["a"]}, {"unit_id": "3", "tags": ["b"]}]}, "ok"),
        ("consolidation.parse_strategies", {"raw": [{"scopes": [{"tags": ["company:*"]}], "max_observations_per_scope": 3},
                                                    {"scopes": []}, "junk"]}, "ok"),
        ("consolidation.effective_scope_limit", {"config": {"max_observations_per_scope": 7, "consolidation_strategies": [
            {"scopes": [{"tags": ["company:*"]}], "max_observations_per_scope": 3}]}, "fact_tags": ["company:acme"]}, "ok"),
        ("consolidation.strategy_for_scope", {"config": {}, "fact_tags": ["x"]}, "ok"),
        ("consolidation.norm_obs_text", {"text": "  TLS\t is\n on "}, "ok"),
        ("consolidation.stated_at", {"mentioned_at": "2026-03-06T00:00:59.5+01:00"}, "ok"),
        ("consolidation.stated_at", {"mentioned_at": None}, "ok"),
        ("consolidation.fact_sentence", {"fact": {"text": "Ana moved. | When: 2026 | Where: Porto"}}, "ok"),
        ("consolidation.with_earlier_states", {"text": "Ana lives in Porto", "notes": ["(2026-01-02: Ana lived in Lyon.)"]}, "ok"),
        ("consolidation.with_real_ids", {"response": resp, "real_id": {"F1": "u-1", "O1": "o-1"}}, "ok"),
        ("consolidation.to_actions", {"response": resp, "pool_text": {"O1": "Ana lives in Lyon."},
                                      "earlier_states": {"F1": "2026-01-02: Ana lives in Porto.", "F2": "x", "F3": "y"},
                                      "stated_after": [["F2", "O1"]]}, "ok"),
        ("consolidation.to_actions", {"response": resp, "pool_text": {"O1": "Ana lives in Lyon."},
                                      "earlier_states": {"F1": "2026-01-02: Ana lives in Porto.", "F2": "x", "F3": "y"},
                                      "stated_after": [["F2", "O1"]], "earlier_state_notes": False}, "ok"),
        ("consolidation.aggregate_source_fields", {"sources": [
            {"tags": ["a"], "occurred_start": t0, "mentioned_at": t0},
            {"tags": ["b"], "occurred_end": "2026-03-07T00:00:00+00:00"}]}, "ok"),
        ("consolidation.preview_strategies", {"raw": [{"scopes": [{"tags": ["company:*"]}], "observations_mission": "m"}],
                                              "scopes": [[["company:acme"], 4], [["user:x"], 1]],
                                              "sample_limit": 5, "complete": True}, "ok"),
        ("consolidation.validate_answer", {"fact_ids": ["F1", "F2"], "answer": {
            "facts": [{"fact_id": "F1", "kind": "lasting", "adds": "yes", "new": ["Ana cycles.", "  "],
                       "existing": [{"observation_id": 1, "effect": "changes"}, {"effect": "repeats"},
                                    {"observation_id": "O1", "effect": "repeats", "text": "Ana\u0000 cycles."}]},
                      {"fact_id": 7}, "junk"],
            "deletes": []}}, "ok"),
        ("consolidation.validate_answer", {"fact_ids": ["F1"], "answer": [{"facts": []}, {"deletes": []}]}, "ok"),
        ("consolidation.validate_answer", {"fact_ids": ["F1"], "answer": {"facts": [], "deletes": [{"x": 1}]}}, "ok"),
        ("consolidation.build_observations_for_llm", {
            "observations": [{"id": "o1", "text": "Ana lives in Porto.", "source_fact_ids": ["f1", "f1", "f2"],
                              "mentioned_at": "2026-03-08T10:48:00.123+00:00"}],
            "source_facts": {"f1": {"text": "Ana moved to Porto.", "occurred_start": t0}},
            "tz": "Asia/Singapore"}, "ok"),
    ]
