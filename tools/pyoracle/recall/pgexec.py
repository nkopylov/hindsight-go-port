"""recall.param_oids (plan phase 3 P3.6).

recall.param_oids {"dsn", "sqls": [str]} -> for each statement, the OIDs of its parameter types as asyncpg sees them:
(await conn.prepare(sql)).get_parameters() on a connection opened like the reference pool's
(statement_cache_size=0). An empty "sqls" answers [] without connecting.
"""

from oracle_fns import OracleArgError, _arg, fn

from .arms import _loop


async def _param_oids(dsn, sqls):
    import asyncpg

    conn = await asyncpg.connect(dsn, statement_cache_size=0)
    try:
        out = []
        for sql in sqls:
            ps = await conn.prepare(sql)
            out.append([t.oid for t in ps.get_parameters()])
        return out
    finally:
        await conn.close()


@fn("recall.param_oids")
def _param_oids_fn(a):
    sqls = _arg(a, "sqls", list)
    if not all(isinstance(s, str) for s in sqls):
        raise OracleArgError("sqls must be a list of str")
    if not sqls:
        return []
    return _loop().run_until_complete(_param_oids(_arg(a, "dsn", str), sqls))


def seeds():
    return [
        ("recall.param_oids", {"dsn": None, "sqls": []}, "ok"),
        ("recall.param_oids", {"sqls": [1]}, "OracleArgError"),
    ]
