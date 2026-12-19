"""prodfreeze-diff.md: the MCP edge-case corpus of the production freeze against research note 02 (P5.0b).

Every difference carries a label naming the tasks it changes (P5.24 arguments, P5.25 server/transport,
P5.26 tool handlers) or "no effect". An unclassified difference fails the run.
"""

from __future__ import annotations

import ast
import json
import re
from collections.abc import Callable
from dataclasses import dataclass
from pathlib import Path
from typing import Any

REPO = Path(__file__).resolve().parents[2]
GOLD02 = REPO / "docs" / "research" / "02-mcp-goldens" / "calls-edge-cases.sse.txt"
VS02_TOOLS = REPO / "testdata" / "mcp" / "vs-02-goldens.txt"
UNIT_FAIL = REPO / "testdata" / "mcp" / "unit-prodfreeze-fail.txt"
SID_RE = re.compile(r"\b[0-9a-f]{32}\b")

P24, P25, P26, NONE = "changes P5.24", "changes P5.25", "changes P5.26", "no effect"


class Unclassified(Exception):
    pass


def cell(v: Any, limit: int = 220) -> str:
    s = v if isinstance(v, str) else json.dumps(v, ensure_ascii=False)
    s = s.replace("\r", "\\r").replace("\n", "\\n")
    if len(s) > limit:
        s = s[: limit - 1] + "…"
    return s.replace("|", "\\|")


def walk(old: Any, new: Any, path: str, out: list[tuple]) -> None:
    if isinstance(old, dict) and isinstance(new, dict):
        common = [k for k in old if k in new]
        if common != [k for k in new if k in old]:
            out.append(("order", path, common, [k for k in new if k in old]))
        for k in old:
            if k not in new:
                out.append(("removed", f"{path}.{k}", old[k], None))
        for k in new:
            if k not in old:
                out.append(("added", f"{path}.{k}", None, new[k]))
        for k in common:
            walk(old[k], new[k], f"{path}.{k}", out)
    elif isinstance(old, list) and isinstance(new, list):
        for i in range(max(len(old), len(new))):
            if i >= len(old):
                out.append(("added", f"{path}[{i}]", None, new[i]))
            elif i >= len(new):
                out.append(("removed", f"{path}[{i}]", old[i], None))
            else:
                walk(old[i], new[i], f"{path}[{i}]", out)
    elif old != new or type(old) is not type(new):
        out.append(("changed", path, old, new))


def blocks(text: str) -> list[tuple[str, str]]:
    out = []
    for chunk in text.split("### ")[1:]:
        head, _, body = chunk.partition("\n")
        out.append((re.sub(r"<sid-\d+>", "<sid>", SID_RE.sub("<sid>", head)), body))
    return out


def body_json(body: str) -> Any:
    datas = [
        json.loads(line[6:]) for line in body.splitlines() if line.startswith("data: ")
    ]
    if datas:
        return datas
    body = body.strip()
    return json.loads(body) if body else None


def head_key(head: str) -> tuple[str, Any]:
    m = re.match(r"(.*? -> \d+)(?: (\{.*\}))?$", head)
    if not m:
        return head, None
    return m.group(1), ast.literal_eval(m.group(2)) if m.group(2) else None


def framing(body: str) -> str:
    return "crlf" if "\r\n" in body else "lf" if "\n" in body.strip() else "-"


@dataclass
class Rule:
    match: Callable[[str, str, Any, Any], bool]
    label: str
    why: str


def p(path_re: str, kind: str | None = None, old: Any = ..., new: Any = ...):
    rx = re.compile(path_re)

    def f(k: str, path: str, o: Any, n: Any) -> bool:
        return (
            (kind is None or k == kind)
            and rx.fullmatch(path) is not None
            and (old is ... or o == old)
            and (new is ... or n == new)
        )

    return f


REPLAY_RULES = [
    Rule(
        p(
            r"(initialize|http\[0\])\.result\.capabilities\.(experimental|extensions)",
            "removed",
        ),
        P25,
        "the prod freeze no longer advertises `experimental:{}` and the UI extension: P5-D2 narrows to "
        "`resources.subscribe:false`, which go-sdk still cannot emit",
    ),
    Rule(
        p(r"call\.result\.content\[0\]", "order", ["type", "text"], ["text", "type"]),
        P25,
        'content items are `{"text","type"}` on the wire now; go-sdk\'s order decides, compare as parsed JSON',
    ),
    Rule(
        p(
            r"call\.result",
            "order",
            ["content", "structuredContent", "isError"],
            ["content", "isError", "structuredContent"],
        ),
        P25,
        "single-bank results put `isError` before `structuredContent`; parsed-JSON comparison",
    ),
    Rule(
        p(r"initialize\.result\.instructions", "removed"),
        P25,
        "bank instructions are no longer sent on initialize (see C13)",
    ),
    Rule(
        p(r"http\.id", "changed", "server-error", None),
        P25,
        'transport errors before a session (400 Missing session ID) now carry `"id":null`, not '
        '`"server-error"`',
    ),
    Rule(
        p(r"headers\.content-length", "changed", "105", "95"),
        NONE,
        "follows from the `id` change above",
    ),
    Rule(
        p(r"(initialize|http\[0\])\.result\.serverInfo\.version", "changed", "1.3.0", "1.3.3"),
        NONE,
        "the reference is hindsight-api-slim 1.3.3 since the 1.3.3 catch-up; Go reports its own version",
    ),
    Rule(
        p(r"headers", "order"),
        NONE,
        "response header order is not compared (http.Header)",
    ),
]


def classify(rules: list[Rule], kind: str, path: str, old: Any, new: Any) -> Rule:
    for r in rules:
        if r.match(kind, path, old, new):
            return r
    raise Unclassified(f"{kind} {path}: {cell(old, 120)} -> {cell(new, 120)}")


def replay_section(replay: str) -> list[str]:
    gold = {
        head_key(h)[0]: (head_key(h)[1], b)
        for h, b in blocks(GOLD02.read_bytes().decode("utf-8"))
    }
    got = {head_key(h)[0]: (head_key(h)[1], b) for h, b in blocks(replay)}
    if list(gold) != list(got):
        raise Unclassified(f"block list differs: {sorted(set(gold) ^ set(got))}")
    agg: dict[tuple, list[str]] = {}
    for key, (ghead, gbody) in gold.items():
        nhead, nbody = got[key]
        diffs: list[tuple] = []
        if framing(gbody) != framing(nbody):
            diffs.append(("changed", "framing", framing(gbody), framing(nbody)))
        if ghead is not None or nhead is not None:
            walk(ghead, nhead, "headers", diffs)
        kind = (
            "initialize"
            if key.endswith("initialize")
            else "call"
            if "->" in key and key[0] in "ms"
            else "http"
        )
        walk(body_json(gbody), body_json(nbody), kind, diffs)
        for d in diffs:
            k, path, o, n = d
            path = re.sub(r"^(initialize|call)\[0\]", r"\1", path)
            agg.setdefault(
                (
                    k,
                    path,
                    json.dumps(o, ensure_ascii=False),
                    json.dumps(n, ensure_ascii=False),
                ),
                [],
            ).append(key)
    lines = ["| # | difference | where | label | why |", "|---|---|---|---|---|"]
    bad = []
    for k, path, o, n in agg:
        try:
            classify(REPLAY_RULES, k, path, json.loads(o), json.loads(n))
        except Unclassified as e:
            bad.append(str(e))
    if bad:
        raise Unclassified("\n".join(bad))
    for i, ((k, path, o, n), where) in enumerate(agg.items(), 1):
        r = classify(REPLAY_RULES, k, path, json.loads(o), json.loads(n))
        what = f"{k} `{path}`: {cell(json.loads(o), 120)} → {cell(json.loads(n), 120)}"
        loc = (
            f"{len(where)} blocks"
            if len(where) > 2
            else "; ".join(cell(w, 60) for w in where)
        )
        lines.append(f"| R{i} | {what} | {loc} | {r.label} | {r.why} |")
    if len(lines) == 2:
        lines.append("| — | none | | | |")
    same = [k for k, (h, b) in gold.items() if not any(k in w for w in agg.values())]
    lines.append("")
    lines.append(
        f"Identical apart from the rows above: {len(gold)} blocks compared, "
        f"{len(same)} with no difference at all."
    )
    return lines


@dataclass
class Exchange:
    note: str
    request: str
    req_headers: list[tuple[str, str]]
    req_body: str
    status: int
    headers: list[tuple[str, str]]
    body: str

    def payload(self) -> Any:
        datas = [
            json.loads(x[6:]) for x in self.body.splitlines() if x.startswith("data: ")
        ]
        if datas:
            return datas[0]
        return json.loads(self.body) if self.body.strip().startswith("{") else self.body

    def result(self) -> dict:
        return self.payload().get("result") or {}

    def text(self) -> str:
        return self.result()["content"][0]["text"]

    def is_error(self) -> bool:
        return self.result().get("isError")


def parse_wire(path: Path) -> list[Exchange]:
    raw = path.read_bytes().decode("utf-8")
    parts = re.split(r"(?m)^=== ", raw)
    out: list[Exchange] = []
    pending: dict | None = None
    for part in parts[1:]:
        head, _, rest = part.partition("\n")
        if head.startswith("request"):
            meta, _, body = rest.partition("\n\n")
            lines = meta.split("\n")
            pending = {
                "note": head.partition(": ")[2],
                "request": lines[0],
                "req_headers": [tuple(x.split(": ", 1)) for x in lines[1:] if x],
                "req_body": body.removesuffix("\n"),
            }
        elif head.startswith("response") and pending is not None:
            meta, _, body = rest.partition("\n\n")
            lines = meta.split("\n")
            hdrs = [tuple(x.split(": ", 1)) for x in lines[1:] if ": " in x]
            out.append(
                Exchange(
                    status=int(lines[0]),
                    headers=hdrs,
                    body=body.removesuffix("\n"),
                    **pending,
                )
            )
            pending = None
    return out


class Corpus:
    def __init__(self, out: Path) -> None:
        self.out = out
        self.cache: dict[str, list[Exchange]] = {}

    def case(self, stem: str) -> list[Exchange]:
        if stem not in self.cache:
            self.cache[stem] = parse_wire(self.out / f"{stem}.wire")
        return self.cache[stem]

    def ex(self, stem: str, note: str, nth: int = 0) -> Exchange:
        hits = [e for e in self.case(stem) if e.note == note]
        if len(hits) <= nth:
            raise Unclassified(f"{stem}: no exchange {note!r}")
        return hits[nth]

    def raw(self, stem: str) -> str:
        return (self.out / f"{stem}.wire").read_bytes().decode("utf-8")


def echo_kwargs(e: Exchange) -> dict:
    data = json.loads(e.text())
    if isinstance(data.get("results"), list):
        first = data["results"][0]
        data = json.loads(first["text"]) if "text" in first else first
    elif "operation_id" in data:
        data = data["operation_id"]
    elif str(data.get("text", "")).startswith("{"):
        data = json.loads(data["text"])
    return data.get("kwargs", data)


def claims(c: Corpus) -> list[tuple[str, str, str, Any, str, str]]:
    """(id, 02 section, what, 02 says, label if it differs, why)."""
    init = c.ex("01-initialize", "initialize").payload()["result"]
    raw01 = c.raw("01-initialize")
    sse = raw01.split("\n\nevent: message", 1)[1].split("\n=== ")[0]
    pv = {
        e.note.removeprefix("protocolVersion "): e.payload()
        for e in c.case("02-protocol-versions")
    }
    echoed = [
        v
        for v in (
            "2024-10-07",
            "2024-11-05",
            "2025-03-26",
            "2025-06-18",
            "2025-11-25",
            "2026-07-28",
        )
        if pv[v].get("result", {}).get("protocolVersion") == v
    ]
    hdr_bad = c.ex("03-protocol-header", "header = unsupported version")
    probe = c.ex("07-get-probe", "GET without session")
    leg = {e.note: e for e in c.case("18-auth-legacy")}
    ten = {e.note: e for e in c.case("19-auth-tenant")}
    names = c.raw("10-tools-list-names")
    unknown = {e.note: e for e in c.case("11-unknown-tools")}
    instr = [e for e in c.case("16-instructions") if e.note == "initialize"]
    gate = {e.note: e for e in c.case("12-bank-gate")}
    co = {e.note: e for e in c.case("14-coercion")}
    va = {e.note: e for e in c.case("13-validation")}
    bools = [
        e.note.removeprefix("bool exclude_parents=")
        for e in c.case("14-coercion")
        if e.note.startswith("bool ") and not e.is_error()
    ]
    ints_ok = [
        e.note.removeprefix("int limit=")
        for e in c.case("14-coercion")
        if e.note.startswith("int ") and not e.is_error()
    ]
    errs = {e.note: e for e in c.case("15-tool-errors")}
    lists = [e.payload().get("result") for e in c.case("05-empty-lists")[:3]]
    audit = c.raw("17-audit")
    sess = {e.note: e for e in c.case("06-session-lifecycle")}
    acc = {e.note: e for e in c.case("08-accept")}
    jr = {e.note: e for e in c.case("04-jsonrpc")}
    st = {e.note: e for e in c.case("21-stateless")}
    route = [
        e
        for e in c.case("09-routing")
        if e.status == 404 and e.request.startswith("POST /mcp/b1/extra")
    ]

    def retain_ts(ts: str) -> Any:
        e = co[f"retain {{'content': 'c', 'timestamp': {ts!r}}}"]
        data = json.loads(e.text())
        if data.get("status") == "error":
            return data["message"]
        item = data["operation_id"]["kwargs"]["contents"][0]
        return item.get("event_date", "<no event_date>")

    def budget(note: str) -> Any:
        return echo_kwargs(co[note])["budget"]

    rows = [
        (
            "C1",
            "§1",
            "initialize capabilities (keys)",
            ["experimental", "logging", "prompts", "resources", "tools", "extensions"],
            list(init["capabilities"]),
            P25,
            "go-sdk can now match except `resources.subscribe:false` (P5-D2 narrows)",
        ),
        (
            "C2",
            "§1",
            "SSE framing of a POST response",
            "event: message\\r\\ndata: <json>\\r\\n\\r\\n, no id",
            "event: message\\r\\ndata: <json>\\r\\n\\r\\n, no id"
            if sse.startswith("\r\ndata: ") and "\nid:" not in sse
            else cell(sse[:80]),
            P25,
            "P5-D3 unchanged",
        ),
        (
            "C3",
            "§1",
            "initialize response headers",
            [
                "cache-control",
                "connection",
                "content-type",
                "mcp-session-id",
                "x-accel-buffering",
            ],
            [k for k, _ in c.ex("01-initialize", "initialize").headers],
            P25,
            "header set to emit",
        ),
        (
            "C4",
            "§9 p.5",
            "unknown protocolVersion answered with",
            "2025-11-25",
            pv["2099-01-01"]["result"]["protocolVersion"],
            P25,
            "SupportedProtocolVersions newest",
        ),
        (
            "C5",
            "§9 p.5",
            "client versions echoed by initialize",
            "not probed (mcp 1.30.0)",
            echoed,
            P25,
            (
                "the list for go-sdk `SupportedProtocolVersions`; 2026-07-28 (mcp 2.3.0's modern protocol) is not "
                "negotiated by initialize, it gets 2025-11-25"
            ),
        ),
        (
            "C6",
            "—",
            "unsupported `mcp-protocol-version` header after initialize",
            "not probed",
            f"{hdr_bad.status} {hdr_bad.payload()['error']['code']} {hdr_bad.payload()['error']['message']}",
            P25,
            "mcp 2.3.0 answers 400/-32602 with its own envelope text; go-sdk answers 400 too (text differs: P5-D4)",
        ),
        (
            "C7",
            "§1",
            "GET without session id",
            "200 application/json {}",
            f"{probe.status} {dict(probe.headers).get('content-type')} {probe.body}",
            P25,
            "",
        ),
        (
            "C8",
            "§2",
            "legacy token, header missing / mismatch",
            [
                '{"error": "Authorization header required"}',
                '{"error": "Invalid authentication token"}',
            ],
            [leg["authorization None"].body, leg["authorization 'Bearer wrong'"].body],
            P25,
            "",
        ),
        (
            "C9",
            "§2",
            "legacy token, `bearer` lower-case and `Bearer ` empty (case-sensitive `Bearer ` prefix)",
            [
                '{"error": "Invalid authentication token"}',
                '{"error": "Authorization header required"}',
            ],
            [
                leg["authorization 'bearer tok-legacy'"].body,
                leg["authorization 'Bearer '"].body,
            ],
            P25,
            "`Bearer ` with nothing after it counts as no header",
        ),
        (
            "C10",
            "§2",
            'tenant AuthenticationError → 401 `{"error": str(e)}` + e.headers (json.dumps, ASCII)',
            [
                401,
                'Bearer realm="hindsight"',
                '{"error": "Authentication failed: invalid key \\"bad\\" \\u2014 \\u043d\\u0435\\u0442"}',
            ],
            [
                ten["authorization None"].status,
                {k.lower(): v for k, v in ten["authorization None"].headers}.get(
                    "www-authenticate"
                ),
                ten["authorization 'Bearer bad'"].body,
            ],
            P25,
            "",
        ),
        (
            "C11",
            "§3",
            "renamed tools: callable, never listed",
            "callable, unlisted",
            (
                "callable"
                if not unknown["get_knowledge_base_tree {}"].is_error()
                else "unknown"
            )
            + (", unlisted" if "get_knowledge_base_tree" not in names else ", listed"),
            P25,
            "",
        ),
        (
            "C12",
            "§3/§5",
            "hidden KB tool / multi-only tool on single",
            ["Unknown tool: 'list_knowledge_banks'", "Unknown tool: 'list_banks'"],
            [
                unknown["list_knowledge_banks {}"].text(),
                c.ex("11-unknown-tools", "list_banks {}", 1).text(),
            ],
            P25,
            "",
        ),
        (
            "C13",
            "§5",
            "bank `mcp_server_instructions` on single-bank initialize",
            '"instructions": strip(text) as the last key',
            [("instructions" in e.payload()["result"]) for e in instr],
            P25,
            (
                "sent again since 1.3.3 (f964e8428): `BankServerInstructionsMiddleware` writes the text onto the "
                "initialize result it returns, which mcp 2.3.0 sends. Only the single-bank endpoint, only a non-blank "
                "string, and a failed config lookup sends none. 1.3.0 sent nothing on the freeze (H-ST1)"
            ),
        ),
        (
            "C14",
            "§5 p.3",
            (
                "bank gate uses the session bank, not `bank_id` (retain to `other` from gated; "
                "get_page_tree to `gated` from other)"
            ),
            ["Unknown tool: 'retain'", "allowed"],
            [
                gate["retain {'content': 'c', 'bank_id': 'other'}"].text(),
                "allowed"
                if not gate["get_page_tree {'bank_id': 'gated'}"].is_error()
                else "denied",
            ],
            P25,
            "",
        ),
        (
            "C15",
            "§6 (a)",
            "unknown argument keys dropped",
            "dropped",
            "dropped"
            if not co[
                "retain {'content': 'c', 'tags': '[\"x\"]', 'explanation': 'dropped', "
                "'Content': 'dropped too'}"
            ].is_error()
            else "rejected",
            P24,
            "",
        ),
        (
            "C16",
            "§6 (b)",
            'JSON string → list/dict; `tags="a"` rejected',
            [["a", "b"], True],
            [
                echo_kwargs(co["list_memories {'tags': '[\"a\",\"b\"]'}"])["tags"],
                va["retain {'content': 'c', 'tags': 'a'}"].is_error(),
            ],
            P24,
            "",
        ),
        (
            "C17",
            "§6",
            "int lax: accepted inputs",
            '"7", 7.0, true',
            ints_ok,
            P24,
            (
                'pydantic 2.14 also takes " 7 ", "7.0", "1_000", "-0", false and 2**63 (trimmed); rejects "1e2", '
                '"0x10", Arabic-Indic digits'
            ),
        ),
        (
            "C18",
            "§6",
            "bool lax: accepted inputs",
            "not probed (pydantic docs)",
            bools,
            P24,
            (
                'the accepted set for P5.24 (case-insensitive strings, 0/1 ints and floats); 2, "maybe", "", null, [] '
                "and {} are rejected"
            ),
        ),
        (
            "C19",
            "§6",
            "limits trimmed (1000 / operations 100)",
            [1000, 100],
            [
                echo_kwargs(co["list_tags {'limit': 5000}"])["limit"],
                echo_kwargs(co["list_operations {'limit': 500}"])["limit"],
            ],
            P24,
            "",
        ),
        (
            "C20",
            "§3",
            "search_pages limit clamped to [1,50]",
            [1, 50],
            [
                echo_kwargs(co["search_pages {'query': 'q', 'limit': 0}"]).get("limit"),
                echo_kwargs(co["search_pages {'query': 'q', 'limit': 999}"]).get(
                    "limit"
                ),
            ],
            P26,
            "",
        ),
        (
            "C21",
            "§6",
            "validation error: isError true, pydantic text with version",
            "errors.pydantic.dev/2.14",
            "errors.pydantic.dev/2.14"
            if "errors.pydantic.dev/2.14/" in va["get_memory {}"].text()
            else cell(va["get_memory {}"].text(), 80),
            P24,
            "P5-D9 unchanged",
        ),
        (
            "C22",
            "—",
            "tools/call with non-object arguments / no name",
            "not probed",
            [
                va["get_memory 'not an object'"].payload().get("error"),
                unknown["tools/call without a name"].payload().get("error"),
            ],
            P25,
            "JSON-RPC error -32602 `Invalid request parameters`, not a tool result",
        ),
        (
            "C23",
            "§6",
            "unknown tool text",
            "Unknown tool: 'no_such_tool'",
            unknown["no_such_tool {}"].text(),
            P25,
            "",
        ),
        (
            "C24",
            "§6",
            "tool errors as success payloads with extras",
            [[], [], "", []],
            [
                json.loads(errs["recall {'query': 'boom'}"].text()).get("results"),
                json.loads(errs["list_mental_models {'tags': ['boom']}"].text()).get(
                    "items"
                ),
                json.loads(errs["reflect {'query': 'boom'}"].text()).get("text"),
                json.loads(errs["list_banks {'query': 'boom'}"].text()).get("banks"),
            ],
            P26,
            "",
        ),
        (
            "C25",
            "§6",
            "retain engine error",
            {"status": "error", "message": 'relation "memory_units" does not exist'},
            json.loads(errs["retain {'content': 'boom'}"].text()),
            P26,
            "",
        ),
        (
            "C26",
            "§9 p.4",
            "prompts/list, resources/list, resources/templates/list",
            [{"prompts": []}, {"resources": []}, {"resourceTemplates": []}],
            lists,
            P25,
            "",
        ),
        (
            "C27",
            "§7a",
            (
                "audit `response.result` = repr(ToolResult): content=[TextContent(type='text', text=…, "
                "annotations=None, meta=None)] structured_content=… meta=None is_error=False"
            ),
            "same repr",
            "same repr"
            if "content=[TextContent(type='text', text=" in audit
            and "is_error=False" in audit
            and "annotations=None, meta=None)]" in audit
            else "changed",
            P25,
            "P5-D8 unchanged",
        ),
        (
            "C28",
            "§1",
            "POST without session id after a session exists",
            "400 Bad Request: Missing session ID",
            (
                f"{sess['no session id after initialize elsewhere'].status} "
                f"{sess['no session id after initialize elsewhere'].payload()['error']['message']}"
            ),
            P25,
            "",
        ),
        (
            "C29",
            "§1 p.11",
            "Accept handling",
            "missing or no event-stream → replaced",
            [
                acc["accept None"].status,
                acc["accept 'application/json'"].status,
                acc["accept 'text/event-stream'"].status,
            ],
            P25,
            "`text/event-stream` alone passes the middleware unchanged and the SDK answers 406",
        ),
        (
            "C30",
            "—",
            "missing / wrong Content-Type",
            "not probed",
            [acc["no content-type"].status, acc["no content-type"].body],
            P25,
            "plain-text 400 from the SDK",
        ),
        (
            "C31",
            "—",
            "malformed JSON / batch / unknown method",
            "not probed",
            [
                jr["malformed JSON"].status,
                jr["batch array"].status,
                jr["unknown method"].payload()["error"]["code"],
            ],
            P25,
            "batches are rejected (400 -32602)",
        ),
        (
            "C32",
            "—",
            "DELETE session, then a request",
            "not probed",
            [sess["DELETE session"].status, sess["ping after DELETE"].status],
            P25,
            "",
        ),
        (
            "C33",
            "—",
            "stateless: GET/DELETE with a session id",
            "not probed",
            [st["GET with a session id"].status, st["DELETE with a session id"].status],
            P25,
            "",
        ),
        (
            "C34",
            "—",
            "path with a segment after the bank (`/mcp/b1/extra/`)",
            "not probed",
            [e.status for e in route] or "not 404",
            P25,
            "Starlette 404 `Not Found` (text/plain)",
        ),
        (
            "C35",
            "§3",
            "recall unknown budget → HIGH, reflect unknown → LOW",
            ["<Budget.HIGH>", "<Budget.LOW>"],
            [
                budget("recall {'query': 'q', 'budget': 'bogus'}"),
                budget(
                    "reflect {'query': 'q', 'budget': 'bogus', 'include_based_on': 'true', 'include_trace': 1}"
                ),
            ],
            P26,
            "",
        ),
        (
            "C36",
            "§3",
            "recall `types=None` → list(frozenset) under PYTHONHASHSEED=0",
            "hash-seed order",
            echo_kwargs(co["recall {'query': 'q'}"])["fact_type"],
            P26,
            "the order Go must reproduce",
        ),
        (
            "C37",
            "§3",
            "retain timestamps via fromisoformat",
            {
                "2024-01-15": "naive midnight",
                "20240115T1030": "accepted",
                "bad": "Hindsight error text",
            },
            {
                ts: retain_ts(ts)
                for ts in (
                    "2024-01-15",
                    "20240115T1030",
                    "2024-01-15T10:30:00.123456789+0530",
                    "2024-W03-1",
                    "bad",
                    "0001-01-01T00:00:00Z",
                    "",
                )
            },
            P24,
            "ISO week dates and 9-digit fractions are accepted; an empty string means no timestamp",
        ),
    ]
    out = []
    for cid, sec, what, says, got, label, why in rows:
        same = says == got
        out.append(
            (
                cid,
                sec,
                what,
                says,
                got,
                "matches" if same else label,
                "" if same else why,
            )
        )
    return out


def claims_section(c: Corpus) -> list[str]:
    lines = [
        "| id | 02 | what | 02 says | prod freeze | label | why |",
        "|---|---|---|---|---|---|---|",
    ]
    for cid, sec, what, says, got, label, why in claims(c):
        lines.append(
            f"| {cid} | {sec} | {cell(what)} | {cell(says, 160)} | {cell(got, 240)} | {label} | {why} |"
        )
    return lines


TOOLS_RULES = [
    (
        re.compile(r"tools missing vs 02: .*"),
        NONE,
        (
            "knowledge-bank tools hidden or allowlist applied (P5-D7; "
            "P5.23 embeds each variant)"
        ),
    ),
    (
        re.compile(r"every common tool gains \"title\".*"),
        NONE,
        "P5.23 embeds the prod-freeze catalog verbatim; go-sdk `Tool.Title` carries it",
    ),
    (
        re.compile(r"order of common keys at tool\.\* .*"),
        P25,
        (
            "the prod freeze already orders tool keys like go-sdk (`_meta, annotations, description, inputSchema, name, "
            "outputSchema`): P5-D1 is likely not needed"
        ),
    ),
    (
        re.compile(r"order of common keys at tool\.\*\.annotations .*"),
        P25,
        "annotations in alphabetical order, as go-sdk's `ToolAnnotations` fields",
    ),
    (
        re.compile(r"order of common keys at tool\.\*\.(inputSchema|outputSchema) .*"),
        NONE,
        "schemas are embedded as raw bytes (P5.23)",
    ),
    (
        re.compile(r"initialize\.capabilities\.(experimental|extensions) removed"),
        P25,
        "see R1 / C1",
    ),
    (
        re.compile(
            r"tool\.search_knowledge_bank\.inputSchema\.properties\.enable_reranking removed"
        ),
        NONE,
        "knowledge-bank tool, hidden",
    ),
    (
        re.compile(r"tool\.(retain|recall)\.description: .*"),
        NONE,
        "`MCP_INSTRUCTIONS` suffix, captured in kb-off/instructions (P5.23)",
    ),
    (
        re.compile(
            r"tools new vs 02: search_mental_models, update_document, list_sessions, search_sessions, get_session"
        ),
        NONE,
        "tools added upstream after 1.3.0 (1.3.3 catch-up)",
    ),
    (
        re.compile(r'initialize\.serverInfo\.version: "1\.3\.0" -> "1\.3\.3"'),
        NONE,
        "the reference is 1.3.3 (1.3.3 catch-up)",
    ),
    (
        re.compile(
            r"tool\.(retain|sync_retain)\.inputSchema\.properties\.observation_scopes added: .*"
            r"|tool\.search_pages\.inputSchema\.properties\.min_scores added: .*"
        ),
        NONE,
        "arguments added upstream after 1.3.0 (1.3.3 catch-up)",
    ),
]


def tools_section() -> list[str]:
    agg: dict[str, list[str]] = {}
    section = ""
    for line in VS02_TOOLS.read_text(encoding="utf-8").splitlines():
        if line.startswith("## "):
            section = line[3:].split(":")[0]
        elif line.startswith("  ") and section.startswith("kb-off"):
            text = line.strip()
            key = re.sub(r"\(\d+x\)|\(\d+ tools\)", "(n)", text)
            key = re.sub(r"tools missing vs 02: .*", "tools missing vs 02: …", key)
            key = re.sub(r"(tool\.(retain|recall)\.description): .*", r"\1: …", key)
            agg.setdefault(key, []).append(section)
    lines = [
        "| # | difference (P0.12 `vs-02-goldens.txt`) | variants | label | why |",
        "|---|---|---|---|---|",
    ]
    for i, (key, where) in enumerate(agg.items(), 1):
        for rx, label, why in TOOLS_RULES:
            if rx.fullmatch(key):
                break
        else:
            raise Unclassified(f"tools/list: {key}")
        lines.append(
            f"| T{i} | {cell(key, 200)} | {', '.join(sorted(set(where)))} | {label} | {why} |"
        )
    return lines


UNIT_RULES = {
    "tests/test_mcp_endpoint_routing.py": (
        P25,
        (
            "the tests' own client breaks: mcp 2.3.0's `streamable_http_client` yields two values, the tests unpack "
            "three. Server routing is covered by edge cases 09/18/19 instead; P5.25 does not port these tests"
        ),
    ),
    "tests/test_mcp_server_instructions.py": (
        P25,
        (
            "same client break; the behaviour they assert (bank instructions on initialize) is absent on the "
            "freeze anyway (C13). P5.25 does not port them; system-test 114 goes out of scope"
        ),
    ),
}


def unit_section() -> list[str]:
    groups: dict[tuple[str, str, str], int] = {}
    summary = ""
    for line in UNIT_FAIL.read_text(encoding="utf-8").splitlines():
        if line.startswith("# collected "):
            summary = line[2:]
        if line.startswith("#") or not line.strip():
            continue
        status, test, msg = line.split("\t")
        if status == "skipped":
            continue
        key = (test.split("::")[0], status, msg)
        groups[key] = groups.get(key, 0) + 1
    lines = [
        f"`testdata/mcp/unit-prodfreeze-fail.txt`: {summary}.",
        "",
        "| # | file | status | message | tests | label | why |",
        "|---|---|---|---|---|---|---|",
    ]
    for i, ((f, status, msg), n) in enumerate(sorted(groups.items()), 1):
        if f not in UNIT_RULES:
            raise Unclassified(f"unit failures in {f}: {msg}")
        label, why = UNIT_RULES[f]
        lines.append(
            f"| U{i} | `{f}` | {status} | {cell(msg, 160)} | {n} | {label} | {why} |"
        )
    return lines


HEADER = """# MCP on the production freeze vs research note 02 (P5.0b)

Generated by `tools/mcpcapture/edge_cases.py`; do not edit.

* Production freeze: hindsight-api-slim 1.3.3, fastmcp 4.2.6, mcp 2.3.0, pydantic 2.14.4 (`.venv-ref`, 17 F1),
  `HINDSIGHT_API_ENABLE_KB=false`.
* Note 02: fastmcp 3.4.11, mcp 1.30.0 on `reference/` at 47831d5 (`docs/research/02-mcp-goldens/`).
* Labels: "changes P5.24" (argument decoding), "changes P5.25" (server, transport, middleware), "changes P5.26"
  (tool handlers and result encoding), "no effect", "matches" (02 holds on the prod freeze). P5.24–P5.28 take
  their expectations from `testdata/mcp/kb-off/edge-cases/` and this file, not from note 02.
"""


def render(out: Path) -> str:
    replay = (out / "02-replay.sse.txt").read_bytes().decode("utf-8")
    parts = [
        HEADER,
        "## 1. Note 02's own corpus re-run (`02-replay.sse.txt` vs `calls-edge-cases.sse.txt`)\n",
        *replay_section(replay),
        "",
        "## 2. Claims of note 02 checked on the edge-case corpus\n",
        *claims_section(Corpus(out)),
        "",
        "## 3. tools/list and initialize per variant\n",
        *tools_section(),
        "",
        "## 4. api-slim MCP unit tests (47831d5) on the freeze\n",
        *unit_section(),
        "",
    ]
    return "\n".join(parts)


def write_diff(out: Path) -> None:
    (out / "prodfreeze-diff.md").write_text(render(out), encoding="utf-8")
