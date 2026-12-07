"""tags.* oracle functions (internal/tags, plan P1.13, P1.28, P3.3) and store.time_clause (internal/store/pg, P1.13)."""

from types import SimpleNamespace

from oracle_fns import OracleArgError, _arg, _datetime, _hs, fn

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


def _group(v):
    if "group" not in _ADAPTER:
        from pydantic import TypeAdapter

        _ADAPTER["group"] = TypeAdapter(_tags().TagGroup)
    return _ADAPTER["group"].validate_python(v)


def _results(a):
    """Result rows from a list of tag lists (null = no tags); a row's index comes back to name it."""
    rows = _arg(a, "results", list)
    if not all(r is None or (isinstance(r, list) and all(isinstance(t, str) for t in r)) for r in rows):
        raise OracleArgError("results must hold lists of strings or null")
    return [SimpleNamespace(tags=r, i=i) for i, r in enumerate(rows)]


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


def _resolution():
    return _hs("engine.search.tag_resolution")


def _trigram():
    return _hs("engine.trigram")


@fn("tags.trigram_set")
def _trigram_set(a):
    return sorted(_trigram().trigram_set(_arg(a, "text", str)))


@fn("tags.trigram_similarity")
def _trigram_similarity(a):
    return _trigram().trigram_similarity(_arg(a, "a", str), _arg(a, "b", str))


@fn("tags.expand_token")
def _expand_token(a):
    return _resolution().expand_token(_arg(a, "token", str), _arg(a, "vocabulary", list))


@fn("tags.needs_resolution")
def _needs_resolution(a):
    return _resolution().needs_resolution(_groups(_arg(a, "groups", list, None)))


@fn("tags.resolve_groups")
def _resolve_groups(a):
    groups = _resolution().resolve_tag_groups(_groups(_arg(a, "groups", list)), _arg(a, "vocabulary", list))
    return [g.model_dump(by_alias=True) for g in groups]


@fn("tags.filter_results_by_tags")
def _filter_results_by_tags(a):
    rows = _tags().filter_results_by_tags(_results(a), _arg(a, "tags", list, None), _arg(a, "match", str, "any"))
    return [r.i for r in rows]


@fn("tags.filter_results_by_tag_groups")
def _filter_results_by_tag_groups(a):
    rows = _tags().filter_results_by_tag_groups(_results(a), _groups(_arg(a, "groups", list, None)))
    return [r.i for r in rows]


@fn("tags.match_group")
def _match_group(a):
    return _tags()._match_group(_arg(a, "tags", list, None), _group(_arg(a, "group", dict)))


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
    vocab = ["typescript", "TypeScript", "mongo", "mongoose", "user:alice", "user:alicia", "name:ts", "ß"]
    out.append(("tags.trigram_set", {"text": "Wren 🐦 it's_x İ"}, "ok"))
    out.append(("tags.trigram_similarity", {"a": "typescropt", "b": "typescript"}, "ok"))
    out.append(("tags.expand_token", {"token": " TYPESCRIPT ", "vocabulary": vocab}, "ok"))
    out.append(("tags.expand_token", {"token": "user:alise", "vocabulary": vocab}, "ok"))
    out.append(("tags.needs_resolution", {"groups": [{"not": {"tags": ["a"], "resolve": "fuzzy"}}]}, "ok"))
    fuzzy = [{"tags": ["typescropt", "mongp"], "match": m, "resolve": "fuzzy"} for m in ("any", "all", "all_strict", "exact")]
    out.append(("tags.resolve_groups", {"groups": fuzzy, "vocabulary": vocab}, "ok"))
    wide = [f"typescript{i}" for i in range(6)]
    out.append(("tags.resolve_groups", {"groups": [{"tags": ["typescript", "typescriptx"], "match": "exact", "resolve": "fuzzy"}],
                                        "vocabulary": wide}, "TagResolutionError"))
    rows = [["a"], ["a", "b"], ["b", "a", "a"], ["c"], [], None]
    for match in ("any", "all", "any_strict", "all_strict", "exact"):
        for tags in (None, [], ["a", "b"]):
            out.append(("tags.filter_results_by_tags", {"results": rows, "tags": tags, "match": match}, "ok"))
    out.append(("tags.filter_results_by_tags", {"results": rows, "tags": ["a"], "match": "bogus"}, "ValueError"))
    out.append(("tags.filter_results_by_tags", {"results": [], "tags": ["a"], "match": "bogus"}, "ValueError"))
    out.append(("tags.filter_results_by_tags", {"results": rows, "tags": [], "match": "bogus"}, "ok"))
    out.append(("tags.filter_results_by_tags", {"results": [1], "tags": ["a"]}, "OracleArgError"))
    out.append(("tags.filter_results_by_tag_groups", {"results": rows, "groups": tree}, "ok"))
    out.append(("tags.filter_results_by_tag_groups", {"results": rows, "groups": None}, "ok"))
    out.append(("tags.filter_results_by_tag_groups", {"results": rows, "groups": [{"and": []}, {"not": {"or": []}}]}, "ok"))
    for g in tree + [{"tags": [], "match": "exact"}, {"or": []}]:
        for tags in (None, [], ["a", "b"], ["d"]):
            out.append(("tags.match_group", {"tags": tags, "group": g}, "ok"))
    out.append(("tags.match_group", {"tags": ["a"], "group": {"tags": "x"}}, "ValidationError"))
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
