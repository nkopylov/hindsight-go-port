"""kbstore.* oracle functions (internal/knowledge/kbstore): PostgresKnowledgeStore on a real database.

One pool per schema, its connections set up for search as the server's are, and one event loop live as long as the process, so a call costs the store's own time.
Values travel under the Go struct field names of internal/knowledge/kb. Loaded only by
kbstore_server.py, which needs a database.
"""

import asyncio
import datetime as dt
import json
import time

from ns_tags import _groups
from oracle_fns import _arg, _hs, fn

_LOOP = asyncio.new_event_loop()
_STORES = {}


async def _store(url):
    settings = [*_hs("_vector_index").ann_search_tuning_settings("pgvector", kind="high_recall"), ("jit", "off")]

    async def init(conn):
        for name, value in settings:
            await conn.execute("SELECT set_config($1, $2, false)", name, value)

    backend = _hs("engine.db").create_database_backend("postgresql")
    await backend.initialize(url, min_size=1, max_size=2, statement_cache_size=0, init_callback=init)

    async def provider():
        return backend

    return _st().PostgresKnowledgeStore(provider)


def _st():
    return _hs("knowledge.store")


def _at(t):
    if t is None:
        return None
    s = t.astimezone(dt.timezone.utc).strftime("%Y-%m-%dT%H:%M:%S.%f")
    return s.rstrip("0").rstrip(".") + "Z"


_DOC = {
    "ID": "document_id",
    "Filename": "filename",
    "ContentType": "content_type",
    "MediaType": "media_type",
    "SizeBytes": "size_bytes",
    "StorageKey": "storage_key",
    "ContentHash": "content_hash",
    "Status": "status",
    "Error": "error",
    "PassageCount": "passage_count",
    "Tags": "tags",
    "SourceDocumentID": "source_document_id",
    "ContentTokens": "content_tokens",
}
_PASSAGE = {
    "Index": "index",
    "Modality": "modality",
    "Text": "text",
    "Page": "page",
    "StartMS": "start_ms",
    "EndMS": "end_ms",
    "MediaKey": "media_key",
    "ViewOf": "view_of",
}


def _doc(d):
    out = {k: getattr(d, v) for k, v in _DOC.items()}
    return {**out, "CreatedAt": _at(d.created_at), "UpdatedAt": _at(d.updated_at)}


def _passage(p):
    return {k: getattr(p, v) for k, v in _PASSAGE.items()}


def _passages(items):
    st = _st()
    return [
        st.KnowledgePassage(
            **{v: p[k] for k, v in _PASSAGE.items()},
            embedding=p["Embedding"],
            extra_vectors=[st.RoleVector(v["Role"], v["N"], v["Embedding"]) for v in p["ExtraVectors"] or []],
        )
        for p in items or []
    ]


def _hit(h):
    e = h.explain
    return {
        "Passage": _passage(h.passage),
        "Document": _doc(h.document),
        "Score": h.score,
        "Explain": {
            "FoundBy": e.found_by,
            "Similarity": e.similarity,
            "Roles": e.roles,
            "PassageScore": e.passage_score,
            "WithDocument": e.with_document,
            "Keyword": e.keyword,
        },
    }


async def _search(store, bank, q):
    st = _st()
    f = q["Filters"]
    trace = st.StoreSearchTrace() if q["Trace"] is not None else None
    found = await store.search(
        bank,
        q["Vector"],
        top_k=q["TopK"],
        filters=st.SearchFilters(
            tags=f["Tags"],
            tags_match=f["TagsMatch"],
            tag_groups=_groups(f["TagGroups"]),
            document_ids=f["DocumentIDs"],
            media_types=f["MediaTypes"],
        ),
        text_weight=q["TextWeight"],
        query_text=q["QueryText"],
        keyword_weight=q["KeywordWeight"],
        around=q["Around"],
        trace=trace,
    )
    out = {
        "Hits": [_hit(h) for h in found.hits],
        "Nearby": {f"{d}|{i}": _passage(p) for (d, i), p in found.nearby.items()},
    }
    if trace is not None:
        out["Trace"] = {
            "Candidates": trace.candidates,
            "KeywordWeight": trace.keyword_weight,
            "KeywordTerms": [{"Term": t, "IDF": idf} for t, idf in trace.keyword_terms.items()],
            "Arms": {
                arm: [{"DocumentID": h.document_id, "Index": h.index, "Score": h.score} for h in hits]
                for arm, hits in trace.arms.items()
            },
            "Scored": [_hit(h) for h in trace.scored],
        }
    return out


async def _op(store, o):
    st = _st()
    op, bank, ids = o["Op"], o["Bank"], o["IDs"] or []
    if op == "ready":
        return await store.ensure_ready(o["Limit"])
    if op == "created":
        return await store.bank_created(bank)
    if op == "deleted":
        return await store.bank_deleted(bank)
    if op == "put":
        docs = [st.KnowledgeDocument(**{v: d[k] for k, v in _DOC.items()}) for d in o["Docs"] or []]
        return await store.put_documents(bank, docs)
    if op == "statuses":
        return await store.set_statuses(
            bank,
            [st.StatusUpdate(u["DocumentID"], u["Status"], u["Error"], u["StorageKey"], u["DropFile"]) for u in o["Updates"] or []],
        )
    if op == "stage":
        items = [st.PassageStage(i["DocumentID"], _passages(i["Passages"]), i["StorageKey"], i["Staged"]) for i in o["Stages"] or []]
        return await store.stage_passages(bank, items)
    if op == "replace":
        items = [
            st.PassageReplacement(i["DocumentID"], _passages(i["Passages"]), i["StorageKey"], i["Staged"])
            for i in o["Replacements"] or []
        ]
        r = await store.replace_passages(bank, items)
        return {"StaleMediaKeys": r.stale_media_keys, "SkippedDocumentIDs": r.skipped_document_ids}
    if op == "delete":
        return [_doc(d) for d in await store.delete_documents(bank, ids)]
    if op == "delete_some":
        return await store.delete_some_documents(bank, o["Limit"])
    if op == "get":
        return {k: _doc(d) for k, d in (await store.get_documents(bank, ids)).items()}
    if op == "list":
        f = o["Filter"]
        page = await store.list_documents(
            bank, limit=f["Limit"], offset=f["Offset"], query=f["Query"], status=f["Status"], media_type=f["MediaType"], tags=f["Tags"]
        )
        return {"Documents": [_doc(d) for d in page.documents], "Total": page.total}
    if op == "passages":
        return {k: [_passage(p) for p in v] for k, v in (await store.list_passages(bank, ids)).items()}
    if op == "ranges":
        got = await store.passage_ranges(bank, [(r["DocumentID"], r["First"], r["Last"]) for r in o["Ranges"] or []])
        return {f"{d}|{a}|{b}": [_passage(p) for p in v] for (d, a, b), v in got.items()}
    if op == "media":
        return await store.media_keys(bank, ids)
    if op == "derived":
        return await store.derived_documents(bank, ids)
    if op == "tags":
        page = await store.list_tags(bank, pattern=o["Text"], limit=o["Limit"], offset=o["Offset"])
        return {"Tags": [{"Tag": t.tag, "Documents": t.documents} for t in page.tags], "Total": page.total}
    if op == "stats":
        return {
            b: {
                "DocumentCount": s.document_count,
                "PassageCount": s.passage_count,
                "ContentTokens": s.content_tokens,
                "ReadyCount": s.ready_count,
                "FailedCount": s.failed_count,
                "PendingCount": s.pending_count,
                "ByMediaType": s.by_media_type,
                "LastDocumentAt": _at(s.last_document_at),
            }
            for b, s in (await store.bank_stats(ids)).items()
        }
    if op == "series":
        since = dt.datetime(2020, 1, 1, tzinfo=dt.timezone.utc)
        rows = await store.timeseries(bank, since=since, trunc=o["Trunc"], media_type=o["Text"])
        return [{"Time": _at(b.time), "Documents": b.documents, "Passages": b.passages} for b in rows]
    if op == "search":
        return await _search(store, bank, o["Search"])
    raise ValueError(op)


@fn("kbstore.run")
def _run(a):
    """ops, each answered with {"Result": ..., "Seconds": t} or {"Error": str(e)}, on one store per schema.

    The answer is one JSON string: a store value is encoded here, not by the oracle's own encoder."""
    url, schema = _arg(a, "database_url", str), _arg(a, "schema", str)
    ops = _arg(a, "ops", list)

    async def main():
        _hs("schema_context")._current_schema.set(schema)
        if schema not in _STORES:
            _STORES[schema] = await _store(url)
        out = []
        for o in ops:
            started = time.perf_counter()
            try:
                r = await _op(_STORES[schema], o)
            except _st().KnowledgeBankNotFound:
                out.append({"Error": "knowledge bank not found"})
            except Exception as e:  # noqa: BLE001
                out.append({"Error": str(e)})
            else:
                out.append({"Result": r, "Seconds": time.perf_counter() - started})
        return json.dumps(out)

    return _LOOP.run_until_complete(main())


@fn("kbstore.score")
def _score(a):
    st = _st()
    k = a["kind"]
    if k == "page":
        return st.page_score(a["primary"], a["roles"], a["weight"])
    if k == "prior":
        return st.with_document_prior(a["ids"], a["scores"])
    return st.fuse_keyword(a["dense"], a["keyword"], a["weight"], a["has_text"])
