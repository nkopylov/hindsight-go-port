"""obstree.* oracle functions (internal/observationtree, plan P4.24)."""

import datetime as _dt
from zoneinfo import ZoneInfo

from oracle_fns import _arg, _hs, fn

_DATES = ("occurred_start", "occurred_end", "mentioned_at", "updated_at")


def _date(v):
    return _dt.datetime.fromisoformat(v) if v is not None else None


def observation(o):
    tree = _hs("engine.observation_tree")
    return tree.TreeObservation(
        id=o["id"],
        text=o["text"],
        proof_count=o["proof_count"],
        entities=list(o["entities"]),
        tags=list(o.get("tags") or []),
        **{k: _date(o.get(k)) for k in _DATES},
    )


def zone(name):
    return ZoneInfo(name) if name else _dt.UTC


def build_json(a):
    """GET /observations/tree's body for these observations: build_observation_tree, then the
    response model's encoding."""
    tree = _hs("engine.observation_tree")
    http = _hs("api.http")
    built = tree.build_observation_tree(
        [observation(o) for o in _arg(a, "observations", list)],
        _arg(a, "bank_title", str, "Memories"),
        zone(_arg(a, "tz", str, None)),
    )
    return http._observation_tree_json(built)


@fn("obstree.build")
def _build(a):
    return build_json(a)


@fn("obstree.useful")
def _useful(a):
    return [_hs("engine.observation_tree")._useful(s) for s in _arg(a, "names", list)]


@fn("obstree.slug")
def _slug(a):
    return [_hs("engine.observation_tree")._slug(s) for s in _arg(a, "texts", list)]

