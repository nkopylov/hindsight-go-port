"""directives.* oracle functions (internal/directives, plan P5.16).

MemoryEngine.list_directives against a real database: one engine shell on args.database_url per
call (no migrations, no models, no worker), every case of the call on it. Loaded only by
directives_server.py, which needs a database.
"""

import asyncio

from ns_cascade import _engine
from ns_tags import _groups
from oracle_fns import _arg, _hs, fn


@fn("directives.list")
def _list(a):
    """cases: [{bank_id, tags, tags_match, tag_groups, active_only, limit, offset, isolation_mode}].

    Each case answers {"ids": [...], "total": n} or {"error": [class, str(e)]}.
    """
    url = _arg(a, "database_url", str)
    cases = _arg(a, "cases", list)
    ctx = _hs("models").RequestContext(internal=True)

    async def main():
        me = await _engine(url)
        out = []
        try:
            for c in cases:
                try:
                    page = await me.list_directives(
                        bank_id=c["bank_id"],
                        tags=c.get("tags"),
                        tags_match=c.get("tags_match", "any"),
                        tag_groups=_groups(c.get("tag_groups")),
                        active_only=c.get("active_only", True),
                        limit=c.get("limit", 100),
                        offset=c.get("offset", 0),
                        request_context=ctx,
                        isolation_mode=c.get("isolation_mode", False),
                    )
                    out.append({"ids": [d["id"] for d in page.items], "total": page.total})
                except Exception as e:  # noqa: BLE001
                    out.append({"error": [type(e).__name__, str(e)]})
        finally:
            await me._backend.shutdown()
        return out

    return asyncio.run(main())
