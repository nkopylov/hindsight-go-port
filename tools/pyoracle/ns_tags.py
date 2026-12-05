"""tags.* oracle functions (internal/tags, plan P1.13, P1.28)."""

from oracle_fns import _arg, _hs, fn


@fn("tags.where_simple")
def _where_simple(a):
    return _hs("engine.search.tags").build_tags_where_clause_simple(
        _arg(a, "tags", list, None),
        _arg(a, "param_num", int),
        _arg(a, "table_alias", str, ""),
        _arg(a, "match", str, "any"),
    )


def seeds():
    out = []
    for match in ("any", "all", "any_strict", "all_strict", "exact"):
        for tags in (None, [], ["a", "b"]):
            for alias in ("", "mu."):
                out.append(("tags.where_simple", {"tags": tags, "param_num": 3, "table_alias": alias, "match": match}, "ok"))
    out.append(("tags.where_simple", {"tags": ["a"]}, "OracleArgError"))
    return out
