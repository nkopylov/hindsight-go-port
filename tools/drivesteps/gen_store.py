"""Writes testdata/drive/store/*.json, the hsrun drive steps files of plan task P2.22 (retain store SQL).

python3 -I tools/drivesteps/gen_store.py [--check]

Embeddings are 1536-dimensional (text-embedding-3-small, the exact profiles), so the files are generated
rather than written by hand. --check fails when a file on disk differs from what this writes.
"""

import json
import pathlib
import re
import sys

OUT = pathlib.Path(__file__).resolve().parents[2] / "testdata" / "drive" / "store"
DIM = 1536
BANK = "store"
OPS = "public.async_operations"


def vec(seed):
    v = [0.0] * DIM
    v[seed % DIM] = 0.6
    v[(seed + 1) % DIM] = 0.8
    v[(seed + 7) % DIM] = 0.1
    v[(seed + 13) % DIM] = -1e-05
    return v


def dt(s):
    return {"$dt": s}


def var(name):
    return {"$var": name}


def fact(text, seed, *, fact_type="world", occurred_start=None, occurred_end=None,
         mentioned_at="2024-05-01T12:00:00+00:00", context="chat", metadata=None, entities=(),
         chunk_id=None, document_id=None, tags=(), observation_scopes=None, attachment_ids=()):
    return {"$type": "retain.types.ProcessedFact", "fields": {
        "fact_text": text,
        "fact_type": fact_type,
        "embedding": f"@@vec:{seed}@@",
        "occurred_start": dt(occurred_start) if occurred_start else None,
        "occurred_end": dt(occurred_end) if occurred_end else None,
        "mentioned_at": dt(mentioned_at) if mentioned_at else None,
        "context": context,
        "metadata": metadata or {},
        "entities": [{"$type": "retain.types.EntityRef", "fields": {"name": e}} for e in entities],
        "attachment_ids": list(attachment_ids),
        "chunk_id": chunk_id,
        "document_id": document_id,
        "tags": list(tags),
        "observation_scopes": observation_scopes,
    }}


def chunk(text, index, content_index=0, fact_count=1):
    return {"$type": "retain.types.ChunkMetadata", "fields": {
        "chunk_text": text, "fact_count": fact_count, "content_index": content_index, "chunk_index": index}}


def track(doc, content, *, first=True, params=None, tags=None, store_text=True, filenames=None, bank=BANK):
    args = {"bank_id": bank, "document_id": doc, "combined_content": content, "is_first_batch": first,
            "retain_params": params, "document_tags": tags, "store_document_text": store_text}
    if filenames is not None:
        args["attachment_filenames"] = filenames
    return {"op": "retain.fact_storage.handle_document_tracking", "args": args}


def chunks(doc, items, store_text=True, bank=BANK):
    return {"op": "retain.chunk_storage.store_chunks_batch",
            "args": {"bank_id": bank, "document_id": doc, "chunks": items, "store_document_text": store_text}}


def facts(items, doc=None):
    return {"op": "retain.fact_storage.insert_facts_batch", "args": {"bank_id": BANK, "facts": items, "document_id": doc}}


def step(name, call, **kw):
    s = {"name": name, **call}
    s.update(kw)
    return s


def pg(fn, **args):
    return {"op": "memories.pg.retain." + fn, "args": {"bank_id": BANK, **args}}


def sql(name, text, **kw):
    return {"name": name, "op": "sql", "args": {"sql": text}, **kw}


def unit(text):
    return f"(SELECT id FROM memory_units WHERE bank_id = '{BANK}' AND text = '{text}')"


def document_file():
    return {
        "name": "store-document",
        "description": "P2.22: the document row SQL of the retain store: lock/upsert-and-lock, pending lock, "
                       "hash lock, upsert (new, update, NULL text, preserved created_at), base/updated_at/hash/"
                       "text reads, chunk state loads.",
        "steps": [
            step("01-bank", {"op": "ensure_bank", "args": {"bank_id": BANK}}),
            step("02-lock-new", pg("lock_document_for_write", document_id="doc-a"), tx=True, dump=True),
            step("03-lock-again", pg("lock_document_for_write", document_id="doc-a"), tx=True),
            step("04-hash-locks", {"op": "tx", "calls": [
                pg("lock_document_hash", document_id="doc-a"),
                pg("lock_document_hash", document_id="doc-missing")]}),
            step("05-pending", {"op": "tx", "calls": [
                pg("lock_pending_document", document_id="doc-b"),
                pg("lock_pending_document", document_id="doc-b"),
                pg("lock_pending_document", document_id="doc-a")]}, dump=True),
            step("06-upsert-update", pg("upsert_document_row", document_id="doc-a", original_text="Alice met Bob.",
                                        content_hash="h-a", retain_params={"context": "chat", "event_date": None},
                                        document_tags=["t1", "t2"], preserved_created_at=None), tx=True),
            step("07-upsert-new", pg("upsert_document_row", document_id="doc-c", original_text=None,
                                     content_hash="h-c", retain_params={}, document_tags=None,
                                     preserved_created_at=dt("2023-01-02T03:04:05.123456+00:00")), tx=True, dump=True),
            step("08-base", {"op": "tx", "calls": [
                pg("read_document_base", document_id="doc-a"),
                pg("read_document_base", document_id="doc-c"),
                pg("read_document_base", document_id="doc-missing")]}),
            step("09-updated-at", pg("document_updated_at", document_id="doc-a"), capture={"a_updated": ""}),
            step("10-updated-at-missing", pg("document_updated_at", document_id="doc-missing")),
            step("11-hash", pg("current_document_hash", document_id="doc-a")),
            step("12-hash-missing", pg("current_document_hash", document_id="doc-missing")),
            step("13-text", {"op": "tx", "calls": [
                pg("document_original_text", document_id="doc-a"),
                pg("document_original_text", document_id="doc-c"),
                pg("document_original_text", document_id="doc-missing")]}),
            {"name": "14-clock", "op": "advance_clock", "args": {"by": "1h"}},
            step("15-upsert-again", pg("upsert_document_row", document_id="doc-a", original_text="Alice met Bob again.",
                                       content_hash="h-a2", retain_params=None, document_tags=[],
                                       preserved_created_at=dt("2020-01-01T00:00:00+00:00")), tx=True, dump=True),
            step("16-chunks", chunks("doc-a", [chunk("Alice met", 0), chunk("Bob again.", 1)]), tx=True),
            step("17-chunk-state", pg("load_document_chunks", document_id="doc-a", include_text=True)),
            step("18-chunk-state-no-text", pg("load_document_chunks", document_id="doc-a", include_text=False)),
            step("19-chunk-state-missing", pg("load_document_chunks", document_id="doc-missing", include_text=True)),
            step("20-lock-existing", pg("lock_document_for_write", document_id="doc-a"), tx=True),
            step("21-doc-content", {"op": "tx", "calls": [
                {"op": "retain.fact_storage.get_document_content", "args": {"bank_id": BANK, "document_id": "doc-a"}},
                {"op": "retain.fact_storage.count_document_memory_units", "args": {"bank_id": BANK, "document_id": "doc-a"}},
                pg("count_document_memories", document_id="doc-missing")]}),
        ],
    }


def facts_file():
    f_items = [
        fact("Alice met Bob in Berlin.", 1, occurred_start="2024-06-05T10:00:00+00:00",
             occurred_end="2024-06-05T10:00:00+00:00", entities=["Alice", "Bob"], chunk_id=var("c0"),
             tags=["a"], metadata={"source": "chat"}),
        fact("Carol\u0007 moved to Paris.", 2, fact_type="experience", occurred_start="2024-01-09T23:30:00+02:00",
             occurred_end="2024-02-01T00:00:00+00:00", mentioned_at="2024-03-01T08:00:00.250000+00:00",
             context="ctx\u0001x", metadata={"k": "v", "n": "1"}, entities=["Carol"], chunk_id=var("c1"),
             tags=["a", "b"], observation_scopes="per_tag", attachment_ids=["abc", "abc", "def"]),
        fact("Dave likes tea.", 3, mentioned_at=None, observation_scopes=[["a"], ["b", "c"]]),
        fact("Erin started a job on May 7.", 4, occurred_start="2024-05-07T00:00:00+00:00", chunk_id=var("c0"),
             context="", document_id="doc-f"),
    ]
    return {
        "name": "store-facts",
        "description": "P2.22: the memory_units insert (unnest, RETURNING id, text_signals, search_vector, "
                       "sanitized text, tags/scopes/attachments JSON), and the unit reads.",
        "steps": [
            step("01-bank", {"op": "ensure_bank", "args": {"bank_id": BANK}}),
            step("02-doc", track("doc-f", "Alice met Bob in Berlin. Carol moved to Paris.", params={"context": "chat"},
                                 tags=["t1"]), tx=True),
            step("03-chunks", chunks("doc-f", [chunk("Alice met Bob in Berlin.", 0), chunk("Carol moved to Paris.", 1)]),
                 tx=True, capture={"c0": "0", "c1": "1"}),
            step("04-insert", facts(f_items, "doc-f"), tx=True, capture={"ids": "", "f1": "0", "f3": "2"}, dump=True),
            step("05-insert-empty", facts([], "doc-f"), tx=True),
            step("06-count", pg("count_document_memories", document_id="doc-f")),
            step("07-unit-ids", pg("document_unit_ids", document_id="doc-f")),
            step("08-embedding", pg("unit_embeddings", unit_ids=[var("f1")])),
            step("09-chunk-units", pg("memory_ids_for_chunks", chunk_ids=[var("c1")])),
            step("10-chunk-units-none", {"op": "retain.chunk_storage.memory_ids_for_chunks",
                                         "args": {"bank_id": BANK, "chunk_ids": ["store_doc-missing_0"]}}),
            step("11-insert-no-doc", facts([fact("Frank owns a boat.", 5, mentioned_at="2024-05-02T00:00:00+00:00")]),
                 tx=True, dump=True),
        ],
    }


def chunks_file():
    return {
        "name": "store-chunks",
        "description": "P2.22: chunk upsert (bank guard, store_document_text=false), loads, recovery hashes, "
                       "and the chunk cascade delete (observation sweep, prune and relink queues, ordered link "
                       "and chunk deletes).",
        "steps": [
            step("01-bank", {"op": "ensure_bank", "args": {"bank_id": BANK}}),
            step("02-bank-other", {"op": "ensure_bank", "args": {"bank_id": "other"}}),
            step("03-doc", track("doc-c", "one two three"), tx=True),
            step("04-chunks", chunks("doc-c", [chunk("one", 0), chunk("two", 1), chunk("three", 2)]), tx=True,
                 capture={"c0": "0", "c1": "1", "c2": "2"}, dump=True),
            step("05-load", pg("load_existing_chunks", document_id="doc-c")),
            step("06-load-some", pg("load_existing_chunks", document_id="doc-c", chunk_indices=[2, 0])),
            step("07-rechunk", chunks("doc-c", [chunk("two!", 1), chunk("four", 3)], store_text=False), tx=True, dump=True),
            step("08-base", pg("read_document_base", document_id="doc-c"), tx=True, capture={"hash": "content_hash"}),
            step("09-recovery", pg("recovery_chunk_hashes", document_id="doc-c", content_hash=var("hash"))),
            step("10-recovery-other", pg("recovery_chunk_hashes", document_id="doc-c", content_hash="other")),
            step("10b-recovery-some", pg("recovery_chunk_hashes", document_id="doc-c", content_hash=var("hash"),
                                         chunk_indices=[3, 2])),
            sql("11-foreign-chunk", "INSERT INTO documents (id, bank_id, original_text, content_hash) "
                                    "VALUES ('doc-x', 'other', 'x', 'hx'), ('doc-x', 'store', 'x', 'hx'); "
                                    "INSERT INTO chunks (chunk_id, document_id, bank_id, chunk_index, chunk_text) "
                                    "VALUES ('store_doc-x_0', 'doc-x', 'other', 0, 'theirs')"),
            step("12-owned-by-other", chunks("doc-x", [chunk("mine", 0), chunk("mine too", 1)]), tx=True,
                 expect="error", dump=True),
            step("13-facts", facts([
                fact("Unit one.", 11, chunk_id=var("c0"), document_id="doc-c"),
                fact("Unit two.", 12, chunk_id=var("c1"), document_id="doc-c"),
                fact("Unit three.", 13, chunk_id=var("c2"), document_id="doc-c"),
                fact("Unit one bis.", 14, chunk_id=var("c0"), document_id="doc-c")]), tx=True),
            sql("14-graph",
                "INSERT INTO memory_links (from_unit_id, to_unit_id, link_type, weight, bank_id) VALUES "
                f"({unit('Unit three.')}, {unit('Unit one.')}, 'temporal', 0.9, '{BANK}'), "
                f"({unit('Unit two.')}, {unit('Unit one bis.')}, 'semantic', 0.8, '{BANK}'), "
                f"({unit('Unit one.')}, {unit('Unit two.')}, 'temporal', 0.7, '{BANK}'), "
                f"({unit('Unit three.')}, {unit('Unit two.')}, 'causes', 1.0, '{BANK}'); "
                f"INSERT INTO entities (id, canonical_name, bank_id, mention_count) VALUES "
                f"('00000000-0000-4000-8000-0000000000e1', 'One', '{BANK}', 3), "
                f"('00000000-0000-4000-8000-0000000000e2', 'Two', '{BANK}', 1); "
                f"INSERT INTO unit_entities (unit_id, entity_id) VALUES "
                f"({unit('Unit one.')}, '00000000-0000-4000-8000-0000000000e1'), "
                f"({unit('Unit one bis.')}, '00000000-0000-4000-8000-0000000000e1'), "
                f"({unit('Unit two.')}, '00000000-0000-4000-8000-0000000000e2'); "
                f"UPDATE memory_units SET consolidated_at = now() WHERE bank_id = '{BANK}'; "
                f"INSERT INTO memory_units (bank_id, text, fact_type, source_memory_ids) VALUES "
                f"('{BANK}', 'Obs one-three.', 'observation', ARRAY[{unit('Unit one.')}, {unit('Unit three.')}]), "
                f"('{BANK}', 'Obs two.', 'observation', ARRAY[{unit('Unit two.')}])",
                dump=True),
            step("15-delete-chunks", {"op": "retain.chunk_storage.delete_chunks_by_ids",
                                      "args": {"chunk_ids": [var("c0")], "bank_id": BANK}}, tx=True, dump=True),
            step("16-delete-none", {"op": "retain.chunk_storage.delete_chunks_by_ids",
                                    "args": {"chunk_ids": [], "bank_id": BANK}}, tx=True),
            step("17-store-delete", pg("delete_chunks", chunk_ids=[var("c1"), var("c2"), "store_doc-c_3"]), tx=True,
                 dump=True),
            step("18-load-after", pg("load_existing_chunks", document_id="doc-c")),
        ],
    }


def replace_file():
    att = "0123456789ab"
    att2 = "ba9876543210"
    return {
        "name": "store-replace",
        "description": "P2.22: full-replace document tracking (observation sweep, relink victims and prune "
                       "candidates at commit, ordered link delete, unit and row delete, created_at kept, "
                       "attachment sync), a later-batch upsert, the recovery metadata upsert and the store's "
                       "delete_document_for_replace.",
        "steps": [
            step("01-bank", {"op": "ensure_bank", "args": {"bank_id": BANK}}),
            step("02-doc-r", {"op": "tx", "calls": [
                track("doc-r", "Old body of r.", params={"context": "v1"}, tags=["x"]),
                chunks("doc-r", [chunk("Old body", 0), chunk("of r.", 1)]),
            ]}, capture={"r0": "1.0", "r1": "1.1"}),
            step("03-r-facts", facts([
                fact("R one.", 21, chunk_id=var("r0"), document_id="doc-r", tags=["x"]),
                fact("R two.", 22, chunk_id=var("r1"), document_id="doc-r", tags=["x"]),
                fact("R loose.", 23, document_id="doc-r")]), tx=True),
            step("04-doc-o", {"op": "tx", "calls": [
                track("doc-o", "Other body.", params=None, tags=None),
                chunks("doc-o", [chunk("Other body.", 0)]),
            ]}, capture={"o0": "1.0"}),
            step("05-o-facts", facts([
                fact("O one.", 31, chunk_id=var("o0"), document_id="doc-o"),
                fact("O two.", 32, chunk_id=var("o0"), document_id="doc-o")]), tx=True, capture={"o_ids": ""}),
            sql("06-graph",
                "INSERT INTO memory_links (from_unit_id, to_unit_id, link_type, weight, bank_id) VALUES "
                f"({unit('O one.')}, {unit('R one.')}, 'temporal', 0.9, '{BANK}'), "
                f"({unit('O two.')}, {unit('R loose.')}, 'semantic', 0.75, '{BANK}'), "
                f"({unit('O two.')}, {unit('R two.')}, 'causes', 1.0, '{BANK}'), "
                f"({unit('R one.')}, {unit('O two.')}, 'temporal', 0.6, '{BANK}'), "
                f"({unit('R one.')}, {unit('R two.')}, 'semantic', 0.95, '{BANK}'); "
                f"INSERT INTO entities (id, canonical_name, bank_id, mention_count) VALUES "
                f"('00000000-0000-4000-8000-0000000000e1', 'Rex', '{BANK}', 4), "
                f"('00000000-0000-4000-8000-0000000000e2', 'Oslo', '{BANK}', 1); "
                f"INSERT INTO unit_entities (unit_id, entity_id) VALUES "
                f"({unit('R one.')}, '00000000-0000-4000-8000-0000000000e1'), "
                f"({unit('R two.')}, '00000000-0000-4000-8000-0000000000e1'), "
                f"({unit('O one.')}, '00000000-0000-4000-8000-0000000000e1'), "
                f"({unit('O two.')}, '00000000-0000-4000-8000-0000000000e2'); "
                f"UPDATE memory_units SET consolidated_at = now() WHERE bank_id = '{BANK}'; "
                f"INSERT INTO memory_units (bank_id, text, fact_type, source_memory_ids) VALUES "
                f"('{BANK}', 'Obs R and O.', 'observation', ARRAY[{unit('R one.')}, {unit('O one.')}, {unit('R two.')}]), "
                f"('{BANK}', 'Obs O only.', 'observation', ARRAY[{unit('O two.')}]); "
                f"INSERT INTO attachments (bank_id, attachment_hash, short_id, media_type, byte_size, storage_key, "
                f"document_id, filename) VALUES "
                f"('{BANK}', 'hash-1', '{att}', 'image/png', 10, 'k1', 'doc-r', 'old.png'), "
                f"('{BANK}', 'hash-2', '{att2}', 'image/png', 20, 'k2', 'doc-r', 'gone.png'), "
                f"('{BANK}', 'hash-3', '{att}', 'image/png', 10, 'k1', 'doc-o', 'kept.png')",
                dump=True),
            {"name": "07-clock", "op": "advance_clock", "args": {"by": "2h"}},
            step("08-replace", track("doc-r", f"New body\u0000 of r with ⟦hs-att:{att}⟧ in it.",
                                     params={"context": "v2", "metadata": {"a": "b"}}, tags=["y", "x"],
                                     filenames={att: "new.png", att2: "ignored.png", "ffffffffffff": ""}),
                 tx=True, dump=True),
            step("09-later-batch", track("doc-r", "New body of r, batch two.", first=False, params=None, tags=None),
                 tx=True, dump=True),
            step("10-replace-again", track("doc-r", "Third body.", params={"context": "v3"}, tags=None,
                                           store_text=False), tx=True, dump=True),
            step("11-recovery-upsert", {"op": "retain.fact_storage.upsert_document_metadata", "args": {
                "bank_id": BANK, "document_id": "doc-o", "combined_content": "Other body, recovered.",
                "retain_params": {"context": "rec"}, "document_tags": ["r"], "store_document_text": False}},
                 tx=True, dump=True),
            step("12-store-replace", pg("delete_document_for_replace", document_id="doc-o", outgoing_unit_ids=var("o_ids")),
                 tx=True, dump=True),
            step("13-store-replace-missing", pg("delete_document_for_replace", document_id="doc-missing",
                                                outgoing_unit_ids=[]), tx=True),
            step("14-new-doc-first-batch", track("doc-n", "Brand new.", params={"context": "n"}, tags=["n"]),
                 tx=True, dump=True),
        ],
    }


def checkpoints_file():
    op1 = "11111111-1111-4111-8111-111111111111"
    op2 = "22222222-2222-4222-8222-222222222222"

    def persist(op, doc):
        return {"op": "retain.orchestrator._persist_operation_document_id",
                "args": {"table": OPS, "operation_id": op, "document_id": doc}}

    def committed(op, doc, n):
        return {"op": "retain.orchestrator._persist_facts_committed_checkpoint",
                "args": {"table": OPS, "operation_id": op, "document_id": doc, "unit_ids_count": n}}

    def prior(doc, h):
        return {"op": "retain.orchestrator._load_prior_chunk_dates",
                "args": {"bank_id": BANK, "document_id": doc, "new_content_hash": h}}

    return {
        "name": "store-checkpoints",
        "description": "P2.22: the async operation checkpoints (document_ids set-append, facts_committed "
                       "checkpoint) and the prior chunk dates a re-extraction reads.",
        "steps": [
            step("01-bank", {"op": "ensure_bank", "args": {"bank_id": BANK}}),
            sql("02-ops", "INSERT INTO async_operations (operation_id, bank_id, operation_type, status, result_metadata) "
                          f"VALUES ('{op1}', '{BANK}', 'retain', 'processing', '{{\"items_count\": 2}}'), "
                          f"('{op2}', '{BANK}', 'retain', 'processing', '{{\"document_ids\": [\"doc-0\"], "
                          "\"facts_committed_document_ids\": \"bad\"}')"),
            step("03-doc-id", persist(op1, "doc-1"), dump=True),
            step("04-doc-id-again", persist(op1, "doc-1")),
            step("05-doc-id-second", persist(op1, "doc-2"), dump=True),
            step("06-doc-id-op2", persist(op2, "doc-1")),
            step("07-committed", committed(op1, "doc-1", 3), dump=True),
            step("08-committed-again", committed(op1, "doc-1", 5)),
            step("09-committed-second", committed(op1, "doc-2", 1)),
            step("10-committed-op2", committed(op2, "doc-1", 2), dump=True),
            step("11-doc", {"op": "tx", "calls": [
                track("doc-p", "First chunk. Second chunk."),
                chunks("doc-p", [chunk("First chunk.", 0), chunk("Second chunk.", 1), chunk("No facts.", 2)]),
                pg("read_document_base", document_id="doc-p"),
            ]}, capture={"p0": "1.0", "p1": "1.1", "p_hash": "2.content_hash"}),
            step("12-facts", facts([
                fact("P one.", 41, chunk_id=var("p0"), document_id="doc-p", mentioned_at="2024-03-02T00:00:00+00:00"),
                fact("P one b.", 42, chunk_id=var("p0"), document_id="doc-p", mentioned_at="2024-03-01T00:00:00.500000+00:00"),
                fact("P two.", 43, fact_type="experience", chunk_id=var("p1"), document_id="doc-p",
                     mentioned_at="2024-04-01T10:00:00+02:00"),
                fact("P none.", 44, chunk_id=var("p1"), document_id="doc-p", mentioned_at=None),
                fact("P loose.", 45, document_id="doc-p", mentioned_at="2025-01-01T00:00:00+00:00")]), tx=True),
            step("13-prior-same", prior("doc-p", var("p_hash"))),
            step("14-prior-new", prior("doc-p", "new-hash")),
            step("15-prior-missing", prior("doc-missing", "h")),
        ],
    }


FILES = {
    "document.json": document_file,
    "facts.json": facts_file,
    "chunks.json": chunks_file,
    "replace.json": replace_file,
    "checkpoints.json": checkpoints_file,
}


def render(build):
    text = json.dumps(build(), ensure_ascii=False, indent=1) + "\n"
    return re.sub(r'"@@vec:(\d+)@@"', lambda m: json.dumps(vec(int(m.group(1))), separators=(",", ":")), text)


def main():
    check = "--check" in sys.argv[1:]
    OUT.mkdir(parents=True, exist_ok=True)
    stale = []
    for name, build in FILES.items():
        text = render(build)
        path = OUT / name
        if check:
            if not path.exists() or path.read_text(encoding="utf-8") != text:
                stale.append(name)
        else:
            path.write_text(text, encoding="utf-8")
    if stale:
        print("stale: " + ", ".join(stale), file=sys.stderr)
        return 1
    return 0


if __name__ == "__main__":
    sys.exit(main())
