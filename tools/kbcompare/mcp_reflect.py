"""Compares the knowledge banks' MCP tools and the reflect of a memory bank that links knowledge banks between
Hindsight and the port: every MCP answer, and every request reflect sends to its model, pictures included.

    python mcp_reflect.py --pg URL --python "PYTHON -m hindsight_api.main" --go hindsight-api [--keep DIR]

As compare.py, whose models and servers it uses. The two servers of the MCP part have a database each; those of the
reflect part read one database, which Hindsight filled, so that the pictures are the same bytes.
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
from http.server import ThreadingHTTPServer

from compare import GUIDE, KB, PAGES, TEXTS, Models, Normal, Report, Server, png, query

MCP_ON = {"HINDSIGHT_API_MCP_ENABLED": "true"}
REFUSED_GROUPS = re.compile("for list\\[union\\[TagGroupLeaf|is not a valid tag group")
NAMED = re.compile(r"^Call `([^`]+)` now", re.MULTILINE)


class Chat(Models):
    """Also plays the reflect model, whose free turns follow script: a query to recall with, "done" or "prose"."""

    script, turns, chats = [], {}, {}

    def do_POST(self):
        if not self.path.endswith("/chat/completions"):
            return super().do_POST()
        body = json.loads(self.rfile.read(int(self.headers["Content-Length"])))
        who = self.path.split("/")[1]
        self.chats.setdefault(who, []).append(body)
        message = {"role": "assistant", "content": self.reply(who, body)}
        self.answer(200, {"id": "x", "object": "chat.completion", "created": 1, "model": body["model"],
                          "choices": [{"index": 0, "finish_reason": "stop", "message": message}],
                          "usage": {"prompt_tokens": 10, "completion_tokens": 5, "total_tokens": 15}})  # fmt: skip

    def reply(self, who, body):
        schema = ((body.get("response_format") or {}).get("json_schema") or {}).get("schema") or {}
        content = body["messages"][-1]["content"]
        parts = [p.get("text", "") for p in content] if isinstance(content, list) else [content]
        if set(schema.get("properties", {})) == {"call"}:
            offered = [o["properties"]["name"]["enum"][0] for o in schema["properties"]["call"]["anyOf"]]
            turn = self.turns[who] = self.turns.get(who, 0) + 1
            say = self.script[min(turn, len(self.script)) - 1]
            if say == "prose":
                return "I would rather talk."
            if say != "done" and "recall" in offered:
                call = {"name": "recall", "arguments": {"query": say, "max_tokens": 3000}}
            elif "answer_ready" in offered:
                call = {"name": "answer_ready", "arguments": {"answer_found": True}}
            else:
                call = {"name": "done", "arguments": {"answer": "The answer."}}
            return json.dumps({"call": call})
        named = NAMED.findall("\n".join(parts)) if schema else []
        if named and self.script[0] != "prose":
            return json.dumps({"answer": "The answer."} if named[-1] == "done" else {"query": self.script[0]})
        if named and named[-1] != "done":
            return json.dumps({"query": "pump pressure report"})
        return "The answer in prose."


# --- MCP ------------------------------------------------------------------------------------------


class Client:
    def __init__(self, server, path):
        self.server, self.path, self.headers = server, path, {"Accept": "application/json, text/event-stream"}
        params = {"protocolVersion": "2025-06-18", "capabilities": {}, "clientInfo": {"name": "cmp", "version": "0"}}
        self.hello = self("initialize", params)
        self("notifications/initialized", None)

    def __call__(self, method, params):
        body = {"jsonrpc": "2.0", "method": method} | ({"params": params} if params is not None else {})
        if not method.startswith("notifications/"):
            body["id"] = 1
        status, headers, raw = self.server("POST", self.path, body, headers=self.headers)
        if "mcp-session-id" in headers:
            self.headers["Mcp-Session-Id"] = headers["mcp-session-id"]
        text = raw.decode()
        data = [line[6:] for line in text.splitlines() if line.startswith("data: ")]
        return [status, json.loads(data[-1] if data else text or "null")]


def mcp_calls(s, sql):
    """Yields (name, answer) of the MCP requests."""
    s("PUT", "/v1/default/banks/cmp-memory", {})
    multi = Client(s, "/mcp/")
    yield "multi list", multi("tools/list", {})

    def call(client, tool, **arguments):
        status, reply = client("tools/call", {"name": tool, "arguments": arguments})
        result = reply.get("result", {})
        # the text of a refused argument is pydantic's or the port's
        if result.get("isError") and "validation error" in result["content"][0]["text"]:
            return [status, "refused"]
        if REFUSED_GROUPS.search(json.dumps(result)):
            return [status, "refused tag groups"]
        return [status, reply]

    def ask(client, tool, **arguments):
        return f"{client.path} {tool} {json.dumps(arguments)[:120]}", call(client, tool, **arguments)

    for name in ("cmp-bank", "cmp-bank", "cmp-memory", "", " ", "a/b", "_x", "x" * 300, "nul\0", "other", 5):
        yield ask(multi, "create_knowledge_bank", bank_id=name)
    yield ask(multi, "create_knowledge_bank")
    s("POST", f"{KB}/cmp-bank/files/ingest", {"files": [{"document_id": "report", "tags": ["finance"]}, {"document_id": "photo"}]},
      [("report.pdf", PAGES, "application/pdf"), ("red box.png", png((250, 10, 10)), "image/png")])  # fmt: skip
    s.settle("cmp-bank")
    kb = Client(s, "/mcp/kb/cmp-bank/")
    yield "kb hello", kb.hello
    yield "kb list", kb("tools/list", {})
    header = Client(s, "/mcp/")
    header.headers["X-Bank-Id"] = "cmp-bank"

    for client, bank in ((multi, {"bank_id": "cmp-bank"}), (kb, {}), (header, {})):
        for item in TEXTS[:5]:
            args = {k: v for k, v in item.items() if k != "text"}
            yield ask(client, "ingest_knowledge_text", text=item["text"], **args, **bank)
        for args in (
            {"text": ""}, {"text": " \n"}, {"text": "x", "strategy": "slides"}, {"text": "x", "document_id": " "}, {"text": "x", "tags": ["", "b\0"]},
            {"text": "Log 1 is closed.", "document_id": "log", "tags": '["log","z"]', "filename": "log.md"}, {"document_id": "x"},
            {"text": "<p>Hello page</p>", "document_id": "named", "filename": "p.html"},
        ):  # fmt: skip
            yield ask(client, "ingest_knowledge_text", **args, **bank)
        # a random id would decide between equal scores
        name, unnamed = ask(client, "ingest_knowledge_text", text="A note nobody named.", **bank)
        yield name, unnamed
        for document_id in json.loads(unnamed[1]["result"]["content"][0]["text"])["document_ids"]:
            yield ask(client, "delete_knowledge_document", document_id=document_id, **bank)
        yield ask(client, "get_knowledge_bank", **bank)
        for args in (
            {}, {"limit": 2, "offset": 1}, {"limit": 0}, {"limit": 9999}, {"limit": "3"}, {"q": "GATE"}, {"q": "%"}, {"status": "ready", "tags": ["api", "log"]},
            {"status": "failed"}, {"status": "new"}, {"media_type": "document"}, {"media_type": "film"}, {"tags": []}, {"offset": -1},
        ):  # fmt: skip
            yield ask(client, "list_knowledge_documents", **args, **bank)
        for args in ({"document_id": "guide"}, {"document_id": "report"}, {"document_id": "photo"}, {"document_id": "a/b c?é"}, {"document_id": "nope"}, {"document_id": ""}, {}):  # fmt: skip
            yield ask(client, "get_knowledge_document", **args, **bank)
        for args in ({}, {"q": "team*"}, {"q": "TEAM:*"}, {"limit": 1, "offset": 1}, {"limit": 0}, {"limit": 5000}, {"limit": -1}):
            yield ask(client, "list_knowledge_tags", **args, **bank)
        for args in (
            {"query": "zx4417"}, {"query": "check valve 21 pressure", "max_tokens": 300}, {"query": "invoice overdue", "budget": "low"},
            {"query": "invoice", "budget": "high", "media_types": ["document"]}, {"query": "x", "budget": "deep"}, {"query": ""}, {"query": "?"}, {},
            {"query": "zx4417", "tags": ["fr"]}, {"query": "zx4417", "tags": ["fr", "api"], "tags_match": "all"}, {"query": "key", "tags": ["api"], "tags_match": "any_strict"},
            {"query": "zx4417", "tags": ["x"], "tags_match": "some"}, {"query": "zx4417", "tag_groups": [{"tags": ["fr"], "match": "any_strict"}]},
            {"query": "zx4417", "tag_groups": '[{"not": {"tags": ["fr"]}}]'}, {"query": "zx4417", "tag_groups": [{"nope": 1}]}, {"query": "zx4417", "tag_groups": []},
            {"query": "zx4417", "document_ids": ["ja"]}, {"query": "zx4417", "document_ids": []}, {"query": "zx4417", "media_types": []}, {"query": "zx4417", "media_types": ["film"]},
            {"query": "zx4417", "max_tokens": 0}, {"query": "zx4417", "max_tokens": 1000001}, {"query": "zx4417", "max_tokens": 1}, {"query": "red box", "enable_reranking": True},
            {"query": "red box", "enable_reranking": False}, {"query": "red box", "enable_reranking": "yes"}, {"query": "nul\0 key"}, {"query": "failembed now"}, {"query": "failrerank now", "enable_reranking": True},
        ):  # fmt: skip
            yield ask(client, "search_knowledge_bank", **args, **bank)
        yield ask(client, "delete_knowledge_document", document_id="nope", **bank)
        yield ask(client, "delete_knowledge_document", document_id="ja", **bank)
        # memory tools on a knowledge bank
        for tool, args in (("recall", {"query": "x"}), ("retain", {"content": "x"}), ("get_bank", {}), ("list_banks", {}), ("no_such_tool", {})):
            yield ask(client, tool, **args, **({} if tool == "list_banks" else bank))
    for tool, args in (("get_knowledge_bank", {}), ("search_knowledge_bank", {"query": "x"}), ("ingest_knowledge_text", {"text": "x"}), ("list_knowledge_documents", {}),
                       ("get_knowledge_document", {"document_id": "x"}), ("delete_knowledge_document", {"document_id": "x"}), ("list_knowledge_tags", {}), ("delete_knowledge_bank", {})):  # fmt: skip
        for bank in ("nope", "cmp-memory", ""):
            yield ask(multi, tool, bank_id=bank, **args)
        yield ask(multi, tool, **args)
        for path in ("/mcp/kb/nope/", "/mcp/kb/cmp-memory/", "/mcp/cmp-memory/", "/mcp/cmp-bank/"):
            yield ask(Client(s, path), tool, **args)
    for args in ({}, {"query": "CMP"}, {"query": "_"}, {"limit": 1}, {"limit": 0}, {"limit": 5000, "offset": 1}, {"limit": -1}, {"offset": "a"}):
        yield ask(multi, "list_knowledge_banks", **args)

    # the bank's own MCP settings
    s("POST", KB, {"bank_id": "cmp-set"})
    sql("""UPDATE banks SET config = config || '{"mcp_enabled_tools": ["search_knowledge_bank", "list_knowledge_tags", "recall"],
           "mcp_server_instructions": "  Read the manual. "}' WHERE bank_id = 'cmp-set'""")
    own = Client(s, "/mcp/kb/cmp-set/")
    yield "settings hello", own.hello
    yield "settings list", own("tools/list", {})
    yield ask(own, "search_knowledge_bank", query="x")
    yield ask(own, "get_knowledge_bank")
    session = Client(s, "/mcp/")
    session.headers["X-Bank-Id"] = "cmp-set"
    yield "settings multi list", session("tools/list", {})
    yield ask(session, "create_knowledge_bank", bank_id="more")
    for path in ("/mcp/kb/", "/mcp/kb", "/mcp/kb/cmp-bank", "/mcp/kb/cmp-bank/more", "/mcp/kb//"):
        status, _, body = s("POST", path, {"jsonrpc": "2.0", "id": 1, "method": "tools/list"}, headers={"Accept": "application/json, text/event-stream"})
        yield path, [status, body.decode().replace("\r\n", "\n") if status != 200 else len(body)]
    yield ask(kb, "delete_knowledge_bank")
    yield ask(kb, "get_knowledge_bank")


# --- reflect --------------------------------------------------------------------------------------

MEMORIES = [
    ("The pump of the north station was switched off on 3 May 2025.", []),
    ("Ana says the invoice of the north station is paid.", ["finance"]),
    ("The gateway code zx4417 means that the disk is full.", ["api"]),
]
LINKS = {"cmp-all": ["cmp-docs", "cmp-more"], "cmp-none": [], "cmp-gone": ["nope", "cmp-gone", "cmp-more"],
         "cmp-pictures": ["cmp-docs"], "cmp-free": ["cmp-docs"], "cmp-second": ["cmp-more", "cmp-docs"]}  # fmt: skip
SETTINGS = {"cmp-pictures": {"reflect_kb_search_media_types": ["image", "document"]}, "cmp-free": {"reflect_kb_search_apply_tags": False}}


def fill(s):
    for bank in ("cmp-docs", "cmp-more"):
        s("POST", KB, {"bank_id": bank})
    s("POST", f"{KB}/cmp-docs/ingest", {"items": TEXTS[:5]})
    files = [("report.pdf", PAGES, "application/pdf"), ("red box.png", png((250, 10, 10)), "image/png"), ("door.png", png((10, 200, 90), (800, 90)), "image/png")]
    s("POST", f"{KB}/cmp-docs/files/ingest", {"files": [{"document_id": "report", "tags": ["finance"]}, {"document_id": "photo"}, {"document_id": "door", "tags": ["api"]}]}, files)
    s.settle("cmp-docs")
    s("POST", f"{KB}/cmp-more/ingest", {"items": [{"document_id": "pump", "text": "The pump is switched on again since June. See valve 9.", "tags": ["finance"]}, {"document_id": "long", "text": GUIDE * 3}]})  # fmt: skip
    for bank, links in LINKS.items():
        s("PUT", f"/v1/default/banks/{bank}", {})
        s("PATCH", f"/v1/default/banks/{bank}/config", {"updates": {"knowledge_banks": links} | SETTINGS.get(bank, {})})
        items = [{"content": text, "tags": tags, "document_id": f"m{i}"} for i, (text, tags) in enumerate(MEMORIES)]
        status, _, body = s("POST", f"/v1/default/banks/{bank}/memories", {"items": items, "async": False})
        assert status == 200, body
        if status := s("GET", f"/v1/default/banks/{bank}/config")[0] != 200:
            sys.exit(f"config of {bank}: {status}")


QUESTION = "Is the invoice of the north station overdue?"
REFLECTS = [
    ("answers at once", ["done"], {}),
    ("searches again", ["valve 9 pressure", "zx4417 gateway", "done"], {"budget": "high"}),
    ("talks", ["prose"], {}),
    ("tags", ["done"], {"tags": ["finance"], "tags_match": "any_strict"}),
    ("tag groups", ["done"], {"tag_groups": [{"or": [{"tags": ["api"], "match": "any_strict"}, {"tags": ["finnance"], "resolve": "fuzzy"}]}]}),
    ("a query of no words", ["?!", "done"], {}),
    ("observations only", ["done"], {"fact_types": ["observation"]}),
    ("a schema", ["done"], {"response_schema": {"type": "object", "properties": {"paid": {"type": "boolean"}}}}),
]


def in_order(calls):
    """The calls, with those that run beside each other sorted."""
    content = lambda call: call["messages"][-1]["content"]  # noqa: E731
    beside = [i for i, c in enumerate(calls) if str(content(c)).startswith("## Retrieved Data (extract")]
    out = list(calls)
    for i, call in zip(beside, sorted((calls[i] for i in beside), key=content), strict=True):
        out[i] = call
    return out


def refresh(s, bank):
    """What a mental model's refresh asks the model; it reads no documents."""
    Chat.script[:], Chat.turns, Chat.chats[s.name] = ["done"], {}, []
    path = f"/v1/default/banks/{bank}/mental-models"
    s("POST", path, {"id": "page", "name": "Invoices", "source_query": QUESTION})
    for _ in range(200):
        answer = s.json("GET", f"{path}/page")
        if Chat.chats[s.name] and answer.get("content") not in ("", None, "Generating content..."):
            break
        time.sleep(0.1)
    s("DELETE", f"{path}/page")
    return Normal().value([answer["content"], in_order(Chat.chats[s.name])])


def reflects(report, name, python, go, banks, cases):
    for bank in banks:
        for case, script, body in cases:
            sides = {}
            for s in (python, go):
                Chat.script[:], Chat.turns, Chat.chats[s.name] = script, {}, []
                request = {"query": QUESTION, "include": {"facts": {}, "tool_calls": {}}} | body
                status, _, raw = s("POST", f"/v1/default/banks/{bank}/reflect", request)
                answer = json.loads(raw)
                for call in ((answer.get("trace") or {}).get("tool_calls") or []) + ((answer.get("trace") or {}).get("llm_calls") or []):
                    call.pop("duration_ms", None)
                    call.pop("started_at_ms", None)
                sides[s.name] = Normal().value([status, answer, in_order(Chat.chats[s.name])])
            report.compare(f"[{name}] {bank}: {case}", sides["python"], sides["go"])
            text = json.dumps(sides["go"][2])
            report.shown[name, bank, case] = (len(sides["go"][2]), text.count("documents_note"), text.count("data:image/"))


VARIANTS = {
    "default": {},
    "no pictures": {"HINDSIGHT_API_REFLECT_KB_SEARCH_IMAGES": "false"},
    "one picture": {"HINDSIGHT_API_REFLECT_KB_SEARCH_MAX_IMAGES": "1", "HINDSIGHT_API_REFLECT_KB_SEARCH_BUDGET": "high"},
    "vision off": {"HINDSIGHT_API_REFLECT_LLM_VISION": "false"},
    "unknown model": {"HINDSIGHT_API_LLM_MODEL": "stub-model"},
    "vision on": {"HINDSIGHT_API_LLM_MODEL": "stub-model", "HINDSIGHT_API_REFLECT_LLM_VISION": "true"},
    "server filters": {"HINDSIGHT_API_REFLECT_KB_SEARCH_MEDIA_TYPES": "text", "HINDSIGHT_API_REFLECT_KB_SEARCH_APPLY_TAGS": "false"},
    "off": {"HINDSIGHT_API_ENABLE_KB": "false"},
    "small context": {"HINDSIGHT_API_REFLECT_MAX_CONTEXT_TOKENS": "4500"},
}


def main():
    p = argparse.ArgumentParser(description=__doc__, formatter_class=argparse.RawDescriptionHelpFormatter)
    p.add_argument("--pg", required=True)
    p.add_argument("--python", required=True)
    p.add_argument("--go", required=True)
    p.add_argument("--keep", help="directory for the server logs")
    p.add_argument("--only", help="mcp, refresh or a variant of the reflect part")
    o = p.parse_args()
    commands = {"python": o.python, "go": o.go}
    models = ThreadingHTTPServer(("127.0.0.1", 0), Chat)
    threading.Thread(target=models.serve_forever, daemon=True).start()
    report, made, servers = Report(), [], []
    report.shown = {}

    def database(name):
        db = f"around_cmp_{os.getpid()}_{name}"
        asyncio.run(query(o.pg, f'CREATE DATABASE "{db}"'))
        made.append(db)
        return urllib.parse.urlsplit(o.pg)._replace(path=f"/{db}").geturl()

    with tempfile.TemporaryDirectory() as dir:
        dir = o.keep or dir
        os.makedirs(dir, exist_ok=True)

        def start(name, url, **env):
            servers.append(Server(name, commands[name], url, models.server_port, "openai", dir, **env))
            return servers[-1]

        def stop():
            while servers:
                servers.pop().stop()

        try:
            if o.only in (None, "mcp"):
                pairs = []
                for name in commands:
                    url = database(name)
                    s = start(name, url, **MCP_ON)
                    pairs.append(mcp_calls(s, lambda sql, url=url: asyncio.run(query(url, sql))))
                normal = Normal(), Normal()
                for (name, a), (_, b) in zip(*pairs, strict=True):
                    report.compare(name, normal[0].value(a), normal[1].value(b))
                stop()
                pair = [start(n, database(f"{n}_off"), **MCP_ON, HINDSIGHT_API_ENABLE_KB="false", HINDSIGHT_API_ENABLE_SESSIONS="false") for n in commands]
                for path in ("/mcp/", "/mcp/kb/k/", "/mcp/b/"):
                    clients = [Client(s, path) for s in pair]
                    report.compare(f"off {path} list", *(c("tools/list", {}) for c in clients))
                    for tool, args in (("search_knowledge_bank", {"query": "x"}), ("list_knowledge_banks", {}), ("list_sessions", {}), ("list_banks", {})):
                        report.compare(f"off {path} {tool}", *(c("tools/call", {"name": tool, "arguments": args}) for c in clients))
                stop()
            if o.only != "mcp":
                url = database("reflect")
                # an extraction mode without a model, and no consolidation
                base = {"HINDSIGHT_API_LLM_PROVIDER": "openai", "HINDSIGHT_API_LLM_API_KEY": "stub", "HINDSIGHT_API_LLM_MODEL": "gpt-4o",
                        "HINDSIGHT_API_LLM_MAX_RETRIES": "0", "HINDSIGHT_API_RETAIN_EXTRACTION_MODE": "chunks", "HINDSIGHT_API_ENABLE_OBSERVATIONS": "false"}  # fmt: skip
                fill(start("python", url, **base))
                stop()
                for name, env in VARIANTS.items():
                    if o.only not in (None, name):
                        continue
                    pair = [start(n, url, **(base | env), HINDSIGHT_API_LLM_BASE_URL=f"http://127.0.0.1:{models.server_port}/{n}/v1") for n in commands]
                    everything = name == "default"
                    reflects(report, name, *pair, LINKS if everything else ["cmp-all"], REFLECTS if everything else REFLECTS[:4])
                    stop()
                if o.only in (None, "refresh"):  # one server at a time: each has a worker on the database
                    asked = []
                    for name in commands:
                        asked.append(refresh(start(name, url, **base, HINDSIGHT_API_LLM_BASE_URL=f"http://127.0.0.1:{models.server_port}/{name}/v1"), "cmp-all"))
                        stop()
                    report.compare("refresh", *asked)
                    report.shown["refresh", "cmp-all", ""] = (len(asked[1][1]), json.dumps(asked[1]).count("documents_note"), 0)
        finally:
            stop()
            for db in made:
                asyncio.run(query(o.pg, f'DROP DATABASE IF EXISTS "{db}" WITH (FORCE)'))
    for key, (calls, documents, pictures) in report.shown.items():
        print(f"{' | '.join(key)}: {calls} model calls, {documents} results with documents, {pictures} pictures")
    print(f"{report.checks} comparisons, {report.bad} differ")
    sys.exit(report.bad > 0)


if __name__ == "__main__":
    main()
