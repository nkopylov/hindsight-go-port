"""graphview.* oracle functions (internal/graphview, plan P1.27)."""

import datetime as _dt
import uuid

from oracle_fns import _arg, _float, _hs, fn

_ROW_IDS = {"unit_id", "entity_id", "from_unit_id", "to_unit_id"}
_DATES = ("event_date", "occurred_start", "occurred_end", "mentioned_at", "created_at")


def _uuid(v):
    return uuid.UUID(v) if isinstance(v, str) else v


def _unit(u):
    """A graph_units row as asyncpg returns it: uuid ids, aware datetimes."""
    out = dict(u)
    out["id"] = _uuid(u["id"])
    if u.get("source_memory_ids") is not None:
        out["source_memory_ids"] = [_uuid(s) for s in u["source_memory_ids"]]
    for k in _DATES:
        if out.get(k) is not None:
            out[k] = _dt.datetime.fromisoformat(out[k])
    return out


def _row(r):
    out = {k: (_uuid(v) if k in _ROW_IDS else v) for k, v in r.items()}
    if "weight" in out:
        out["weight"] = _float(out["weight"])
    return out


@fn("graphview.assemble")
def _assemble(a):
    """memory_engine._assemble_graph_data over rows shaped like the store's, with an optional
    GRAPH_MAX_EDGES override (patched for the call; each oracle process runs one call at a time)."""
    base = _hs("engine.memories.base")
    me = _hs("engine.memory_engine")
    saved = base.GRAPH_MAX_EDGES
    max_edges = _arg(a, "max_edges", int, None)
    if max_edges is not None:
        base.GRAPH_MAX_EDGES = max_edges
    try:
        return me._assemble_graph_data(
            [_unit(u) for u in _arg(a, "units", list)],
            [_row(r) for r in _arg(a, "links", list)],
            [_row(r) for r in _arg(a, "unit_entities", list)],
            _arg(a, "total", int),
            _arg(a, "limit", int),
        )
    finally:
        base.GRAPH_MAX_EDGES = saved


def seeds():
    a = "11111111-1111-4111-8111-111111111111"
    b = "22222222-2222-4222-8222-222222222222"
    o = "33333333-3333-4333-8333-333333333333"
    unit = {"id": a, "text": "Alice works at Google on the AI team", "event_date": "2024-01-15T10:30:00+00:00",
            "context": None, "occurred_start": None, "occurred_end": None, "mentioned_at": "2024-01-15T10:30:00.5+00:00",
            "document_id": "d1", "chunk_id": "", "fact_type": "world", "tags": None, "created_at": "2024-01-15T10:30:00+00:00",
            "proof_count": 0, "source_memory_ids": None}
    obs = dict(unit, id=o, text="short", fact_type="observation", source_memory_ids=[a, b], event_date=None, tags=["t"])
    link = {"from_unit_id": a, "to_unit_id": b, "link_type": "temporal", "weight": 0.5, "entity_name": None}
    ents = [{"unit_id": a, "entity_id": b, "canonical_name": "Alice"}, {"unit_id": b, "entity_id": a, "canonical_name": "Google"}]
    return [
        ("graphview.assemble", {"units": [], "links": [], "unit_entities": [], "total": 0, "limit": 1000}, "ok"),
        ("graphview.assemble", {"units": [unit, obs], "links": [link], "unit_entities": ents, "total": 2, "limit": 1000}, "ok"),
        ("graphview.assemble", {"units": [unit, obs], "links": [link], "unit_entities": ents, "total": 9, "limit": 2, "max_edges": 1}, "ok"),
    ]
