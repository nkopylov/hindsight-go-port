"""Calls every bank route of Hindsight and of the port on a knowledge bank, on an alias of one, on a bank that does not
exist and, for the routes of knowledge banks, on a memory bank, and compares the answers and what is left in the database.

    python guard.py --pg URL --python "PYTHON -m hindsight_api.main" --go hindsight-api [--keep DIR]

The routes are those of Hindsight's /openapi.json. Arguments as for compare.py.
"""

import argparse
import asyncio
import json
import os
import re
import sys
import tempfile
import threading
import time
import urllib.parse
import uuid
from http.server import ThreadingHTTPServer
from pathlib import Path

from compare import KB, Models, Normal, Report, Server, query

BANKS = "/v1/default/banks"
UUID = "00000000-0000-4000-8000-000000000001"
KNOWLEDGE, MEMORY, ALIAS = "guard-knowledge", "guard-memory", "guard-alias"
TABLES = ("banks", "bank_aliases", "async_operations", "kb_documents", "kb_passages", "documents", "memory_units", "mental_models",
          "knowledge_pages", "directives", "webhooks", "sessions", "session_turns", "file_storage", "attachments", "graph_maintenance_queue")  # fmt: skip

# What a route needs beyond the required fields filled in from the schema.
BODIES = {
    "RetainRequest": {"items": [{"content": "Anna keeps bees."}], "async": True}, "RecallRequest": {"query": "bees"}, "ReflectRequest": {"query": "bees"},
    "UpdateMemoryRequest": {"text": "x"}, "InvalidateMemoriesRequest": {"memory_ids": [UUID], "reason": "x"}, "GetMemoryUnitsRequest": {"memory_ids": [UUID]},
    "CreateMentalModelRequest": {"name": "m", "source_query": "bees"}, "CreateDirectiveRequest": {"name": "d", "content": "x"},
    "CreatePageRequest": {"name": "p", "source_query": "bees"}, "CreateFolderRequest": {"name": "f"}, "DeleteDocumentsRequest": {"document_ids": ["d"]},
    "SessionAppendRequest": {"messages": [{"role": "user", "content": "hello"}]}, "CreateBankAliasRequest": {"alias": "guard-new-alias"},
    "SetBankAliasPrimaryRequest": {"primary": True}, "UpdateDispositionRequest": {"disposition": {"skepticism": 1, "literalism": 2, "empathy": 3}},
    "AddBackgroundRequest": {"content": "x"}, "BankConfigUpdate": {"updates": {"retain_mission": "x"}}, "CreateWebhookRequest": {"url": "https://example.org/x"},
    "KnowledgeBankConfigUpdate": {"updates": {"pdf_bands": False}}, "KnowledgeIngestRequest": {"items": [{"document_id": "new", "text": "A new text."}]},
    "KnowledgeSearchRequest": {"query": "bees"}, "ConsolidationStrategiesPreviewRequest": {"strategies": []}, "PromptPreviewRequest": {"operation": "retain"},
}  # fmt: skip
PARAMS = {"document_id": "d", "index": "0", "alias": ALIAS, "session_id": "s"}


class Ids(Normal):
    """Normal, which also knows the ids of pages, mental models and webhooks' times."""

    def text(self, s):
        s = re.sub(r"\b(mm|kp|kf)-[0-9a-f]{32}\b", lambda m: f"<{m[1]} {self.ids.setdefault(m[0], len(self.ids))}>", s)
        return super().text(re.sub(r"\d{4}-\d\d-\d\d \d\d:\d\d:\d\d(\.\d+)?\+00\b", "<time>", s))


def routes(spec):
    """(method, path, body model or None, multipart) of every bank route, reads first, deletes of the bank last."""
    order = {"get": 0, "post": 1, "put": 1, "patch": 1, "delete": 2}
    found = []
    for path, methods in spec["paths"].items():
        for method, op in methods.items():
            if "{bank_id}" not in path:
                continue
            content = op.get("requestBody", {}).get("content", {})
            schema = json.dumps(content.get("application/json", {}).get("schema", {}))
            model = re.search(r"schemas/(\w+)", schema)
            query = [p["name"] for p in op.get("parameters", []) if p["in"] == "query" and p.get("required")]
            found.append((order[method], path.count("/") < 5, method.upper(), path, model and model[1], "multipart/form-data" in content, query))
    return [f[2:] for f in sorted(found, key=lambda f: (f[0], f[1], f[3]))]


def ask(s, route, bank, *, body=True):
    method, path, model, multipart, query = route
    path = path.replace("{bank_id}", urllib.parse.quote(bank, safe=""))
    path = re.sub(r"\{(\w+)\}", lambda m: PARAMS.get(m[1], UUID), path)
    query = {q: "guard-target" if "bank" in q else "x" for q in query}
    if query:
        path += "?" + urllib.parse.urlencode(query)
    if multipart:
        return s(method, path, {}, [("a.txt", b"Anna keeps bees.", "text/plain")])
    if not body and model:
        return s(method, path, {"nonsense": [1]})
    return s(method, path, BODIES.get(model, {}) if model else None)


def contents(pg):
    async def rows():
        import asyncpg

        c = await asyncpg.connect(pg)
        try:
            return {t: [json.loads(r[0]) for r in await c.fetch(f"SELECT to_jsonb(x)::text FROM {t} x")] for t in TABLES}
        finally:
            await c.close()

    volatile = ("internal_id", "embedding", "search_vector", "data", "worker_id", "serial_id", "seq", "payload", "event_date")
    out = {}
    for table, found in asyncio.run(rows()).items():
        shown = [json.dumps({k: v for k, v in r.items() if k not in volatile and not k.endswith("_at")}, sort_keys=True) for r in found]
        out[table] = sorted(re.sub(r"[0-9a-f]{8}-[0-9a-f-]{27}|\b[0-9a-f]{32}\b", "<id>", line) for line in shown)
    return out


def prepare(s, pg):
    s("POST", KB, {"bank_id": KNOWLEDGE})
    s("PUT", f"{BANKS}/{MEMORY}", {})
    s("POST", f"{KB}/{KNOWLEDGE}/ingest", {"items": [{"document_id": "d", "text": "Bees make honey in summer.", "tags": ["a"]}]})
    asyncio.run(query(pg, "INSERT INTO bank_aliases (alias, bank_id, is_primary) VALUES ($1, $2, false)", ALIAS, KNOWLEDGE))


def calls(s, spec):
    every = routes(spec)
    memory = [r for r in every if r[1].startswith(BANKS + "/")]
    knowledge = [r for r in every if r[1].startswith(KB + "/")]
    for r in memory:
        name = f"{r[0]} {r[1]}"
        yield f"{name} on a knowledge bank", ask(s, r, KNOWLEDGE)
        yield f"{name} on its alias", ask(s, r, ALIAS)
        yield f"{name} on a knowledge bank, bad body", ask(s, r, KNOWLEDGE, body=False)
    for i, r in enumerate(memory):
        yield f"{r[0]} {r[1]} on an unknown bank", ask(s, r, f"none-{i}")
    for i, r in enumerate(knowledge):
        name = f"{r[0]} {r[1]}"
        yield f"{name} on an unknown bank", ask(s, r, f"kb-none-{i}")
        yield f"{name} on a memory bank", ask(s, r, MEMORY)
        yield f"{name} on an unknown bank, bad body", ask(s, r, f"kb-none-{i}", body=False)
    for path in ("", "?limit=5", f"?q={KNOWLEDGE}", "?q=guard"):
        yield f"memory banks{path}", s("GET", BANKS + path)
        yield f"knowledge banks{path}", s("GET", KB + path)
    for id in (KNOWLEDGE, MEMORY):
        yield f"create knowledge bank {id}", s("POST", KB, {"bank_id": id})
        yield f"create memory bank {id}", s("PUT", f"{BANKS}/{id}", {})
    yield "create a knowledge bank under an alias", s("POST", KB, {"bank_id": ALIAS})
    yield "clone onto a knowledge bank", s("POST", f"{BANKS}/{MEMORY}/clone?target_bank_id={KNOWLEDGE}")
    yield "clone onto an alias of one", s("POST", f"{BANKS}/{MEMORY}/clone?target_bank_id={ALIAS}")
    yield "alias with the name of one", s("POST", f"{BANKS}/{MEMORY}/aliases", {"alias": KNOWLEDGE})
    for linked in ([KNOWLEDGE], [MEMORY], ["nope"], [ALIAS], "x"):
        yield f"link {linked}", s("PATCH", f"{BANKS}/{MEMORY}/config", {"updates": {"knowledge_banks": linked}})
    for media in (["image"], ["film"]):
        yield f"link media {media}", s("PATCH", f"{BANKS}/{MEMORY}/config", {"updates": {"reflect_kb_search_media_types": media}})
    yield "config with links", s("GET", f"{BANKS}/{MEMORY}/config")
    yield "template export", s("GET", f"{BANKS}/{MEMORY}/export")
    yield "template import", s("POST", f"{BANKS}/{MEMORY}/import", {"version": "1", "bank": {"knowledge_banks": [KNOWLEDGE], "reflect_kb_search_apply_tags": False}})
    yield "stats of the memory bank", s("GET", f"{BANKS}/{MEMORY}/stats")
    export = s("POST", f"{BANKS}/{MEMORY}/transfer/export")
    yield "export the memory bank", export
    # the reads and writes of the knowledge bank itself still work, and its delete is the last call
    for r in knowledge:
        yield f"{r[0]} {r[1]} on the knowledge bank", ask(s, r, KNOWLEDGE)


def files(s, pg):
    """The files left after the delete of one of two knowledge banks, with files of both that no row names."""
    for bank in ("files", "files2"):
        s("POST", KB, {"bank_id": bank})
        s("POST", f"{KB}/{bank}/ingest", {}, [("a.txt", b"Anna keeps bees.", "text/plain")])
        for key in ("kb/files/stray/a.txt", "kb/media/stray/0/1.jpg", "attachments/a"):
            asyncio.run(query(pg, "INSERT INTO file_storage (storage_key, data) VALUES ($1, 'x')", f"tenants/public/banks/{bank}/{key}"))
    yield "delete a bank with files", s("DELETE", f"{KB}/files")
    left = [r[0] for r in asyncio.run(query(pg, "SELECT storage_key FROM file_storage WHERE storage_key LIKE '%/banks/files%' ORDER BY 1"))]
    yield "files left", (200, {}, json.dumps(sorted(re.sub(r"[0-9a-f-]{32,36}", "<id>", k) for k in left)).encode())


TASKS = {
    "batch_retain": ("retain", {"contents": [{"content": "Anna keeps bees."}]}), "consolidation": ("consolidation", {}), "graph_maintenance": ("graph_maintenance", {}),
    "refresh_mental_model": ("refresh_mental_model", {"mental_model_id": "mm-x"}), "delete_documents": ("delete_documents", {"selector": {"document_ids": ["d"]}}),
    "export_bank": ("export_bank", {}), "export_documents": ("export_documents", {}), "clone_bank": ("clone_bank", {}),
    "knowledge_ingest": ("knowledge_ingest", {"documents": [{"document_id": "d", "storage_key": None, "was_split": False}]}),
}  # fmt: skip


def queue_tasks(pg, tasks):
    """Tasks for the wrong kind of bank, as no route would queue them."""

    async def insert():
        import asyncpg

        c = await asyncpg.connect(pg)
        try:
            for bank in ("files2", MEMORY):
                for task in tasks:
                    operation, extra = TASKS[task]
                    id = uuid.uuid5(uuid.NAMESPACE_URL, bank + task)
                    payload = {"type": task, "operation_type": operation, "operation_id": str(id), "bank_id": bank, "target_bank_id": f"{bank}-clone", **extra}
                    await c.execute("INSERT INTO async_operations (operation_id, bank_id, operation_type, status, task_payload) VALUES ($1, $2, $3, 'pending', $4)",
                                    id, bank, operation, json.dumps(payload))  # fmt: skip
        finally:
            await c.close()

    asyncio.run(insert())


def outcomes(pg):
    for _ in range(300):
        rows = asyncio.run(query(pg, "SELECT bank_id, task_payload->>'type', status, coalesce(error_message, '') FROM async_operations WHERE task_payload->>'type' = ANY($1)", list(TASKS)))
        if all(r[2] not in ("pending", "processing") for r in rows):
            break
        time.sleep(0.2)
    return {f"task {r[1]} on {r[0]}": [r[2], r[3].strip().splitlines()[-1:]] for r in rows}


def main():
    p = argparse.ArgumentParser(description=__doc__, formatter_class=argparse.RawDescriptionHelpFormatter)
    for name in ("--pg", "--python", "--go"):
        p.add_argument(name, required=True)
    p.add_argument("--keep")
    o = p.parse_args()
    models = ThreadingHTTPServer(("127.0.0.1", 0), Models)
    threading.Thread(target=models.serve_forever, daemon=True).start()
    report, answers, left, tasks, rows, made, spec = Report(), {}, {}, {}, {}, [], None
    with tempfile.TemporaryDirectory() as dir:
        dir = o.keep or dir
        try:
            for name, command in (("python", o.python), ("go", o.go)):
                db = f"guard_cmp_{os.getpid()}_{name}"
                asyncio.run(query(o.pg, f'CREATE DATABASE "{db}"'))
                made.append(db)
                url = urllib.parse.urlsplit(o.pg)._replace(path=f"/{db}").geturl()
                s = Server(name, command, url, models.server_port, "text", dir, worker=False)
                try:
                    spec = spec or s.json("GET", "/openapi.json")
                    prepare(s, url)
                    n = Ids()
                    answers[name] = [(what, n.answer(*answer)) for what, answer in calls(s, spec)]
                    left[name] = contents(url)
                    answers[name] += [(what, n.answer(*answer)) for what, answer in files(s, url)]
                finally:
                    s.stop()
                asyncio.run(query(url, "DELETE FROM async_operations"))
                queue_tasks(url, TASKS.keys() - {"clone_bank"})
                s = Server(name, command, url, models.server_port, "text", dir, worker=True)
                try:
                    outcomes(url)
                    queue_tasks(url, ["clone_bank"])  # a copy made during the retain may lack its text
                    tasks[name] = outcomes(url)
                    rows[name] = contents(url)
                finally:
                    s.stop()
        finally:
            for db in made:
                asyncio.run(query(o.pg, f'DROP DATABASE IF EXISTS "{db}" WITH (FORCE)'))
        for (what, a), (_, b) in zip(answers["python"], answers["go"], strict=True):
            report.compare(what, a, b)
        for table in TABLES:
            report.compare(f"rows of {table}", left["python"][table], left["go"][table])
        for task in sorted(tasks["python"].keys() | tasks["go"].keys()):
            report.compare(task, tasks["python"].get(task), tasks["go"].get(task))
        for table in ("banks", "documents", "memory_units", "kb_documents", "kb_passages"):
            report.compare(f"rows of {table} after the tasks", rows["python"][table], rows["go"][table])
        if o.keep:
            Path(dir, "tasks.json").write_text(json.dumps(tasks, indent=1))
            Path(dir, "answers.json").write_text(json.dumps(answers, indent=1, ensure_ascii=False))
    refused = [w for w, a in answers["go"] if w.endswith("on a knowledge bank") and a[0] != 400]
    print(f"{report.checks} comparisons, {report.bad} differ; memory-bank routes that do not refuse a knowledge bank: {refused or 'none'}")
    sys.exit(report.bad > 0)


if __name__ == "__main__":
    main()
