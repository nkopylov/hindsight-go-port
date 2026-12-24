"""Retains the same documents through the batch API of every provider with Hindsight and with the port, each on its own
database against one fake provider (fake.py), and compares the requests, the operations and what is stored.

    python compare.py --pg URL --python "PYTHON -m hindsight_api.main" --go hindsight-api [--keep DIR] [--only NAME,...]

URL is a superuser's maintenance database; the databases made here start with batch_cmp and are dropped.
Without --go or --python the results of an earlier run in DIR stand in for it. Exit 1 when anything differs.
"""

import argparse
import asyncio
import json
import re
import signal
import sys
import tempfile
import threading
import time
from concurrent.futures import ThreadPoolExecutor
from difflib import unified_diff
from http.server import ThreadingHTTPServer
from pathlib import Path

import asyncpg
from fake import Fake  # puts kbcompare on the path

from compare import Server, query  # noqa: E402

BANK = "/v1/default/banks/cmp"
WHEN = "2026-03-04T10:00:00+01:00"
LONG = " ".join(f"Station {w} reported a pressure of {i} bar to Marta Keller." for i, w in enumerate("north south east west upper lower inner outer".split()))
KEY = "HINDSIGHT_API_LLM_"
SETTINGS = {
    "openai": {KEY + "PROVIDER": "openai", KEY + "BASE_URL": "{url}/v1", KEY + "MODEL": "gpt-6-luna", KEY + "OPENAI_SERVICE_TIER": "flex",
               "HINDSIGHT_API_RETAIN_CHUNK_CONTEXT_TOKENS": "20"},
    "groq": {KEY + "PROVIDER": "groq", KEY + "BASE_URL": "{url}/v1?api-version=2", KEY + "MODEL": "openai/gpt-oss-120b", KEY + "STRICT_SCHEMA": "true",
             KEY + "DEFAULT_HEADERS": '{"X-Team": "a"}', "HINDSIGHT_API_LLM_TEMPERATURE_RETAIN": "none"},
    "anthropic": {KEY + "PROVIDER": "anthropic", KEY + "BASE_URL": "{url}", KEY + "MODEL": "claude-sonnet-5-6", KEY + "EXTRA_BODY": '{"output_config": {"effort": "low"}, "top_k": 5}'},
    "anthropic-strict": {KEY + "PROVIDER": "anthropic", KEY + "BASE_URL": "{url}", KEY + "MODEL": "claude-sonnet-5-6", KEY + "STRICT_SCHEMA": "true",
                         KEY + "EXTRA_BODY": '{"output_config": {"effort": "low"}, "top_k": 5}'},
    "gemini": {KEY + "PROVIDER": "gemini", KEY + "MODEL": "gemini-3.5-flash", "GOOGLE_GEMINI_BASE_URL": "{url}"},
    "fireworks": {KEY + "PROVIDER": "fireworks", KEY + "BASE_URL": "{url}/v1", KEY + "MODEL": "accounts/fireworks/models/m", "HINDSIGHT_API_FIREWORKS_ACCOUNT_ID": "acct",
                  "HINDSIGHT_API_FIREWORKS_BATCH_BASE_URL": "{url}/"},
    # the primary has no batch API: the first member that has one serves the batch, with its own model
    "chain": {KEY + "PROVIDER": "openrouter", KEY + "BASE_URL": "{url}/v1", KEY + "MODEL": "first", KEY + "STRATEGY": '{"mode": "failover"}',
              KEY + "1_PROVIDER": "anthropic", KEY + "1_API_KEY": "one", KEY + "1_BASE_URL": "{url}", KEY + "1_MODEL": "second",
              KEY + "2_PROVIDER": "openai", KEY + "2_API_KEY": "two", KEY + "2_BASE_URL": "{url}/v1", KEY + "2_MODEL": "third"},
}  # fmt: skip

DOCUMENTS = [
    ("plain", [{"content": "Marta Keller fixed the pump. Tom Brown moved to Bern. The valve leaked yesterday, so Marta called him."}]),
    ("long", [{"content": LONG, "context": "station log", "metadata": {"shift": "2"}, "tags": ["a"]}]),
    ("fenced", [{"content": "A FENCED answer is read. It has SURROGATE halves."}]),
    ("empty", [{"content": "Nothing EMPTY here."}]),
    ("badjson", [{"content": "This one is BADJSON for sure."}]),
    ("nofacts", [{"content": "This one is NOFACTS for sure."}]),
    ("failline", [{"content": "This one is a FAILLINE for sure."}]),
    ("lostline", [{"content": "This one is a LOSTLINE for sure."}]),
    ("twiceline", [{"content": "This one is a TWICELINE for sure."}]),
    ("strangeline", [{"content": "This one is a STRANGELINE for sure."}]),
    ("expireline", [{"content": "This one is an EXPIRELINE for sure."}]),
    ("drift", [{"content": "Good fact first. DRIFT comes second. BADFACT comes third. The last one is good."}]),
    ("nooutput", [{"content": "The batch has NOOUTPUT file."}]),
    ("failbatch", [{"content": "The whole FAILBATCH is lost."}]),
    ("expirebatch", [{"content": "The whole EXPIREBATCH is lost."}]),
    ("cancelbatch", [{"content": "The whole CANCELBATCH is lost."}]),
    ("stuckbatch", [{"content": "The whole STUCKBATCH runs HOLD0."}]),
    ("refusebatch", [{"content": "The whole REFUSEBATCH is refused."}]),
]


class Side:
    def __init__(self, name, command, admin, stub, dir, settings):
        self.name, self.command, self.dir, self.stub = name, command, dir, stub
        self.url = f"http://127.0.0.1:{stub}/{name}"
        self.db = re.sub(r"/[^/]*$", f"/batch_cmp_{name}", admin)
        self.settings = {k: v.replace("{url}", self.url) for k, v in settings.items()}
        self.bank, self.more = BANK, {}
        asyncio.run(recreate(admin, f"batch_cmp_{name}"))
        self.start()

    def start(self, **more):
        self.more = more
        env = {
            KEY + "API_KEY": "secret", "HINDSIGHT_API_ENABLE_KB": "false", "HINDSIGHT_API_RETAIN_BATCH_ENABLED": "true",
            "HINDSIGHT_API_RETAIN_BATCH_POLL_INTERVAL_SECONDS": "1", "HINDSIGHT_API_ENABLE_OBSERVATIONS": "false",
            "HINDSIGHT_API_RETAIN_CHUNK_SIZE": "250", "HINDSIGHT_API_LLM_TRACE_ENABLED": "true", "HINDSIGHT_API_LLM_TEMPERATURE_RETAIN": "0.1",
            "HINDSIGHT_API_EMBEDDINGS_OPENAI_BASE_URL": f"{self.url}/v1",
        }  # fmt: skip
        self.server = Server(self.name, self.command, self.db, self.stub, "text", self.dir, **(env | self.settings | more))

    def retain(self, id, items):
        items = [{"timestamp": WHEN, "document_id": id if len(items) == 1 else f"{id}-{i}"} | item for i, item in enumerate(items)]
        return self.server.json("POST", f"{self.bank}/memories", {"items": items, "async": True})["operation_id"]

    def status(self, op):
        return self.server.json("GET", f"{self.bank}/operations/{op}")

    def wait(self, op):
        for _ in range(300):
            if (s := self.status(op)["status"]) not in ("pending", "processing"):
                return s
            time.sleep(0.1)
        return "still running"

    def polled(self, word, n=1):
        """Waits until a batch with the word was polled n times."""
        for _ in range(300):
            if any(word in b["text"] and Fake.polls.get(k, 0) >= n for k, b in Fake.batches.items() if k[0] == self.name):
                return
            time.sleep(0.1)
        sys.exit(f"{self.name}: no batch with {word} was polled, see {self.server.log}")

    def kill(self):
        self.server.process.send_signal(signal.SIGKILL)
        self.server.process.wait()

    def run(self):
        """The scenario; returns what each step said."""
        said = {}
        self.server("PUT", BANK, {})
        for id, items in DOCUMENTS:
            if id == "stuckbatch" and "fireworks" not in self.settings[KEY + "PROVIDER"]:
                continue
            op = self.retain(id, items)
            said[id] = self.wait(op)
            said[id + " answer"] = self.status(op)
        s, _, body = self.server("POST", f"{BANK}/memories", {"items": [{"content": "x"}]})
        said["synchronous"] = [s, json.loads(body)]

        op = self.retain("cancelled", [{"content": "This retain HOLD1 is cancelled."}])
        self.polled("HOLD1", 2)
        s, _, body = self.server("DELETE", f"{BANK}/operations/{op}")
        said["cancel"] = [s, json.loads(body)]
        time.sleep(2.5)
        before = len(Fake.seen[self.name])
        time.sleep(2.5)
        said["polled after cancel"] = len(Fake.seen[self.name]) > before
        said["cancelled"] = self.status(op)["status"]

        op = self.retain("restarted", [{"content": "This retain HOLD2 outlives its server. Marta Keller waits for it."}])
        self.polled("HOLD2", 2)
        self.kill()
        Fake.release.add((self.name, "HOLD2"))
        self.start()
        said["restarted"] = self.wait(op)
        said["restarted answer"] = self.status(op)

        op = self.retain("moved", [{"content": "This retain HOLD3 loses its account."}])
        self.polled("HOLD3", 2)
        self.kill()
        Fake.release.add((self.name, "HOLD3"))
        self.start(**{k: v + "-new" for k, v in ({KEY + "API_KEY": "secret"} | {k: v for k, v in self.settings.items() if k.endswith("_API_KEY")}).items()})
        said["moved"] = self.wait(op)
        said["moved answer"] = self.status(op)
        self.kill()
        self.start(**self.more, HINDSIGHT_API_WORKER_MAX_SLOTS="3", HINDSIGHT_API_RETAIN_EXTRACTION_MODE="verbatim")
        ops = [self.retain(f"slot-{i}", [{"content": f"Marta said HOLD5 number {i} waits."}]) for i in range(5)]
        time.sleep(6)
        said["slots"] = [list(r) for r in asyncio.run(query(self.db, "SELECT status, count(*) FROM async_operations WHERE operation_type = 'retain' "
                                                            "AND result_metadata->>'document_id' LIKE 'slot-%' GROUP BY 1 ORDER BY 1"))]
        Fake.release.add((self.name, "HOLD5"))
        said["slots after"] = [self.wait(op) for op in ops]
        return said

    def run_fixed(self):
        """Where the port does not repeat the original, in a bank of its own."""
        self.bank, mark, out = "/v1/default/banks/fixed", len(Fake.seen[self.name]), {}
        self.server("PUT", self.bank, {})
        for word in ("FAILBATCH", "NOOUTPUT"):
            op = self.retain(word, [{"content": f"A retry follows {word}."}])
            out[word] = [self.wait(op)]
            self.server("POST", f"{self.bank}/operations/{op}/retry", {})
            out[word].append(self.wait(op))
        self.wait(self.retain("pair", [{"content": "Marta sold the first pump."}, {"content": "Tom bought the second pump."}]))
        op = self.retain("restarted", [{"content": LONG.replace(" bar", " HOLD4 bar")}])
        self.polled("north reported a pressure of 0 HOLD4", 2)
        self.polled("outer reported a pressure of 7 HOLD4", 2)
        self.kill()
        Fake.release.add((self.name, "HOLD4"))
        self.start(**self.more)
        out["restarted"] = self.wait(op)
        op = self.retain("many", [{"content": f"Document {i} waits with HOLD6{' and its first poll has a POLLFAIL' if i == 3 else ''}."} for i in range(12)])
        time.sleep(5)
        out["batches at once"] = sum("HOLD6" in b["text"] for k, b in Fake.batches.items() if k[0] == self.name)
        Fake.release.add((self.name, "HOLD6"))
        out["many"] = self.wait(op)
        sql = "SELECT document_id, array_agg(left(text, 30) ORDER BY text) FROM memory_units WHERE bank_id = 'fixed' GROUP BY 1 ORDER BY 1"
        out["facts"] = {r[0]: r[1] for r in asyncio.run(query(self.db, sql))}
        self.server.stop()
        del Fake.seen[self.name][mark:]
        return out


async def recreate(admin, name):
    c = await asyncpg.connect(admin)
    await c.execute(f"DROP DATABASE IF EXISTS {name} WITH (FORCE)")
    await c.execute(f"CREATE DATABASE {name}")
    await c.close()


STORED = {
    "operations": "SELECT operation_type, status, error_message, retry_count, result_metadata, worker_id IS NULL AS free FROM async_operations WHERE bank_id = 'cmp' ORDER BY result_metadata->>'document_id', operation_type",
    "documents": "SELECT id, original_text, content_hash, tags, retain_params FROM documents WHERE bank_id = 'cmp' ORDER BY id",
    "chunks": "SELECT document_id, chunk_index, chunk_text FROM chunks WHERE bank_id = 'cmp' ORDER BY 1, 2",
    "facts": "SELECT m.document_id, c.chunk_index, m.text, m.fact_type, m.context, m.event_date, m.occurred_start, m.occurred_end, m.mentioned_at, m.metadata, m.tags, m.embedding::text AS embedding, "
             "(SELECT array_agg(e.canonical_name ORDER BY e.canonical_name) FROM unit_entities u JOIN entities e ON e.id = u.entity_id WHERE u.unit_id = m.id) AS entities "
             "FROM memory_units m LEFT JOIN chunks c ON c.chunk_id = m.chunk_id WHERE m.bank_id = 'cmp' ORDER BY 1, 2, 3",
    "links": "SELECT a.text AS source, b.text AS target, l.link_type, round(l.weight::numeric, 4) AS weight FROM memory_links l JOIN memory_units a ON a.id = l.from_unit_id JOIN memory_units b ON b.id = l.to_unit_id WHERE a.bank_id = 'cmp' AND a.document_id || b.document_id NOT LIKE '%slot-%' ORDER BY 1, 2, 3, 4",
    "traces": "SELECT provider, model, scope, operation, status, input_tokens, output_tokens, total_tokens, cached_tokens, metadata FROM llm_requests WHERE scope <> 'verification' AND scope NOT LIKE 'embedding%' AND bank_id = 'cmp' ORDER BY metadata->>'document_id', started_at",
}  # fmt: skip


DATASET = r"hs-batch-(in|out)-[0-9a-f]{32}"
PARTS = ["said", "requests", *STORED]


async def stored(db):
    c = await asyncpg.connect(db)
    out = {}
    for name, sql in STORED.items():
        try:
            out[name] = [json.loads(r[0]) for r in await c.fetch(f"SELECT to_jsonb(x)::text FROM ({sql}) x")]
        except asyncpg.PostgresError as e:
            sys.exit(f"{name}: {e}")
    await c.close()
    for op in out["operations"]:
        if "long" in str(op["result_metadata"].get("document_id")) and "batch_id" in op["result_metadata"]:
            op["result_metadata"]["batch_id"] = "<the batch stored last>"
    return out


def known(v):
    """v without the intended differences: the port sends no headers about the SDK, gives a failed operation its end
    time, and keeps every batch of an operation under result_metadata.batches."""
    if isinstance(v, dict):
        return {k: "<time>" if k == "completed_at" else known(x) for k, x in v.items() if k != "batches" and not k.startswith("x-stainless-")
                and k != "x-goog-api-client" and (k, x) != ("accept", "*/*") and not (k == "user-agent" and re.match("google-genai|hindsight/gemini|Python/|Go-http-client/", x))}  # fmt: skip
    return [known(x) for x in v] if isinstance(v, list) else v


def plain(v, side):
    v = known(v)
    text = json.dumps(v, indent=1, sort_keys=True, ensure_ascii=False)
    text = text.replace(side.url, "{url}")
    text = re.sub(r"[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}", "<uuid>", text)
    text = re.sub(DATASET, r"hs-batch-\1-<id>", text)
    text = re.sub(r'"(created_at|updated_at|completed_at|claimed_at|at|started_at|next_retry_at)": "[^"]*"', r'"\1": "<time>"', text)
    return text


def requests(name):
    """The requests of one caller without repetitions and the check at startup, in an order that does not depend on timing."""
    seen, out = set(), []
    for r in Fake.seen.pop(name, []):
        line = json.dumps(r, sort_keys=True)
        if line in seen or "Say 'ok'" in r["body"]:
            continue
        seen.add(line)
        out.append(r)
    return sorted(out, key=lambda r: re.sub(DATASET, "", json.dumps([r["method"], r["path"], r["body"], r["headers"]])))


def main():
    p = argparse.ArgumentParser(description=__doc__, formatter_class=argparse.RawDescriptionHelpFormatter)
    p.add_argument("--pg", required=True)
    p.add_argument("--python")
    p.add_argument("--go")
    p.add_argument("--keep")
    p.add_argument("--only", default=",".join(SETTINGS))
    a = p.parse_args()
    dir = Path(a.keep or tempfile.mkdtemp())
    dir.mkdir(parents=True, exist_ok=True)
    stub = ThreadingHTTPServer(("127.0.0.1", 0), Fake)
    stub.daemon_threads = True
    threading.Thread(target=stub.serve_forever, daemon=True).start()
    differ = 0
    for provider in a.only.split(","):
        Fake.release, Fake.batches, Fake.polls, Fake.files = set(), {}, {}, {}

        def one(side):
            name, command = side
            if not command:
                return {k: (dir / f"{provider}-{name}-{k}.json").read_text() for k in PARTS}
            side = Side(name, command, a.pg, stub.server_address[1], dir, SETTINGS[provider])
            said, fixed = side.run(), side.run_fixed()
            parts = {"said": said, "requests": requests(name), **asyncio.run(stored(side.db))}
            result = {k: plain(v, side) for k, v in parts.items()}
            print(f"{provider} {name}, fixed in the port: {json.dumps(fixed)}", flush=True)
            for k, v in result.items():
                (dir / f"{provider}-{name}-{k}.json").write_text(v)
            asyncio.run(query(a.pg, f"DROP DATABASE batch_cmp_{name} WITH (FORCE)"))
            return result

        with ThreadPoolExecutor(2) as both:
            results = list(both.map(one, (("python", a.python), ("go", a.go))))
        for part in results[0]:
            want, got = (r[part].splitlines() for r in results)
            lines = list(unified_diff(want, got, "python", "go", lineterm="", n=4))
            print(f"{provider} {part}: {'DIFFERS' if lines else f'equal ({len(want)} lines)'}", flush=True)
            if lines:
                differ += 1
                print("\n".join(line[:400] for line in lines[:80]))
    print(f"{differ} differences; files in {dir}")
    sys.exit(bool(differ))


if __name__ == "__main__":
    main()
