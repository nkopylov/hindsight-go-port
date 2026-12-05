"""tags.* oracle functions (internal/tags, plan P1.13, P1.28) and store.time_clause (internal/store/pg, P1.13)."""

from oracle_fns import _arg, _datetime, _hs, fn

_ADAPTER = {}


def _tags():
    return _hs("engine.search.tags")


def _groups(v):
    """list[TagGroup] validated the way a request body field is (python mode, lax)."""
    if v is None:
        return None
    if "groups" not in _ADAPTER:
        from pydantic import TypeAdapter

        _ADAPTER["groups"] = TypeAdapter(list[_tags().TagGroup])
    return _ADAPTER["groups"].validate_python(v)


def _clause(c):
    return {"sql": c.sql, "params": c.params, "next": c.next_param_offset}


@fn("tags.where_simple")
def _where_simple(a):
    return _tags().build_tags_where_clause_simple(
        _arg(a, "tags", list, None),
        _arg(a, "param_num", int),
        _arg(a, "table_alias", str, ""),
        _arg(a, "match", str, "any"),
    )


@fn("tags.where")
def _where(a):
    return _clause(
        _tags().build_tags_where_clause(
            _arg(a, "tags", list, None),
            _arg(a, "param_offset", int, 1),
            _arg(a, "table_alias", str, ""),
            _arg(a, "match", str, "any"),
            _arg(a, "value_expr", str, None),
        )
    )


@fn("tags.parse_groups")
def _parse_groups(a):
    return [g.model_dump(by_alias=True) for g in _groups(_arg(a, "groups"))]


@fn("tags.groups_where")
def _groups_where(a):
    return _clause(
        _tags().build_tag_groups_where_clause(
            _groups(_arg(a, "groups", list, None)),
            _arg(a, "param_offset", int),
            _arg(a, "table_alias", str, ""),
        )
    )


@fn("tags.filter_clause")
def _filter_clause(a):
    return _clause(
        _tags().build_tag_filter_clause(
            _arg(a, "tags", list, None),
            _arg(a, "match", str),
            _groups(_arg(a, "groups", list, None)),
            _arg(a, "param_offset", int),
        )
    )


@fn("tags.filter_active")
def _filter_active(a):
    return _tags().tag_filter_active(
        _arg(a, "tags", list, None), _arg(a, "match", str), _groups(_arg(a, "groups", list, None))
    )


@fn("tags.index_only")
def _index_only(a):
    return _tags().tag_clause_is_index_only(_arg(a, "tags", list, None), _arg(a, "match", str))


@fn("store.time_clause")
def _time_clause(a):
    """build_time_clause; start/end are ISO strings for datetime.fromisoformat, params come back as isoformat()."""
    tf = _hs("engine.time_filter")
    allowed = {"memory": tf.MEMORY_TIME_FIELDS, "document": tf.DOCUMENT_TIME_FIELDS}[_arg(a, "surface", str)]
    start, end = _arg(a, "start_date", str, None), _arg(a, "end_date", str, None)
    c = tf.build_time_clause(
        time_field=_arg(a, "time_field", str, None),
        start_date=None if start is None else _datetime(start),
        end_date=None if end is None else _datetime(end),
        allowed=allowed,
        default_field=_arg(a, "default_field", str),
        param_offset=_arg(a, "param_offset", int, 1),
    )
    return {
        "conditions": c.conditions,
        "params": [p.isoformat() for p in c.params],
        "next": c.next_param_offset,
        "order_by": c.order_by,
    }


def seeds():
    out = []
    for match in ("any", "all", "any_strict", "all_strict", "exact"):
        for tags in (None, [], ["a", "b"]):
            for alias in ("", "mu."):
                out.append(("tags.where_simple", {"tags": tags, "param_num": 3, "table_alias": alias, "match": match}, "ok"))
                out.append(("tags.where", {"tags": tags, "param_offset": 2, "table_alias": alias, "match": match}, "ok"))
        out.append(("tags.where", {"tags": ["a"], "match": match, "value_expr": "s.tags"}, "ok"))
        out.append(("tags.index_only", {"tags": ["a"], "match": match}, "ok"))
        out.append(("tags.filter_active", {"tags": [], "match": match, "groups": None}, "ok"))
    out.append(("tags.where_simple", {"tags": ["a"]}, "OracleArgError"))
    out.append(("tags.where", {"tags": ["a"], "match": "bogus"}, "ValueError"))
    tree = [
        {"tags": ["x"]},
        {"and": [{"tags": ["a", "b"], "match": "all"}, {"not": {"tags": [], "match": "exact"}}]},
        {"or": [{"tags": ["c"], "match": "any"}, {"filter": {"tags": ["d"], "match": "exact"}}]},
    ]
    out.append(("tags.parse_groups", {"groups": tree}, "ok"))
    out.append(("tags.parse_groups", {"groups": [{"tags": "x"}]}, "ValidationError"))
    out.append(("tags.groups_where", {"groups": tree, "param_offset": 4, "table_alias": "mu."}, "ok"))
    out.append(("tags.groups_where", {"groups": [], "param_offset": 4}, "ok"))
    out.append(("tags.filter_clause", {"tags": ["t"], "match": "any_strict", "groups": tree, "param_offset": 2}, "ok"))
    for field in (None, "created_at", "occurred_end"):
        out.append(("store.time_clause", {"surface": "memory", "time_field": field, "start_date": "2026-01-02T03:04:05+00:00",
                                          "end_date": "2026-02-01", "default_field": "created_at", "param_offset": 5}, "TypeError"))
        out.append(("store.time_clause", {"surface": "memory", "time_field": field, "start_date": "2026-01-02T03:04:05",
                                          "end_date": None, "default_field": "created_at", "param_offset": 5}, "ok"))
    out.append(("store.time_clause", {"surface": "memory", "default_field": "created_at"}, "ok"))
    out.append(("store.time_clause", {"surface": "document", "time_field": "mentioned_at", "default_field": "created_at"}, "ValueError"))
    out.append(("store.time_clause", {"surface": "document", "start_date": "2026-01-02", "end_date": "2026-01-02",
                                      "default_field": "created_at"}, "ValueError"))
    return out
