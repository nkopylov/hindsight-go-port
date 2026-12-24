"""Runs an admin command of Hindsight and of the port on two copies of one database and compares
every table, index, constraint, function, trigger and column of the results.

    python compare.py --pg URL --py-admin BIN --go-admin BIN [--go-api BIN] [--port N] [CASE...]

URL is a superuser's maintenance database; the databases made here start with ad_cmp and are
dropped. Runs with different ports (--port and the next one are used) can go in parallel.
Run it with a Python that has asyncpg and with psql on PATH or in $PSQL.
"""

import argparse
import asyncio
import base64
import hashlib
import json
import os
import re
import shlex
import signal
import struct
import subprocess
import sys
import tempfile
import threading
import time
import urllib.request
import zipfile
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer
from pathlib import Path
from urllib.parse import urlsplit, urlunsplit

import asyncpg

HERE = Path(__file__).parent
MANIFEST = b"HINDSIGHT_STORAGE_CHUNK_MANIFEST_V1\n"


class Embeddings(BaseHTTPRequestHandler):
    """An OpenAI-compatible endpoint: the vector is a hash of model and text, the model name ends in its size."""

    protocol_version = "HTTP/1.1"
    hang_after = None  # texts to answer before every request hangs
    served = 0
    lock = threading.Lock()

    def log_message(self, *_):
        pass

    def do_POST(self):
        body = json.loads(self.rfile.read(int(self.headers["Content-Length"])))
        texts = body["input"] if isinstance(body["input"], list) else [body["input"]]
        cls = Embeddings
        if texts != ["test"]:
            with cls.lock:
                hang = cls.hang_after is not None and cls.served + len(texts) > cls.hang_after
                cls.served += 0 if hang else len(texts)
            while hang and cls.hang_after is not None:
                time.sleep(0.1)
        dim = int(body["model"].rsplit("-", 1)[1])
        data = []
        for i, text in enumerate(texts):
            raw = hashlib.shake_256(f"{body['model']}\0{text}".encode()).digest(2 * dim)
            vec = [(x + 1) / 65536 for x in struct.unpack(f"<{dim}H", raw)]
            if body.get("encoding_format") == "base64":
                vec = base64.b64encode(struct.pack(f"<{dim}f", *vec)).decode()
            data.append({"object": "embedding", "index": i, "embedding": vec})
        out = json.dumps({"object": "list", "model": body["model"], "data": data, "usage": {"prompt_tokens": 1, "total_tokens": 1}}).encode()
        try:
            self.send_response(200)
            self.send_header("Content-Type", "application/json")
            self.send_header("Content-Length", str(len(out)))
            self.end_headers()
            self.wfile.write(out)
        except OSError:
            pass


async def state(url, schema):
    """The schema's data and catalog as a dict of name -> sorted lines."""
    c = await asyncpg.connect(url)
    out = {}
    tables = [r[0] for r in await c.fetch(
        "SELECT table_name FROM information_schema.tables WHERE table_schema = $1 AND table_type = 'BASE TABLE'", schema)]
    for t in tables:
        if t == "file_storage":
            rows = {r[0]: bytes(r[1]) for r in await c.fetch(f'SELECT storage_key, data FROM "{schema}".file_storage')}
            files = {}
            for k, v in rows.items():
                if "#chunk=" in k and k.split("#chunk=")[0] in rows:
                    continue
                if v.startswith(MANIFEST):
                    v = b"".join(rows[f"{k}#chunk={i:06d}"] for i in range(json.loads(v[len(MANIFEST):])["chunks"]))
                files[k] = v
            out["data " + t] = sorted(f"{k} = {v!r}" for k, v in files.items())
            continue
        rows = await c.fetch(f'SELECT to_jsonb(x)::text FROM "{schema}"."{t}" x')
        out["data " + t] = sorted(json.dumps(json.loads(r[0]), sort_keys=True, ensure_ascii=False) for r in rows)
    ns = "(SELECT oid FROM pg_namespace WHERE nspname = $1)"
    catalog = {
        "indexes": "SELECT indexdef || CASE WHEN i.indisvalid THEN '' ELSE ' INVALID' END FROM pg_indexes x "
                   "JOIN pg_class c ON c.relname = x.indexname AND c.relnamespace = " + ns + " JOIN pg_index i ON i.indexrelid = c.oid WHERE x.schemaname = $1",
        "constraints": "SELECT conrelid::regclass || ' ' || conname || ' ' || pg_get_constraintdef(oid) FROM pg_constraint WHERE connamespace = " + ns,
        "functions": "SELECT pg_get_functiondef(oid) FROM pg_proc WHERE prokind = 'f' AND pronamespace = " + ns,
        "triggers": "SELECT pg_get_triggerdef(t.oid) FROM pg_trigger t JOIN pg_class c ON c.oid = t.tgrelid WHERE NOT tgisinternal AND c.relnamespace = " + ns,
        "columns": "SELECT c.relname || ' ' || row_number() OVER (PARTITION BY c.oid ORDER BY a.attnum) || ' ' || a.attname || ' ' || format_type(a.atttypid, a.atttypmod) "
                   "|| ' ' || a.attnotnull || ' ' || coalesce(pg_get_expr(d.adbin, d.adrelid), '') || ' ' || coalesce(col_description(c.oid, a.attnum), '') "
                   "FROM pg_attribute a JOIN pg_class c ON c.oid = a.attrelid LEFT JOIN pg_attrdef d ON d.adrelid = c.oid AND d.adnum = a.attnum "
                   "WHERE c.relkind = 'r' AND a.attnum > 0 AND NOT a.attisdropped AND c.relnamespace = " + ns,
    }
    for name, sql in catalog.items():
        out[name] = sorted(r[0] for r in await c.fetch(sql, schema))
    await c.close()
    return out


def difference(a, b):
    lines = []
    for name in sorted(a.keys() | b.keys()):
        x, y = a.get(name, []), b.get(name, [])
        lines += [f"{name}: - {l}" for l in x if l not in y] + [f"{name}: + {l}" for l in y if l not in x]
        if not lines and len(x) != len(y):
            lines.append(f"{name}: {len(x)} and {len(y)} lines")
    return lines


class Bench:
    def __init__(self, o):
        self.o = o
        self.prefix = f"ad_cmp{o.port}_"
        self.failed = []
        self.made = []

    def url(self, name):
        u = urlsplit(self.o.pg)
        return urlunsplit(u._replace(path="/" + name))

    def admin(self, sql):
        async def run():
            c = await asyncpg.connect(self.o.pg)
            try:
                await c.execute(sql)
            finally:
                await c.close()
        asyncio.run(run())

    def db(self, name, template=None):
        name = self.prefix + name
        self.admin(f'DROP DATABASE IF EXISTS "{name}" WITH (FORCE)')
        self.admin(f'CREATE DATABASE "{name}"' + (f' TEMPLATE "{self.prefix}{template}"' if template else ""))
        self.made.append(name)
        return self.url(name)

    def psql_at(self, url, sql):
        self.psql(urlsplit(url).path[1:].removeprefix(self.prefix), sql)

    def psql(self, name, sql, *args):
        cmd = [*shlex.split(os.environ.get("PSQL", "psql")), self.psql_url(name), "-qX", "-o", "/dev/null", "-v", "ON_ERROR_STOP=1", *args]
        subprocess.run(cmd, input=sql, text=True, check=True)

    def psql_url(self, name):
        return self.url(self.prefix + name).replace(urlsplit(self.o.pg).netloc, os.environ.get("PSQL_NETLOC", urlsplit(self.o.pg).netloc))

    def env(self, url, **extra):
        env = {k: v for k, v in os.environ.items() if not k.startswith("HINDSIGHT_")}
        env.update(
            HINDSIGHT_API_DATABASE_URL=url, HINDSIGHT_API_LLM_API_KEY="x", HINDSIGHT_API_LLM_PROVIDER="openai",
            HINDSIGHT_API_EMBEDDINGS_PROVIDER="openai", HINDSIGHT_API_RERANKER_PROVIDER="rrf",
            HINDSIGHT_API_EMBEDDINGS_OPENAI_API_KEY="x", HINDSIGHT_API_EMBEDDINGS_OPENAI_MODEL="fake-8",
            HINDSIGHT_API_EMBEDDINGS_OPENAI_BASE_URL=f"http://127.0.0.1:{self.o.port}/v1",
        )
        env.update(extra)
        return env

    def start(self, side, url, args, **extra):
        return subprocess.Popen([self.o.py_admin if side == "py" else self.o.go_admin, *args], cwd=self.cwd, env=self.env(url, **extra),
                                stdout=subprocess.PIPE, stderr=subprocess.PIPE, text=True,
                                # A background job of a shell starts with SIGINT ignored.
                                preexec_fn=lambda: signal.signal(signal.SIGINT, signal.SIG_DFL))

    def run(self, side, url, args, **extra):
        p = self.start(side, url, args, **extra)
        out, err = p.communicate(timeout=120)
        return p.returncode, out, err

    def report(self, case, problems):
        print(("ok    " if not problems else "DIFF  ") + case, flush=True)
        for l in problems[:20]:
            print("      " + l[:400])
        if problems:
            self.failed.append(case)

    def compare(self, case, args, *, template="seed", before="", schemas=("public", "tenant_a"), expect=None, run=None, **extra):
        """The same command on both copies: exit code, stdout, state. expect filters allowed differences."""
        got = {}
        for side in ("py", "go"):
            url = self.db(side, template)
            if before:
                self.psql(side, before)
            result = run(side, url) if run else self.run(side, url, args, **extra)
            got[side] = (result, [asyncio.run(state(url, s)) for s in schemas])
        (pc, po, pe), ps = got["py"]
        (gc, go, ge), gs = got["go"]
        problems = []
        if pc != gc:
            problems.append(f"exit {pc} and {gc}: {pe[-300:]} | {ge[-300:]}")
        problems += [f"stdout: {l}" for l in difference({"": po.splitlines()}, {"": go.splitlines()})]
        for s, a, b in zip(schemas, ps, gs):
            problems += [f"{s} {l}" for l in difference(a, b)]
        if expect:
            problems = expect(problems)
        self.report(f"{case} (exit {gc})", problems)
        return got


def cases(b):
    """name -> function; each compares or checks one thing."""
    all_ = {}

    def case(f):
        all_[f.__name__] = f
        return f

    old_model = dict(HINDSIGHT_API_EMBEDDINGS_OPENAI_MODEL="fake-384")
    tenant = dict(HINDSIGHT_API_TENANT_EXTENSION="hindsight_api.extensions.builtin.tenant:DefaultTenantExtension", HINDSIGHT_API_TENANT_SCHEMA="tenant_a")

    @case
    def migrate():
        for name, args, extra in [
            ("a new database", [], {}), ("a new database and tenant", [], tenant), ("--schema", ["--schema", "tenant_a"], {}),
            ("--embedding-dimension", ["--embedding-dimension", "768"], tenant), ("--skip-extension-reconcile", ["--skip-extension-reconcile"], tenant),
        ]:
            b.compare("run-db-migration, " + name, ["run-db-migration", *args], template=None, **extra)
        b.compare("run-db-migration, again", ["run-db-migration"], **tenant)
        b.compare("run-db-migration, dimension of a filled database", ["run-db-migration", "--embedding-dimension", "768"])
        b.compare("run-db-migration, lost text index", ["run-db-migration"], before="DROP INDEX idx_memory_units_text_search;")
        b.compare("run-db-migration, lost text index, no reconcile", ["run-db-migration", "--skip-extension-reconcile"], before="DROP INDEX idx_memory_units_text_search;")

    @case
    def repair():
        for name, args, extra in [
            ("--all", ["--all"], tenant), ("--all --dry-run", ["--all", "--dry-run", "--attachments"], tenant), ("--bank", ["--bank", "alpha"], {}),
            ("--attachments", ["--all", "--attachments"], tenant), ("--schema", ["--all", "-s", "tenant_a"], {}),
            ("unknown bank", ["-b", "nosuch"], {}), ("unknown schema", ["--all", "-s", "nosuch"], {}), ("no target", [], {}),
            ("never indexed", ["--all"], dict(HINDSIGHT_API_VECTOR_INDEX_MIN_ROWS="1000000000")),
        ]:
            b.compare("repair-bank, " + name, ["repair-bank", *args], **extra)
        gone = "DELETE FROM banks WHERE bank_id = 'empty';"
        for name, args, extra in [
            ("orphan indexes", ["--all"], {}), ("orphan indexes, dry run", ["--all", "--dry-run"], {}), ("orphan indexes, one bank", ["--bank", "alpha"], {}),
            ("indexes above the threshold", ["--all"], dict(HINDSIGHT_API_VECTOR_INDEX_MIN_ROWS="1000000000")),
        ]:
            b.compare("repair-bank, " + name, ["repair-bank", *args], template="indexed", before=gone, **extra)

    @case
    def rename():
        for name, args in [
            ("rename", ["--from", "alpha", "--to", "o'new/ü"]), ("--dry-run", ["--from", "alpha", "--to", "new", "--dry-run"]),
            ("--schema", ["--from", "alpha", "--to", "new", "-s", "tenant_a"]), ("own alias", ["--from", "alpha", "--to", "first"]),
            ("empty bank", ["--from", "empty", "--to", "new"]), ("unknown bank", ["--from", "nosuch", "--to", "new"]),
            ("existing target", ["--from", "alpha", "--to", "it's/b"]), ("another bank's alias", ["--from", "alpha", "--to", "other"]),
            ("same id", ["--from", "alpha", "--to", "alpha"]), ("no --to", ["--from", "alpha"]),
        ]:
            b.compare("rename-bank, " + name, ["rename-bank", *args], template="indexed")
        b.compare("rename-bank, active operation", ["rename-bank", "--from", "alpha", "--to", "new"], template="indexed",
                  before="UPDATE async_operations SET status = 'processing';")

    @case
    def rename_knowledge_files():
        """Hindsight deletes these files and keeps their keys; the port moves them."""
        b.db("kb", "indexed")
        b.psql("kb", (HERE / "kbfiles.sql").read_text(), "-v", "s=public")
        got = b.compare("rename-bank, knowledge-bank files", ["rename-bank", "--from", "alpha", "--to", "new"], template="kb",
                        expect=lambda p: [l for l in p if "/kb/" not in l and "Stored files: " not in l])
        for side in ("py", "go"):
            files = [l for l in got[side][1][0]["data file_storage"] if "/kb/" in l]
            print(f"      {side}: {len(files)} of 3 knowledge-bank files left")
        if len(files) != 3 or not all("/banks/new/kb/" in l for l in files):
            b.failed.append("knowledge-bank files")

    ivfflat = "CREATE INDEX idx_kbp_emb_0123456789abcdef ON kb_passages USING ivfflat (embedding vector_cosine_ops);"
    textsearch = "ALTER TABLE kb_passages DROP COLUMN search_vector; ALTER TABLE kb_passages ADD COLUMN search_vector TEXT;"

    def knowledge_template():
        b.db("knowledge", "indexed")
        for schema in ("public", "tenant_a"):
            b.psql("knowledge", (HERE / "knowledge.sql").read_text(), "-v", "s=" + schema)

    @case
    def repair_knowledge():
        knowledge_template()
        both = ivfflat + textsearch
        for name, args, before, extra in [
            ("no --all", [], "", {}), ("--all", ["--all"], "", tenant), ("--all --dry-run", ["--all", "--dry-run"], "", tenant),
            ("--schema", ["--all", "-s", "tenant_a"], "", {}), ("unknown schema", ["--all", "-s", "nosuch"], "", {}),
            ("other backends", ["--all"], both, {}), ("other backends, dry run", ["--all", "--dry-run"], both, {}),
            ("no text index", ["--all"], "DROP INDEX idx_kb_passages_search;", {}),
            ("no text column", ["--all"], "ALTER TABLE kb_passages DROP COLUMN search_vector;", {}),
            ("one index per table", ["--all"], "CREATE INDEX idx_kb_passages_embedding ON kb_passages USING ivfflat (embedding vector_cosine_ops);", {}),
            ("no passages", ["--all"], "DELETE FROM kb_documents;" + both, {}),
            ("one schema fails", ["--all"], "DROP TABLE kb_passage_vectors; ALTER TABLE kb_passages RENAME COLUMN embedding TO gone;" + textsearch
             + "CREATE VIEW v AS SELECT search_vector FROM kb_passages;", tenant),
        ]:
            b.compare("repair-knowledge-bank, " + name, ["repair-knowledge-bank", *args], template="knowledge", before=before, **extra)
        for dim in (3000, 5000):
            b.compare(f"repair-knowledge-bank, {dim} dimensions", ["repair-knowledge-bank", "--all"], template="knowledge", before=f"DELETE FROM kb_documents; "
                      f"ALTER TABLE kb_passages ALTER COLUMN embedding TYPE vector({dim}); ALTER TABLE kb_passage_vectors ALTER COLUMN embedding TYPE vector({dim});")
        b.db("unused", "seed")
        b.psql("unused", "INSERT INTO banks (bank_id, kind) VALUES ('k', 'knowledge');")
        b.compare("repair-knowledge-bank, never a vector", ["repair-knowledge-bank", "--all"], template="unused")
        for name, before in (("passages on another index", ivfflat), ("passages on another text search", textsearch), ("no text index", "DROP INDEX idx_kb_passages_search;"),
                             ("other backends without passages", "DELETE FROM kb_documents;" + both)):
            got = b.compare("run-db-migration, " + name, ["run-db-migration"], template="knowledge", before=before, TYPER_STANDARD_TRACEBACK="1")
            said = {side: next((l[l.index("Cannot start: "):] for l in got[side][0][2].splitlines() if "Cannot start: " in l), "") for side in got}
            b.report(f"run-db-migration, {name}: the refusal", [] if said["py"] == said["go"] else list(said.values()))

        def repaired_by_the_other(side, url):
            b.run("go" if side == "py" else "py", url, ["repair-knowledge-bank", "--all"])
            return b.run(side, url, ["run-db-migration"])
        b.compare("run-db-migration after the other's repair", [], template="knowledge", before=both, run=repaired_by_the_other)

    @case
    def knowledge():
        """The other commands on a database with knowledge banks."""
        knowledge_template()
        for args in (["repair-bank", "--all"], ["repair-bank", "--bank", "kb'1"], ["repair-bank", "--all", "--attachments"], ["reembed", "-s", "public"],
                     ["rename-bank", "--from", "kb'1", "--to", "new", "--dry-run"], ["rename-bank", "--from", "kb2", "--to", "new"], ["rename-bank", "--from", "kb2", "--to", "kb'1"]):
            b.compare(" ".join(args) + ", with knowledge banks", args, template="knowledge")

        def exported(side, url):
            code, _, err = b.run(side, url, ["export-bank", "--bank", "kb'1", "--output", f"{side}.zip"])
            with zipfile.ZipFile(Path(b.cwd) / f"{side}.zip") as z:
                text = "\n".join(f"{n} {z.read(n).decode()}" for n in sorted(z.namelist()))
            # The port's archives say that their jsonb is text (DV-63).
            text = re.sub(r'"(\{.*?\})"', lambda m: m[1].replace('\\"', '"'), re.sub(r"20[0-9T:.-]+(Z|[+]00:00)", "NOW", text))
            return code, re.sub(r',\s*"bank_rows_json_encoding": "\w+"', "", text), err
        b.compare("export-bank of a knowledge bank", [], template="knowledge", run=exported)
        repair = ["repair-knowledge-bank", "--all"]
        b.compare("rename-bank kb2, then repair-knowledge-bank", [], template="knowledge",
                  run=lambda s, u: [b.run(s, u, a) for a in (repair, ["rename-bank", "--from", "kb2", "--to", "new"], repair)][-1])
        b.compare("import-bank into a knowledge bank", [], template="knowledge", run=lambda s, u: (
            b.run(s, u, ["export-bank", "--bank", "alpha", "--output", f"{s}.zip"]), b.run(s, u, ["import-bank", "--archive", f"{s}.zip", "--target-bank", "kb2"]))[1],
            expect=lambda p: [l for l in p if ".zip" not in l])

        def restored(restores):
            def run(side, url):
                b.run(side, url, ["backup", f"{side}-backup.zip"])
                b.psql_at(url, "DELETE FROM file_storage; DELETE FROM banks; DELETE FROM kb_documents;")
                code, _, err = b.run(restores(side), url, ["restore", f"{side}-backup.zip", "--yes"])
                return code, "", err
            return run
        b.compare("backup and restore of knowledge banks", [], template="knowledge", run=restored(lambda s: s))
        b.compare("backup by the one, restore by the other", [], template="knowledge", run=restored(lambda s: "go" if s == "py" else "py"))

    def while_locked(url, table, start, stop):
        """Runs start while another session holds the table's rows, then stop on the process."""
        async def hold():
            c = await asyncpg.connect(url)
            t = c.transaction()
            await t.start()
            await c.execute(f"SELECT 1 FROM {table} FOR UPDATE")
            watch = await asyncpg.connect(url)
            p = start()
            for _ in range(1200):
                if await watch.fetchval("SELECT count(*) FROM pg_stat_activity WHERE datname = current_database() AND wait_event_type = 'Lock'"):
                    break
                await asyncio.sleep(0.05)
            else:
                raise TimeoutError("nothing waits for the lock")
            stop(p)
            result = p.communicate(timeout=60)
            await t.rollback()
            await c.close()
            await watch.close()
            return p.returncode, *result
        return asyncio.run(hold())

    @case
    def rename_interrupted():
        args = ["rename-bank", "--from", "alpha", "--to", "new"]
        for name, sig in (("kill -9", signal.SIGKILL), ("Ctrl-C", signal.SIGINT)):
            def interrupted(side, url):
                code, out, _ = while_locked(url, "banks", lambda: b.start(side, url, args), lambda p: p.send_signal(sig))
                return code, out, ""
            b.compare(f"rename-bank, {name}", args, template="indexed", run=interrupted)

            def rerun(side, url):
                interrupted(side, url)
                return b.run(side, url, args)
            # Hindsight leaves the foreign keys of a killed run deferrable for good; the port restores them.
            b.compare(f"rename-bank, {name}, then again", args, template="indexed", run=rerun,
                      expect=lambda p: [l for l in p if not (" constraints: " in l and "FOREIGN KEY" in l and sig == signal.SIGKILL)])

    @case
    def reembed():
        both = ["reembed", "--all-schemas"]
        for name, args, extra in [
            ("other dimension", ["reembed", "-s", "public", "--batch-size", "7"], {}), ("same dimension", ["reembed", "-s", "public"], old_model),
            ("--all-schemas", [*both, "--concurrency", "1"], tenant), ("never indexed", ["reembed", "-s", "public"], dict(HINDSIGHT_API_VECTOR_INDEX_MIN_ROWS="1000000000")),
            ("--sleep", ["reembed", "-s", "public", "--sleep", "0.01", "--batch-size", "20"], {}),
            ("too many dimensions", ["reembed", "-s", "public"], dict(HINDSIGHT_API_EMBEDDINGS_OPENAI_MODEL="fake-3072")),
            ("--finish of nothing", ["reembed", "-s", "public", "--finish"], {}), ("unknown schema", ["reembed", "-s", "nosuch"], {}), ("no schema", ["reembed"], {}),
        ]:
            b.compare("reembed, " + name, args, template="indexed", **extra)

        def chain(*steps):
            def run(side, url):
                for args, extra in steps:
                    last = b.run(side, url, args, **extra)
                return last
            return run
        one = ["reembed", "-s", "public"]
        other = dict(HINDSIGHT_API_EMBEDDINGS_OPENAI_MODEL="other-8")
        b.compare("reembed, again after the swap", one, template="indexed", run=chain((one, {}), (one, {})))
        b.compare("reembed, another model after the swap", one, template="indexed", run=chain((one, {}), (one, other)))
        b.compare("reembed, --finish", one, template="indexed", run=chain((one, {}), ([*one, "--finish"], {})))
        b.compare("reembed, --finish, then another model", one, template="indexed", run=chain((one, {}), ([*one, "--finish"], {}), (one, other)))
        b.compare("reembed, then rename-bank and repair-bank", one, template="indexed",
                  run=chain((one, {}), ([*one, "--finish"], {}), (["rename-bank", "--from", "alpha", "--to", "new"], {}), (["repair-bank", "--all"], {})))

    @case
    def reembed_interrupted():
        args = ["reembed", "-s", "public", "--batch-size", "5", "--concurrency", "2"]

        after = 20

        def killed(side, url, sig):
            Embeddings.served, Embeddings.hang_after = 0, after
            p = b.start(side, url, args)
            for _ in range(1200):
                if Embeddings.served + 5 > after or p.poll() is not None:
                    break
                time.sleep(0.05)
            time.sleep(0.3)
            p.send_signal(sig)
            time.sleep(1)
            Embeddings.hang_after = None  # Hindsight waits for the calls in flight before it ends
            out, err = p.communicate(timeout=60)
            time.sleep(0.3)
            return p.returncode, out, err

        for name, sig in (("kill -9", signal.SIGKILL), ("Ctrl-C", signal.SIGINT)):
            b.compare(f"reembed, {name}", args, template="indexed", run=lambda s, u: (killed(s, u, sig)[0], "", ""))
            b.compare(f"reembed, {name}, then again", args, template="indexed", run=lambda s, u: (killed(s, u, sig), b.run(s, u, args))[1])
            b.compare(f"reembed, {name}, then --finish", args, template="indexed",
                      run=lambda s, u: (killed(s, u, sig), b.run(s, u, [*args[:3], "--finish"]))[1])
            b.compare(f"reembed, {name}, then another model of the same size", args, template="indexed",
                      run=lambda s, u: (killed(s, u, sig), b.run(s, u, args, HINDSIGHT_API_EMBEDDINGS_OPENAI_MODEL="other-8"))[1])
        b.compare("reembed, started by the one and finished by the other", args, template="indexed",
                  run=lambda s, u: (killed(s, u, signal.SIGKILL), b.run("go" if s == "py" else "py", u, args))[1])

    @case
    def unreachable():
        for args in (["run-db-migration"], ["repair-bank", "--all"], ["rename-bank", "--from", "a", "--to", "b"], ["reembed", "-s", "public"]):
            codes = {s: b.run(s, "postgresql://hs:hs@127.0.0.1:1/none", args) for s in ("py", "go")}
            b.report(f"{args[0]}, unreachable database (exit {codes['go'][0]})",
                     [] if codes["py"][0] == codes["go"][0] == 1 else [f"{s}: exit {r[0]} {r[2][-200:]}" for s, r in codes.items()])
        code, _, err = b.run("go", b.db("go", "seed"), ["rename-bank", "--from", "alpha", "--to", "b"], HINDSIGHT_API_FILE_STORAGE_TYPE="s3")
        b.report("rename-bank, files in S3 (port only)", [] if code == 1 and "Nothing was changed" in err else [err])

    @case
    def server_starts():
        """The port's server starts on a database that either re-embed left, at each stage."""
        if not b.o.go_api:
            return
        for side in ("py", "go"):
            url = b.db(side, "indexed")
            for stage, args in (("swapped", []), ("finished", ["--finish"])):
                b.run(side, url, ["reembed", "-s", "public", *args])
                log = tempfile.TemporaryFile("w+")
                p = subprocess.Popen([b.o.go_api, "--port", str(b.o.port + 1), "--host", "127.0.0.1"], cwd=b.cwd,
                                     env=b.env(url, HINDSIGHT_API_LLM_PROVIDER="none"), stdout=log, stderr=log, text=True)
                ok = False
                for _ in range(200):
                    if p.poll() is not None:
                        break
                    try:
                        ok = urllib.request.urlopen(f"http://127.0.0.1:{b.o.port + 1}/health", timeout=1).status == 200
                        break
                    except OSError:
                        time.sleep(0.05)
                p.terminate()
                p.wait(20)
                log.seek(0)
                b.report(f"server start, {stage} by {side}", [] if ok else log.read().splitlines()[-8:])
    return all_


def main():
    ap = argparse.ArgumentParser()
    for flag in ("--pg", "--py-admin", "--go-admin"):
        ap.add_argument(flag, required=True)
    ap.add_argument("--go-api")
    ap.add_argument("--port", type=int, default=19150)
    ap.add_argument("cases", nargs="*")
    b = Bench(ap.parse_args())
    server = ThreadingHTTPServer(("127.0.0.1", b.o.port), Embeddings)
    threading.Thread(target=server.serve_forever, daemon=True).start()
    try:
        with tempfile.TemporaryDirectory() as b.cwd:
            url = b.db("seed")
            for schema in ("public", "tenant_a"):
                code, _, err = b.run("py", url, ["run-db-migration", "--schema", schema])
                if code:
                    sys.exit(err)
                b.psql("seed", (HERE / "seed.sql").read_text(), "-v", "s=" + schema)
            indexed = b.db("indexed", "seed")
            code, _, err = b.run("py", indexed, ["repair-bank", "--all", "--schema", "public"])
            if code:
                sys.exit(err)
            all_ = cases(b)
            for name in b.o.cases or all_:
                all_[name]()
    finally:
        for name in dict.fromkeys(b.made):
            b.admin(f'DROP DATABASE IF EXISTS "{name}" WITH (FORCE)')
    print(f"{len(b.failed)} difference(s)" + (": " + "; ".join(b.failed) if b.failed else ""))
    sys.exit(bool(b.failed))


if __name__ == "__main__":
    main()
