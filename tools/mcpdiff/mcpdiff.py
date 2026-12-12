"""Plays testdata/mcp/calls.yaml through the Python MCP client (prod freeze, mcp 2.3.0) against two
servers and compares every answer (plan P5.29). Started by scripts/p5/mcpdiff.sh under hsrun pair:

    .venv-ref/bin/python tools/mcpdiff/mcpdiff.py --corpus testdata/mcp/calls.yaml --mode multi --out DIR

--mode multi uses /mcp/ with a bank_id argument, --mode single one session per /mcp/<bank>/. Both servers get
the same call at the same frozen clock time. Compared: isError, the content list with its texts byte for
byte, structuredContent, and tools/list per session. Generated ids (UUIDs, mm-/kp-/kf- hex) need only map
one to one between the sides over the whole run. After the calls both databases are dumped with hsdump and
compared, work queues included; --audit also compares the audit_log rows except response.result.
Writes DIR/summary.json and DIR/calls.jsonl; exit 1 on any difference or coverage gap.
"""

from __future__ import annotations

import argparse
import asyncio
import json
import os
import re
import subprocess
import sys
from contextlib import AsyncExitStack
from datetime import datetime, timedelta
from importlib.metadata import version
from pathlib import Path
from typing import Any

import asyncpg
import httpx2
import yaml
from mcp import ClientSession
from mcp.client.streamable_http import streamable_http_client

ROOT = Path(__file__).resolve().parents[2]
PIN = {"mcp": "2.3.0", "fastmcp": "4.2.6"}
DEFAULT_BANK = "p1-docs"
# Tools of the bank-id endpoint whose bank is not the session's.
NO_BANK_ARG = {"list_banks", "create_bank"}
MULTI_ONLY = {"list_banks", "create_bank", "get_bank_stats"}
OUTCOMES = ("ok", "notfound", "invalid", "engine")
ID_RX = re.compile(r"(?:mm|kp|kf)-[0-9a-f]{32}|[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}")
# A refused argument object: pydantic's text on one side, the port's on the other (P5-D9, P5-DV-12).
REFUSED_RX = re.compile(r"\d+ validation errors? for call\[")
NOT_FOUND_RX = re.compile(r"not found|not_found")


class Ids:
    """The one-to-one map between the generated ids of the two sides."""

    def __init__(self) -> None:
        self.ab: dict[str, str] = {}
        self.ba: dict[str, str] = {}

    def same(self, a: str, b: str) -> bool:
        if ID_RX.split(a) != ID_RX.split(b):
            return False
        ab, ba = {}, {}
        for x, y in zip(ID_RX.findall(a), ID_RX.findall(b), strict=True):
            if self.ab.get(x, ab.setdefault(x, y)) != y or self.ba.get(y, ba.setdefault(y, x)) != x:
                return False
        self.ab.update(ab)
        self.ba.update(ba)
        return True


class Side:
    def __init__(self, kind: str, url: str, db: str, stack: AsyncExitStack) -> None:
        self.kind, self.url, self.db, self.stack = kind, url.rstrip("/"), db, stack
        self.sessions: dict[tuple[str, str | None], ClientSession] = {}
        self.vars: dict[str, str] = {}

    async def session(self, path: str, header_bank: str | None) -> ClientSession:
        key = (path, header_bank)
        if key not in self.sessions:
            headers = {"X-Bank-Id": header_bank} if header_bank else {}
            http = await self.stack.enter_async_context(httpx2.AsyncClient(headers=headers, timeout=120))
            streams = await self.stack.enter_async_context(
                streamable_http_client(f"{self.url}{path}", http_client=http)
            )
            s = await self.stack.enter_async_context(ClientSession(streams[0], streams[1]))
            await s.initialize()
            self.sessions[key] = s
        return self.sessions[key]


def substitute(v: Any, values: dict[str, str]) -> Any:
    if isinstance(v, str):
        return re.sub(r"\$\{(\w+)\}", lambda m: values[m.group(1)], v)
    if isinstance(v, list):
        return [substitute(x, values) for x in v]
    if isinstance(v, dict):
        return {k: substitute(x, values) for k, x in v.items()}
    return v


def dig(v: Any, path: str) -> Any:
    for part in path.split("."):
        v = v[int(part)] if isinstance(v, list) else v[part]
    return v


def plan(corpus: dict[str, Any], mode: str) -> list[dict[str, Any]]:
    """The corpus calls, with the generated ones ahead of the calls that delete seeded state."""
    gen: list[dict[str, Any]] = []
    for tool, args in corpus["invalid"].items():
        gen.append({"id": f"invalid:{tool}", "tool": tool, "args": args, "raw_bank": "bank_id" in args, "text": "refused", "why": "P5-D9"})
    for tool, args in corpus["minimal"].items():
        if tool in NO_BANK_ARG:
            continue
        gen.append({"id": f"knowledge:{tool}", "tool": tool, "args": args, "bank": "mc-kb"})
        call = {"id": f"nobank:{tool}", "tool": tool, "args": args, "bank": f"mc-none-{tool.replace('_', '-')}"}
        if tool in ("update_memory", "invalidate_memory"):
            call["pending"] = "P5-DV-20: waits for P2.30b"
        gen.append(call)
    out = []
    for c in [*gen, *corpus["calls"]]:
        if c.get("mode", mode) != mode or (mode == "single" and c["tool"] in MULTI_ONLY):
            continue
        if mode == "single" and "bank_id" in c["args"] and c["id"].startswith("invalid:"):
            continue
        out.append(c)
    ids = [c["id"] for c in out]
    if len(ids) != len(set(ids)):
        raise SystemExit(f"duplicate call ids: {sorted({i for i in ids if ids.count(i) > 1})}")
    return out


async def play(side: Side, call: dict[str, Any], mode: str) -> dict[str, Any]:
    bank = call.get("bank", DEFAULT_BANK)
    args = substitute(call["args"], side.vars)
    if mode == "single":
        session = await side.session(f"/mcp/{bank}/", None)
    else:
        session = await side.session("/mcp/", bank if call.get("session_bank") else None)
        if not call.get("session_bank") and not call.get("raw_bank") and call["tool"] not in NO_BANK_ARG:
            args = {**args, "bank_id": bank}
    r = await session.call_tool(call["tool"], args)
    return r.model_dump(by_alias=True, mode="json", exclude_none=True)


def payload(result: dict[str, Any]) -> Any:
    """The result object: structuredContent, else the text when it is JSON."""
    if "structuredContent" in result:
        return result["structuredContent"]
    try:
        return json.loads(result["content"][0]["text"])
    except (ValueError, LookupError):
        return None


def failed(result: dict[str, Any]) -> bool:
    p = payload(result)
    return isinstance(p, dict) and ("error" in p or p.get("status") == "error")


def outcome(result: dict[str, Any]) -> str:
    if result.get("isError"):
        return "invalid" if REFUSED_RX.match(result["content"][0]["text"]) else "engine"
    p = payload(result)
    if isinstance(p, dict) and p.get("status") == "not_found":
        return "notfound"
    if failed(result):
        return "notfound" if NOT_FOUND_RX.search(json.dumps(p)) else "engine"
    return "ok"


def untie(result: dict[str, Any], ties: dict[str, str]) -> str:
    """The result object with runs of equal ties["by"] in ties["list"] put in content order, ids blanked."""
    p = payload(result)
    rows = p[ties["list"]]
    key = lambda r: (r[ties["by"]], ID_RX.sub("<id>", json.dumps(r)))  # noqa: E731
    if [r[ties["by"]] for r in rows] != sorted((r[ties["by"]] for r in rows), reverse=True):
        raise SystemExit(f"{ties['list']} is not sorted by {ties['by']}")
    return json.dumps({**p, ties["list"]: sorted(rows, key=key, reverse=True)}, ensure_ascii=False)


def compare(call: dict[str, Any], a: dict[str, Any], b: dict[str, Any], ids: Ids) -> str | None:
    if bool(a.get("isError")) != bool(b.get("isError")):
        return "isError differs"
    rule = call.get("text")
    refused = all(r.get("isError") and REFUSED_RX.match(r["content"][0]["text"]) for r in (a, b))
    if rule == "refused" and not refused:
        return "the arguments were not refused on both sides"
    if refused:
        return None
    if rule == "error-key":
        if not (failed(a) and failed(b)):
            return "no error payload on both sides"
        return None if set(payload(a)) == set(payload(b)) else "error payload keys differ"
    if [(c["type"], set(c)) for c in a["content"]] != [(c["type"], set(c)) for c in b["content"]]:
        return "content shape differs"
    for x, y in zip(a["content"], b["content"], strict=True):
        x, y = x.get("text", ""), y.get("text", "")
        for rx in call.get("mask", []):
            x, y = re.sub(rx, "<masked>", x), re.sub(rx, "<masked>", y)
        if not ids.same(x, y):
            if call.get("ties") and ids.same(untie(a, call["ties"]), untie(b, call["ties"])):
                return None
            return "text differs"
    if ("structuredContent" in a) != ("structuredContent" in b):
        return "structuredContent on one side only"
    if "structuredContent" in a:
        x, y = (json.dumps(r["structuredContent"], sort_keys=True, ensure_ascii=False) for r in (a, b))
        for rx in call.get("mask", []):
            x, y = re.sub(rx, "<masked>", x), re.sub(rx, "<masked>", y)
        if x != y and not ids.same(x, y):
            return "structuredContent differs"
    return None


def write_clock(path: str, t: datetime) -> None:
    tmp = f"{path}.mcpdiff"
    Path(tmp).write_text(t.strftime("%Y-%m-%d %H:%M:%S") + "\n")
    os.replace(tmp, path)


async def audit_rows(db: str) -> list[dict[str, Any]]:
    conn = await asyncpg.connect(db)
    try:
        rows = await conn.fetch("SELECT * FROM audit_log ORDER BY started_at, action, bank_id, request::text")
    finally:
        await conn.close()
    out = []
    for r in rows:
        d = {k: v for k, v in dict(r).items() if k != "id"}
        for k in ("request", "response", "metadata"):
            if isinstance(d.get(k), str):
                d[k] = json.loads(d[k])
        if isinstance(d.get("response"), dict) and "result" in d["response"]:
            d["response"]["result"] = "<P5-DV-11>"
        out.append(json.loads(json.dumps(d, default=str, sort_keys=True)))
    return out


def dump_state(out: Path, sides: list[Side], t0: str) -> str | None:
    """hsdump of both databases, the undrained work queues compared as rows; None when equal."""
    hsdump = Path(os.environ["HS_BIN_DIR"]) / "hsdump"
    tables = out / "tables.yaml"
    policy = (ROOT / "harness/dump/tables.yaml").read_text()
    tables.write_text(re.sub(r"\{policy: drained-empty, reason: [^}]*\}", "{policy: exact}", policy))
    dirs = []
    for side, name in zip(sides, "ab", strict=True):
        d = out / f"dump-{name}"
        subprocess.run([hsdump, "dump", "--db", side.db, "--t0", t0, "--out", d, "--tables", tables], check=True)
        dirs.append(d)
    r = subprocess.run([hsdump, "diff", "--tables", tables, *dirs], capture_output=True, text=True)
    (out / "dump-diff.txt").write_text(r.stdout + r.stderr)
    return None if r.returncode == 0 else (r.stdout + r.stderr)[:6000]


async def main() -> int:
    ap = argparse.ArgumentParser()
    ap.add_argument("--corpus", required=True, type=Path)
    ap.add_argument("--mode", required=True, choices=["multi", "single"])
    ap.add_argument("--out", required=True, type=Path)
    ap.add_argument("--audit", action="store_true")
    ap.add_argument("--only", default="", help="comma-separated tools or call ids; skips the coverage and state checks")
    a = ap.parse_args()
    got = {k: version(k) for k in PIN}
    if got != PIN:
        raise SystemExit(f"not the production freeze: {got} != {PIN}")
    a.out.mkdir(parents=True, exist_ok=True)
    corpus = yaml.safe_load(a.corpus.read_text())
    calls = plan(corpus, a.mode)
    only = {x for x in a.only.split(",") if x}
    if only:
        calls = [c for c in calls if c["tool"] in only or c["id"] in only]

    env = os.environ
    # One stack for both sides: the sessions' cancel scopes must close in reverse order of opening.
    stack = AsyncExitStack()
    sides = [Side(env[f"HSRUN_{n}_KIND"], env[f"HSRUN_{n}_URL"], env[f"HSRUN_{n}_DATABASE_URL"], stack) for n in "AB"]
    for s in sides:
        conn = await asyncpg.connect(s.db)
        for sql in corpus["setup_sql"]:
            await conn.execute(sql)
        await conn.close()

    t0 = datetime.strptime(env["HSRUN_T0"], "%Y-%m-%d %H:%M:%S")
    ids, diffs, pending = Ids(), [], []
    coverage: dict[str, dict[str, int]] = {}
    log = (a.out / "calls.jsonl").open("w", encoding="utf-8")
    played = 0
    async with stack:
        for n, call in enumerate(calls, 1):
            if call.get("pending"):
                pending.append({"id": call["id"], "why": call["pending"]})
                continue
            write_clock(env["HSRUN_CLOCK_FILE"], t0 + timedelta(seconds=n))
            res = [await play(s, call, a.mode) for s in sides]
            played += 1
            why = compare(call, *res, ids)
            got_outcome = outcome(res[0])
            coverage.setdefault(call["tool"], {}).setdefault(got_outcome, 0)
            coverage[call["tool"]][got_outcome] += 1
            log.write(json.dumps({"id": call["id"], "tool": call["tool"], "outcome": got_outcome, "diff": why,
                                  "a": res[0], "b": res[1]}, ensure_ascii=False) + "\n")
            if why:
                diffs.append({"id": call["id"], "tool": call["tool"], "why": why})
                print(f"DIFF {a.mode} {call['id']} ({call['tool']}): {why}")
                for s, r in zip(sides, res, strict=True):
                    print(f"  {s.kind}: {json.dumps(r, ensure_ascii=False)[:1500]}")
            for name, path in call.get("capture", {}).items():
                for s, r in zip(sides, res, strict=True):
                    s.vars[name] = dig(payload(r), path)
        for key in sorted(sides[0].sessions, key=str):
            lists = [(await s.sessions[key].list_tools()).model_dump(by_alias=True, mode="json") for s in sides]
            if lists[0] != lists[1]:
                diffs.append({"id": f"tools/list {key}", "tool": "", "why": "tools/list differs"})
        sessions = len(sides[0].sessions)
    log.close()

    gaps = []
    state = None
    if not only:
        for tool in corpus["minimal"].keys() | corpus["invalid"].keys():
            if a.mode == "single" and tool in MULTI_ONLY:
                continue
            na = {o.partition("@")[0] for o in corpus["na"].get(tool, {}) if o.partition("@")[2] in ("", a.mode)}
            waits = any(c.get("pending") and c["tool"] == tool for c in calls)
            gaps += [f"{tool}: no {o} call" for o in OUTCOMES
                     if not coverage.get(tool, {}).get(o) and o not in na and not waits]
            gaps += [f"{tool}: {o} is marked na but happened" for o in na if coverage.get(tool, {}).get(o)]
        state = dump_state(a.out, sides, t0.strftime("%Y-%m-%dT%H:%M:%SZ"))
        if state:
            diffs.append({"id": "hsdump", "tool": "", "why": "database state differs"})
            print(f"DIFF {a.mode} database state:\n{state}")
    audit = None
    if a.audit:
        # Audit rows are written in the background after the answer.
        for _ in range(50):
            rows = [await audit_rows(s.db) for s in sides]
            if len(rows[0]) == len(rows[1]):
                break
            await asyncio.sleep(0.1)
        audit = len(rows[0])
        if audit == 0:
            diffs.append({"id": "audit_log", "tool": "", "why": "no rows"})
        if len(rows[0]) != len(rows[1]):
            diffs.append({"id": "audit_log", "tool": "", "why": f"{len(rows[0])} and {len(rows[1])} rows"})
        for x, y in zip(*rows, strict=False):
            if not ids.same(json.dumps(x, sort_keys=True), json.dumps(y, sort_keys=True)):
                diffs.append({"id": f"audit_log {x['action']}", "tool": x["action"], "why": "row differs"})
                print(f"DIFF audit\n  {sides[0].kind}: {x}\n  {sides[1].kind}: {y}")

    summary = {"mode": a.mode, "servers": [s.kind for s in sides], "audit": a.audit, "calls": played, "sessions": sessions,
               "differences": diffs, "coverage_gaps": sorted(gaps), "pending": pending, "audit_rows": audit,
               "excluded_texts": {c["id"]: c["why"] for c in calls if c.get("text")},
               "coverage": {k: coverage[k] for k in sorted(coverage)}, "ok": not diffs and not gaps}
    (a.out / "summary.json").write_text(json.dumps(summary, indent=1, ensure_ascii=False) + "\n")
    for g in sorted(gaps):
        print(f"GAP {a.mode} {g}")
    print(f"mcpdiff {a.mode}{' audit' if a.audit else ''} ({','.join(s.kind for s in sides)}): {played} calls, {sessions} sessions, "
          f"{len(diffs)} differences, {len(gaps)} coverage gaps, {len(pending)} pending"
          + (f", {audit} audit rows" if a.audit else ""))
    return 0 if summary["ok"] else 1


if __name__ == "__main__":
    sys.exit(asyncio.run(main()))
