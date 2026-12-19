"""Seeds and random-input generators for the phase-5 oracle functions (ns_p5, plan P5.2).

`generators()` maps each function to gen(rng) -> args: Unicode text, `\\r`, `\\x1c`, U+2028,
fences, tables, empty sections, mistyped ids and off-schema shapes. Every value is plain JSON
without lone surrogates (H-7). `seeds()` is fixed: hand-written cases with their expected class,
then generated cases from a per-function fixed seed, expected class taken from Python itself.
"""

import json
import random

UUIDS = [
    "3f2c1a9e-8b7d-4c6e-9a1b-2d3e4f5a6b7c",
    "0a1b2c3d-4e5f-4a6b-8c7d-9e0f1a2b3c4d",
    "DEADBEEF-0000-4000-8000-0000000000AA",
    "11111111-2222-4333-8444-555555555555",
    "aaaaaaaa-bbbb-4ccc-8ddd-eeeeeeeeeeee",
]
ALIASES = ["f1", "f2", "f3", "o1", "o2", "p1", "c1", "c3", "f12", "x1"]
WORDS = [
    "alpha", "beta", "the", "Привет", "мир", "日本語", "中文", "naïve", "café", "é", "Straße", "İstanbul",
    "👨‍👩‍👧", "🧠", "{x}", "{{y}}", "`code`", "**bold**", "_it_", "a|b", "\t", " ", "﻿",
    "​", "'q'", '"dq"', "back\\slash", "tra64-v1-c2-ui1", "o1-preview", "src/c2/x", "c2.example",
    "admin@f5-1", "[o1]", "(f2)", "f1.", "o1:", "2024.", "<b>", "&amp;", "\x00", "\x07", "\x7f", "Σσς",
]
SEPS = ["\n"] * 8 + ["\r\n", "\r", " ", " ", "\x1c", "\x1d", "\x1e", "\x85", "\v", "\f"]
TOOL_NAMES = ["recall", "search_observations", "search_mental_models", "expand", "done", "get_mental_model"]
FACT_TYPES = ["world", "experience", "observation", "opinion", "mental-models", "directives"]
TAGS_MATCH = ["any", "all", "any_strict", "all_strict", "exact"]
TAGS = ["user:dan", "user:kate", "project:x", "type:note", "type:", "Тег", "a", "b"]
DATES = [
    "2026-03-07T12:00:00.123456+00:00", "2026-03-07T12:00:00Z", "2026-03-07 12:00", "2026-03-07T23:59:59+05:45",
    "2026-03-07T00:30:00-03:00", "2026-03-07T12:00", "0001-01-01T00:00:00", "2026-13-40T99:99", "2026-03-07",
    "not a date", "1999-12-31T23:59:59.5+0100",
]
OUTCOMES = [
    "content_written", "content_unchanged", "content_preserved_no_new_facts", "refresh_failed_empty_candidate",
    "refresh_failed_delta_not_applied", "refresh_failed_structured_output", "refresh_failed_candidate_rejected",
    "refresh_failed_error", "bogus_outcome",
]
FAILURES = [
    "empty_candidate", "structured_doc_unreadable", "delta_ops_failed", "delta_ops_all_skipped", "delta_not_applied",
    "structured_output_failed", "candidate_rejected", "retrieval_failed", "no_answer", "unexpected_error",
    "no_baseline_content", "source_query_changed", "grounding_gone", "bogus",
]


def text(r, lo=0, hi=8):
    pool = WORDS + UUIDS + ALIASES
    return " ".join(r.choice(pool) for _ in range(r.randint(lo, hi)))


def ident(r):
    return r.choice(UUIDS + ALIASES + ["id-" + str(r.randint(0, 9)), r.choice(UUIDS).upper(), ""])


def md_line(r):
    k = r.randint(0, 14)
    if k == 0:
        return "#" * r.randint(1, 7) + r.choice([" ", "  ", "\t", ""]) + text(r, 0, 4) + r.choice(["", " ", " #"])
    if k == 1:
        return r.choice(["```", "~~~", "```python", "  ```", "````", "~~"])
    if k == 2:
        return "| " + " | ".join(text(r, 0, 2) for _ in range(r.randint(1, 3))) + r.choice([" |", ""])
    if k == 3:
        return r.choice(["|---|---|", "| :-- | --: |", "---|---", "|-|"])
    if k == 4:
        return r.choice(["- ", "* ", "+ ", "1. ", "2) ", "> "]) + text(r, 0, 4)
    if k in (5, 6):
        return r.choice(["", "   ", "\t"])
    return text(r, 1, 6)


def markdown(r, hi=14):
    lines = [md_line(r) for _ in range(r.randint(0, hi))]
    out = ""
    for i, line in enumerate(lines):
        out += line + (r.choice(SEPS) if i < len(lines) - 1 else r.choice(["", "\n"]))
    return out


def block_id(r):
    return r.choice(["b" + "".join(r.choice("0123456789abcdef") for _ in range(8)), "b1234abcd", "b1234abcd-2", "x"])


def document(r):
    sections = []
    for i in range(r.randint(0, 4)):
        sid = r.choice(["preamble", "overview", "history", "section", "section-2", f"s{i}", "Overview"])
        level = r.choice([1, 2, 2, 3, 6] + ([0, 7] if r.random() < 0.05 else []))
        blocks = [{"id": block_id(r), "text": markdown(r, 4) if r.random() < 0.3 else text(r, 0, 8)} for _ in range(r.randint(0, 3))]
        sections.append({"id": sid, "heading": r.choice(["", text(r, 1, 3), "Overview", "## Kept hashes"]), "level": level, "blocks": blocks})
    return {"version": r.choice([2, 2, 2, 1]), "sections": sections}


def _sec_ref(r, doc):
    ids = [s["id"] for s in doc["sections"]] + [s["heading"] for s in doc["sections"]]
    return r.choice(ids + ["missing", "", "Overview", "overview"]) if ids else r.choice(["missing", "preamble"])


def _blk_ref(r, doc):
    ids = [b["id"] for s in doc["sections"] for b in s["blocks"]]
    return r.choice(ids + ["b00000000", "", "unknown"]) if ids else "b00000000"


def delta_op(r, doc):
    kind = r.choice(["append_block", "insert_block", "replace_block", "remove_block", "add_section", "remove_section",
                     "replace_section_blocks", "rename_section", "bogus_op"])
    body = lambda: r.choice([text(r, 0, 6), markdown(r, 5), "", "| a | b |", "| 1 | 2 |\n| 3 | 4 |", "### Sub\n\nx"])  # noqa: E731
    op = {"op": kind}
    if kind in ("append_block", "insert_block", "replace_block", "remove_block", "remove_section", "replace_section_blocks", "rename_section"):
        op["section_id"] = _sec_ref(r, doc)
    if kind in ("replace_block", "remove_block"):
        op["block_id"] = _blk_ref(r, doc)
    if kind == "insert_block":
        op["after_block_id"] = r.choice([None, _blk_ref(r, doc)])
    if kind in ("append_block", "insert_block", "replace_block"):
        op["text"] = body()
    if kind == "add_section":
        op["heading"] = r.choice([text(r, 1, 3), "History", ""])
        if r.random() < 0.6:
            op["level"] = r.choice([1, 2, 3, 6, 9, "2"])
        op["blocks"] = [r.choice([body(), {"id": "b1", "text": body()}]) for _ in range(r.randint(0, 2))]
        if r.random() < 0.6:
            op["after_section_id"] = r.choice([None, _sec_ref(r, doc)])
        if r.random() < 0.3:
            op["new_id"] = r.choice([None, "new-sec", "overview"])
    if kind == "replace_section_blocks":
        op["blocks"] = [r.choice([body(), {"id": "b2", "text": body()}, 5]) for _ in range(r.randint(0, 3))]
    if kind == "rename_section":
        op["new_heading"] = r.choice([text(r, 1, 3), ""])
    if r.random() < 0.08:
        op[r.choice(["explanation", "block_id", "id"])] = r.choice([None, "x"])
    if r.random() < 0.05 and len(op) > 1:
        op.pop(r.choice([k for k in op if k != "op"]))
    return op


def delta_raw(r, doc):
    ops = [delta_op(r, doc) for _ in range(r.randint(0, 4))]
    k = r.randint(0, 9)
    if k == 0:
        return ops
    if k == 1:
        return {"operations": ops, **({"op": "append_block"} if r.random() < 0.5 else {})}
    if k == 2:
        return r.choice([None, 5, True, "", "   "])
    s = json.dumps({"operations": ops} if r.random() < 0.8 else ops, ensure_ascii=r.random() < 0.5)
    if k == 3:
        return "Here you go:\n```json\n" + s + "\n```\ntrailing {junk}"
    if k == 4:
        return s[: r.randint(0, len(s))]
    if k == 5:
        return "prefix " + s + " suffix }"
    return s


def tool(r, name=None):
    name = name or r.choice(TOOL_NAMES)
    props = {}
    for p in r.sample(["query", "reason", "tags", "metadata", "max_tokens", "answer", "memory_ids", "observation_ids",
                       "mental_model_ids", "markdown", "answer_found"], r.randint(0, 5)):
        kind = r.choice(["string", "array", "object", "integer", "boolean", "anyof"])
        if kind == "array":
            props[p] = {"type": "array", "items": {"type": "string"}, "description": text(r, 0, 3)}
        elif kind == "object":
            props[p] = {"type": "object", "properties": {"k": {"type": "string"}}} if r.random() < 0.5 else {"type": "object"}
        elif kind == "anyof":
            props[p] = {"anyOf": [{"type": r.choice(["array", "object", "string"])}, {"type": "null"}]}
        else:
            props[p] = {"type": kind, "description": text(r, 0, 4)}
    fn = {"name": name, "description": r.choice(["", text(r, 1, 5) + ". " + text(r, 1, 5) + ".", "Search memories. Use it first."])}
    if r.random() < 0.9:
        fn["parameters"] = {"type": "object", "properties": props, "required": r.sample(sorted(props), r.randint(0, len(props)))}
    return {"type": "function", "function": fn} if r.random() < 0.9 else fn


def tools(r):
    names = r.sample(TOOL_NAMES, r.randint(1, 4))
    return [tool(r, n) for n in names]


def choice(r, ts):
    m = r.choice(["auto", "required", "named", "named", "named"])
    if m == "named":
        name = r.choice([t.get("function", t)["name"] for t in ts] + ["nope", " done"])
        return {"mode": m, "function_name": name}
    return {"mode": m} if r.random() < 0.95 else {"mode": m, "function_name": "x"}


def jvalue(r, depth=0):
    k = r.randint(0, 7 if depth < 2 else 4)
    if k == 0:
        return None
    if k == 1:
        return r.choice([True, False])
    if k == 2:
        return r.choice([0, -3, 7, 2**40, 1.5, -0.0, 1e20])
    if k in (3, 4):
        return text(r, 0, 4)
    if k == 5:
        return [jvalue(r, depth + 1) for _ in range(r.randint(0, 3))]
    return {r.choice(["a", "query", "reason", "tags", "k", "ü"]): jvalue(r, depth + 1) for _ in range(r.randint(0, 3))}


def reply_content(r, ts):
    name = r.choice([t.get("function", t)["name"] for t in ts] + ["nope"])
    args = {k: jvalue(r) for k in r.sample(["query", "reason", "tags", "answer", "x"], r.randint(0, 3))}
    k = r.randint(0, 7)
    if k == 0:
        return json.dumps({"call": {"name": name, "arguments": args}})
    if k == 1:
        return json.dumps(args)
    if k == 2:
        return json.dumps({name: args})
    if k == 3:
        return json.dumps({"call": {"name": name, "arguments": json.dumps(args)}})
    if k == 4:
        return json.dumps({"call": {"name": name, "answer": "x"}})
    if k == 5:
        return r.choice(["", "not json", '{"call": {"name": "recall", "arguments": {"query": "cut'])
    if k == 6:
        return json.dumps({"call": {"arguments": args}})
    return json.dumps([args])


def messages(r):
    out = []
    if r.random() < 0.7:
        out.append({"role": "system", "content": text(r, 0, 6)})
    for _ in range(r.randint(0, 5)):
        k = r.randint(0, 4)
        if k == 0:
            out.append({"role": "user", "content": text(r, 0, 6)})
        elif k == 1:
            out.append({"role": "user", "content": [{"type": "text", "text": text(r, 0, 4)}, {"type": "image_url", "image_url": {"url": "x"}}]})
        elif k == 2:
            calls = [{"id": f"call_{i}", "type": "function", "function": {"name": r.choice(TOOL_NAMES),
                      "arguments": r.choice([json.dumps({"query": text(r, 0, 3)}), "{bad", {"query": "q"}])}} for i in range(r.randint(1, 2))]
            out.append({"role": "assistant", "content": r.choice([None, "", text(r, 0, 3)]), "tool_calls": calls})
        elif k == 3:
            msg = {"role": "tool", "tool_call_id": r.choice(["call_0", "call_1", "zz"]), "content": r.choice([None, text(r, 0, 8)])}
            if r.random() < 0.3:
                msg["name"] = r.choice(TOOL_NAMES)
            out.append(msg)
        else:
            out.append({"role": "assistant", "content": text(r, 0, 6), "extra": 1})
    return out


def item(r, with_dates=True):
    it = {"id": r.choice(UUIDS + ["plain-id", 42]), "text": text(r, 0, 6)}
    if r.random() < 0.6:
        it[r.choice(["fact_type", "type"])] = r.choice(FACT_TYPES)
    if with_dates:
        for f in r.sample(["mentioned_at", "occurred_start", "occurred_end", "updated_at", "created_at"], r.randint(0, 3)):
            it[f] = r.choice(DATES + [None, 5])
        if "occurred_start" in it and r.random() < 0.4:
            it["occurred_end"] = it["occurred_start"]
    if r.random() < 0.3:
        it["source_fact_ids"] = [r.choice(UUIDS) for _ in range(r.randint(0, 3))]
    if r.random() < 0.2:
        it["content"] = text(r, 0, 5)
    return it


def tool_output(r):
    k = r.randint(0, 9)
    if k == 0:
        return {"error": text(r, 1, 4)}
    if k == 1:
        return r.choice([None, "text", [1, 2]])
    out = {}
    for key in r.sample(["memories", "observations", "mental_models", "chunks", "source_facts", "count", "results", "note"], r.randint(1, 4)):
        if key in ("memories", "observations", "mental_models", "results"):
            out[key] = [item(r) if r.random() < 0.95 else "x" for _ in range(r.randint(0, 4))]
        elif key == "chunks":
            out[key] = {r.choice(UUIDS) + f":{i}": {"chunk_index": i, "chunk_text": text(r, 0, 5), "truncated": r.choice([True, False]),
                        "created_at": r.choice(DATES)} for i in range(r.randint(0, 2))}
        elif key == "source_facts":
            out[key] = {r.choice(UUIDS): item(r) for _ in range(r.randint(0, 2))}
        elif key == "count":
            out[key] = r.randint(0, 9)
        else:
            out[key] = jvalue(r)
    return out


def tag_group(r, depth=0):
    k = r.randint(0, 9 if depth < 2 else 5)
    if k <= 5:
        g = {"tags": r.sample(TAGS, r.randint(0, 3))}
        if r.random() < 0.7:
            g["match"] = r.choice(TAGS_MATCH)
        return g
    if k == 6:
        return {"and": [tag_group(r, depth + 1) for _ in range(r.randint(1, 3))]}
    if k == 7:
        return {"or": [tag_group(r, depth + 1) for _ in range(r.randint(1, 3))]}
    if k == 8:
        return {"not": tag_group(r, depth + 1)}
    return {"bogus": 1}


def trigger(r):
    if r.random() < 0.1:
        return None
    t = {}
    for key in r.sample(["mode", "fact_types", "exclude_mental_models", "refresh_after_consolidation", "refresh_cron", "tags_match",
                         "tag_groups", "scope_tag_groups", "min_refresh_interval_seconds", "max_tokens"], r.randint(0, 5)):
        if key == "mode":
            t[key] = r.choice(["delta", "full", None])
        elif key == "fact_types":
            t[key] = r.sample(FACT_TYPES[:4], r.randint(0, 3)) if r.random() < 0.9 else None
        elif key in ("exclude_mental_models", "refresh_after_consolidation"):
            t[key] = r.choice([True, False, None])
        elif key == "refresh_cron":
            t[key] = r.choice(["0 * * * *", "", None])
        elif key == "tags_match":
            t[key] = r.choice(TAGS_MATCH + ["", None])
        elif key in ("tag_groups", "scope_tag_groups"):
            t[key] = [tag_group(r) for _ in range(r.randint(0, 2))] if r.random() < 0.9 else None
        elif key == "min_refresh_interval_seconds":
            t[key] = r.choice([0, 30, -5, "45", "abc", 2.7, None, [1]])
        else:
            t[key] = r.choice([1024, None])
    return t


def trace_entry(r):
    tool_name = r.choice(["recall", "expand", "search_observations", "search_mental_models", "get_mental_model", "done"])
    out = tool_output(r) if r.random() < 0.6 else {}
    if tool_name == "recall" and r.random() < 0.8:
        out = {"memories": [dict(item(r, False), fact_type=r.choice(FACT_TYPES[:3])) if r.random() < 0.9 else {"text": "no id"}
                            for _ in range(r.randint(0, 4))]}
    if tool_name == "expand" and r.random() < 0.8:
        out = {"results": [{"memory": {"id": r.choice(UUIDS), "type": r.choice(FACT_TYPES[:3]), "text": text(r, 0, 3)}} if r.random() < 0.8
                           else {"error": "not found"} for _ in range(r.randint(0, 3))]}
    if not isinstance(out, dict):
        out = {}
    return {"tool": tool_name, "reason": r.choice([None, text(r, 0, 3)]), "input": {"query": text(r, 0, 3)}, "output": out,
            "duration_ms": r.randint(0, 5000), "iteration": r.randint(0, 5), "started_at_ms": r.randint(0, 2**41)}


def mm_row(r):
    mm = {"id": r.choice(UUIDS + ["page-1"]), "name": r.choice([None, text(r, 0, 4), "true", "- x", "2026-01-01"]),
          "source_query": r.choice([None, "", text(r, 0, 6), 'say "hi"\nnext\r']), "tags": r.choice([None, r.sample(TAGS, r.randint(0, 4))]),
          "content": r.choice([None, "", "   ", markdown(r, 6)])}
    for f in ("last_refreshed_at", "created_at"):
        if r.random() < 0.6:
            mm[f] = r.choice([None, r.choice(DATES), {"$datetime": "2026-03-07T12:00:00+00:00"}])
    return mm


def page_rows(r):
    n = r.randint(0, 7)
    ids = [f"n{i}" for i in range(n)]
    rows = []
    for i in ids:
        rows.append({"id": i, "kind": r.choice(["page", "page", "folder"]), "parent_id": r.choice([None, None] + ids + ["ghost"]),
                     "mm_tags": r.choice([None, r.sample(TAGS, r.randint(0, 3))]), "name": r.choice([None, text(r, 0, 2), "a", "B"]),
                     "sort_order": r.choice([None, 0, 1, 2, -1])})
    return rows


def schema_node(r, depth=0):
    t = r.choice(["string", "integer", "number", "boolean", "array", "object"] if depth < 2 else ["string", "integer", "boolean"])
    node = {"type": t}
    if r.random() < 0.5:
        node["description"] = text(r, 0, 4)
    if t == "array" and r.random() < 0.8:
        node["items"] = schema_node(r, depth + 1)
    if t == "object" and r.random() < 0.7:
        node["properties"] = {f"p{i}": schema_node(r, depth + 1) for i in range(r.randint(0, 3))}
    if r.random() < 0.05:
        del node["type"]
    return node


def _gen_present(r):
    ops = []
    for _ in range(r.randint(1, 6)):
        k = r.randint(0, 9)
        if k <= 3:
            ops.append({"op": "present", "output": tool_output(r)})
        elif k == 4:
            ops.append({"op": "resolve", "value": r.choice([r.choice(ALIASES), [r.choice(ALIASES), "q"],
                        {"query": "f1", "answer": "see f1 and o1-preview", "markdown": ["c1", {"x": "p1."}], "memory_ids": ["f1", "f9"], "reason": "f1"}])})
        elif k == 5:
            ops.append({"op": "resolve_text", "text": text(r, 0, 10)})
        elif k == 6:
            ops.append({"op": "drop_unseen_ids", "text": text(r, 0, 10)})
        elif k == 7:
            ops.append({"op": "see", "text": text(r, 0, 6)})
        elif k == 8:
            ops.append({"op": "aliases", "prefix": r.choice("fopcx")})
        else:
            ops.append({"op": "alias", "raw_id": r.choice(UUIDS), "prefix": r.choice("fopc")})
    return {"tz": r.choice([None, "utc", "zone:Europe/Berlin", "fixed:+05:45", "zone:America/St_Johns"]), "ops": ops}


def _gen_history(r):
    hist = []
    for _ in range(r.randint(0, 4)):
        out = tool_output(r) if r.random() < 0.5 else {"memories": [item(r) for _ in range(r.randint(0, 40))]}
        if r.random() < 0.3 and isinstance(out, dict):
            out["chunks"] = {f"k{i}": text(r, 20, 60) for i in range(r.randint(0, 8))}
        if r.random() < 0.1:
            out = {"document": text(r, 300, 600)}
        hist.append({"tool": r.choice(TOOL_NAMES), "output": out})
    return {"context_history": hist, "max_context_tokens": r.choice([0, 100, 1000, 1280, 2000, 4000, 20000])}


def _gen_build_content(r):
    a = {"content": r.choice(["", "   ", "\n\t", text(r, 1, 8)]), "context": text(r, 0, 3)}
    for key in ("timestamp", "tags", "metadata", "document_id", "strategy", "update_mode"):
        if r.random() < 0.5:
            if key == "timestamp":
                a[key] = r.choice(DATES + ["", "20240115T1030", "0001-01-01T00:00:00Z", "1900-01-01"])
            elif key == "tags":
                a[key] = r.choice([r.sample(TAGS, 2), '["a", "b"]', "plain", "[1, 2]", '{"k": 1}', "[bad"])
            elif key == "metadata":
                a[key] = {"k": text(r, 0, 2)}
            else:
                a[key] = r.choice([None, text(r, 0, 2), "replace", "append"])
    return a


def _gen_tolerant(r):
    props = {}
    for p in r.sample(["tags", "metadata", "query", "ids", "limit", "obj"], r.randint(0, 5)):
        props[p] = r.choice([{"type": "array"}, {"type": "object"}, {"type": "string"}, {"type": "integer"},
                             {"anyOf": [{"type": "array"}, {"type": "null"}]}, {"oneOf": [{"type": "null"}, {"type": "object"}]}, {}])
    args = {}
    for p in r.sample(list(props) + ["explanation", "reasoning"], r.randint(0, len(props) + 1)):
        args[p] = r.choice(['["a", "b"]', '{"k": "v"}', "[bad", "a", 5, ["x"], {"k": 1}, "null", "[]", "{}", "1"])
    return {"parameters": {"type": "object", "properties": props}, "arguments": args}


def _gen_structured(r):
    props = {f"f{i}": schema_node(r) for i in range(r.randint(0, 4))}
    schema = {"type": "object", "properties": props, "required": r.sample(sorted(props), r.randint(0, len(props)))}
    reply = r.choice([{k: jvalue(r) for k in props}, json.dumps({k: "v" for k in props}), "not json", [1],
                      {"$raise": {"cls": "RuntimeError", "msg": "boom"}}, {}])
    a = {"answer": text(r, 0, 12), "response_schema": schema, "reply": reply}
    if r.random() < 0.5:
        a["max_tokens"] = r.choice([None, 256, 4096])
    return a


def _gen_correction(r):
    rejected = [{"index": i, "op": delta_op(r, document(r)), "error": text(r, 1, 6)} for i in range(r.randint(0, 3))]
    return {"error": {"cls": r.choice(["ValueError", "TypeError", "Exception"]), "msg": text(r, 0, 8)}, "rejected": rejected}


def _gen_unreachable(r):
    doc = document(r)
    skipped = []
    for _ in range(r.randint(0, 4)):
        e = delta_op(r, doc)
        e.pop("text", None)
        e.pop("blocks", None)
        e["reason"] = r.choice(["unknown section_id: x", "unknown block_id: b1", "block_id b1 belongs to section a, not b", "block text is empty"])
        skipped.append(e)
    return {"skipped": skipped, "document": doc, "any_applied": r.choice([True, False])}


def _based_on(r):
    if r.random() < 0.05:
        return None
    return {ft: [r.choice([{"id": r.choice(UUIDS + ["", None]), "text": text(r, 0, 3)}, "bad", {"text": "no id"}]) for _ in range(r.randint(0, 3))]
            if r.random() < 0.95 else "notalist" for ft in r.sample(FACT_TYPES, r.randint(0, 4))}


def _gen_drop_text(r):
    ids = r.sample(UUIDS, r.randint(1, 3))
    parts = []
    for _ in range(r.randint(0, 10)):
        k = r.randint(0, 9)
        i = r.choice(ids + UUIDS)
        i = i.upper() if r.random() < 0.2 else i
        parts.append([f"[{i}]", f"({i})", f"[{i}, {r.choice(UUIDS)}]", f"[{r.choice(UUIDS)}; {i}]", f"[A]({'/m/' + i})", f"`{i}`",
                      i, f"- {i}", f"1. {i}", f"\n> {i}\n", r.choice(SEPS)][k] if k < 10 else text(r, 0, 3))
        parts.append(r.choice([" ", "", ". ", "\n", "x", "-", text(r, 0, 3)]))
    return {"text": "".join(parts), "drop_ids": ids}


def _gen_page_document(r):
    return {"mm": mm_row(r), "notice_when_empty": r.choice([True, False])}


def _gen_index(r):
    nodes = []
    for n in page_rows(r):
        node = {"id": n["id"], "kind": n["kind"], "name": n["name"] or "untitled", "parent_id": n["parent_id"]}
        if r.random() < 0.6:
            node["sort_order"] = r.choice([0, 1, 2, -1])
        if r.random() < 0.5:
            node[r.choice(["source_query", "description"])] = r.choice(["", text(r, 0, 4)])
        nodes.append(node)
    return {"nodes": nodes}


def _gen_log(r):
    hist = [{"previous_content": r.choice([None, "", markdown(r, 4)]), "changed_at": r.choice([None, r.choice(DATES)]),
             "previous_reflect_response": None} for _ in range(r.randint(0, 3))]
    return {"mm": mm_row(r), "history": hist}


def _gen_refresh_model(r):
    dt = lambda: r.choice([None, {"$datetime": r.choice(["2026-03-07T12:00:00+00:00", "2026-03-07T12:00:00.5+05:45", "2026-03-07T12:00:00"])}])
    retraction = {"fact_ids": r.sample(UUIDS, r.randint(0, 2)), "fact_texts": [text(r, 0, 3)], "applied": r.random() < 0.5,
                  "deferred_reason": r.choice([None, text(r, 0, 3)])}
    tool_call = {"tool": r.choice(TOOL_NAMES), "reason": r.choice([None, text(r, 0, 3)]), "input": {"query": text(r, 0, 2)},
                 "output": r.choice([None, {"memories": []}]), "updated_at": dt(), "result_count": r.choice([None, 0, 3]),
                 "duration_ms": r.randint(0, 9), "iteration": r.randint(0, 3), "started_at_ms": r.choice([0, 1765000000000])}
    trace = {"recorded_at": dt(), "effective_mode": r.choice(["full", "delta", "bogus"]), "outcome": r.choice(OUTCOMES[:5]),
             "tool_calls": [tool_call], "retraction": r.choice([None, retraction]), "warnings": [text(r, 0, 3)]}
    cls, value = r.choice([
        ("RefreshMentalModelOperationDetails", {"outcome": r.choice(OUTCOMES), "failure_reason": r.choice(FAILURES + [None])}),
        ("MentalModelRefreshScope", {"tags": r.choice([None, r.sample(TAGS, 2)]), "tags_match": r.choice(TAGS_MATCH),
                                     "tag_groups": r.choice([None, [tag_group(r)]]), "exclude_mental_models": r.random() < 0.5}),
        ("MentalModelRefreshWindow", {"created_after": dt(), "created_before": {"$datetime": "2026-03-07T12:00:00+00:00"}, "watermark": dt()}),
        ("MentalModelFactCounts", {"retrieved": {"world": r.randint(0, 5)}, "used": {}}),
        ("MentalModelDeltaOperations", {"applied": [{"op": "append_block"}], "skipped": []}),
        ("MentalModelRetraction", retraction),
        ("MentalModelTraceToolCall", tool_call),
        ("MentalModelRefreshTrace", trace),
    ])
    return {"cls": cls, "value": value}


def _gen_store_rrf(r):
    mids = r.sample(UUIDS, r.randint(0, 5))
    rows = [{"id": f"p{i}", "mental_model_id": r.choice(UUIDS)} for i in range(r.randint(0, 6))]
    return {"matches": mids, "rows": rows, "limit": r.randint(0, 6)}


def _doc_and(r, key, fn):
    d = document(r)
    return {"document": d, key: fn(r, d)}


def _gen_tool_dict(r):
    d = item(r)
    for k in r.sample(["scores", "chunk_id", "document_id", "context", "tags", "metadata", "entities", "proof_count"], r.randint(0, 5)):
        d[k] = r.choice([None, "", [], {}, 0, False, text(r, 0, 4), "x" * r.choice([199, 200, 201, 250]), ["a"], {"k": "v"}])
    return d


def generators():
    g = {
        "reflect.tvs_response_schema": lambda r: (lambda ts: {"tools": ts, "tool_choice": choice(r, ts)})(tools(r)),
        "reflect.tvs_turn_request": lambda r: (lambda ts: {"tools": ts, "tool_choice": choice(r, ts), "as_call": r.choice([True, False])})(tools(r)),
        "reflect.tvs_calls_from_reply": lambda r: (lambda ts: {"content": reply_content(r, ts), "tools": ts, "tool_choice": choice(r, ts)})(tools(r)),
        "reflect.tvs_reply_violation": lambda r: (lambda ts: {"content": reply_content(r, ts), "tools": ts, "tool_choice": choice(r, ts)})(tools(r)),
        "reflect.tvs_native_call_reply": lambda r: {"schema_format": r.random() < 0.85, "tool_calls": [
            {"function": {"name": r.choice(TOOL_NAMES + [""]), "arguments": r.choice([json.dumps({"query": text(r, 0, 3)}), {"query": "q"}, "{bad", None])}}
            for _ in range(r.randint(0, 2))]},
        "reflect.tvs_as_text_messages": lambda r: {"messages": messages(r), "tools": tools(r), "keep_parts": r.choice([True, False])},
        "reflect.tvs_with_cached_turn_request": lambda r: {"messages": messages(r) or [{"role": "system", "content": "s"}], "request": text(r, 0, 5)},
        "reflect.compact_timestamp": lambda r: {"value": r.choice(DATES + [None, 5, "2026-03-07T12:00:00.123+0530", "2026-03-07 12:00:59Z"]),
                                                "tz": r.choice([None, "utc", "zone:Europe/Berlin", "fixed:-03:30", "zone:Asia/Kathmandu"])},
        "reflect.present": _gen_present,
        "reflect.present_steps": _gen_present,
        "reflect.prune_nulls": lambda r: {"d": _gen_tool_dict(r)},
        "reflect.drop_unread_fields": lambda r: {"d": _gen_tool_dict(r)},
        "reflect.resolve_tool_arg_ceiling": lambda r: {"remaining": r.choice([None, 0, 999, 1000, 5000, 16000, 64000, 10**7, -50]), "concurrent": r.choice([0, 1, 2, 3, 7, -1])},
        "reflect.with_cited_handles": lambda r: {"tools": tools(r) + [tool(r, "done")], "counts": {p: r.randint(0, 3) for p in r.sample("fopc", r.randint(0, 4))}},
        "reflect.count_messages_tokens": lambda r: {"messages": messages(r)},
        "reflect.is_context_overflow_error": lambda r: {"cls": r.choice(list(["Exception", "ValueError", "RuntimeError", "TimeoutError"])),
                                                        "message": r.choice(["", text(r, 0, 4), "Error: CONTEXT_LENGTH_EXCEEDED", "maximum context length is 8192",
                                                                             "Prompt Is Too Long", "RESOURCE_EXHAUSTED", "too many tokens!", "İnput is too long"])},
        "reflect.split_context_history": _gen_history,
        "reflect.structured_output": _gen_structured,
        "doc.slugify_heading": lambda r: {"heading": text(r, 0, 4)},
        "doc.make_unique_id": lambda r: {"base": r.choice(["section", "overview", "a-2", ""]), "existing": r.sample(["section", "section-2", "section-3", "overview", "a-2", "a-2-2"], r.randint(0, 5))},
        "doc.make_block_id": lambda r: (lambda t: {"text": t, "existing": r.choice([[], [], ["b" + "0" * 8]])})(text(r, 0, 4)),
        "doc.normalize_block_text": lambda r: {"text": markdown(r, 6)},
        "doc.render_section": lambda r: {"section": (document(r)["sections"] or [{"id": "s", "heading": "", "blocks": []}])[0]},
        "doc.render_document": lambda r: {"document": document(r)},
        "doc.split_markdown": lambda r: {"markdown": markdown(r)},
        "doc.promote_embedded_headings": lambda r: {"document": document(r), "reserved_ids": [block_id(r) for _ in range(r.randint(0, 3))]},
        "doc.document_from_sections": lambda r: {"payload": r.choice([
            {"sections": [{"heading": r.choice([None, "", "## H", text(r, 1, 3)]), "level": r.choice([None, 0, 2, 9, "x"]),
                           "blocks": r.choice([[markdown(r, 4), {"text": "obj"}], markdown(r, 6), [text(r, 0, 4)], None, 5])} for _ in range(r.randint(0, 3))]},
            {"sections": "bad"}, {}, {"sections": [5]}])},
        "doc.canonical_document": lambda r: {"markdown": markdown(r)},
        "doc.structured_document_from_stored": lambda r: {"stored": r.choice([None, {}, document(r), {"version": 1, "sections": []}, {"version": 2, "sections": "bad"}]), "markdown": markdown(r, 6)},
        "doc.model_dump_json": lambda r: r.choice([{"document": document(r)}, {"markdown": markdown(r)}]),
        "doc.delta_operation_list_schema": lambda r: {},
        "doc.parse_delta_operation_list": lambda r: {"raw": delta_raw(r, document(r))},
        "doc.delta_rejected": lambda r: {"raw": delta_raw(r, document(r))},
        "doc.delta_correction": lambda r: (lambda d: {"raw": delta_raw(r, d), "document": d if r.random() < 0.8 else None})(document(r)),
        "doc.correction_prompt": _gen_correction,
        "doc.unreachable_correction_prompt": _gen_unreachable,
        "doc.apply_operations": lambda r: _doc_and(r, "operations", lambda r, d: [o for o in (delta_op(r, d) for _ in range(r.randint(0, 5))) if o["op"] != "bogus_op" or r.random() < 0.1]),
        "doc.based_on_fact_ids": lambda r: {"based_on": _based_on(r)},
        "doc.partition_retracted": lambda r: {"based_on": _based_on(r), "live_ids": r.sample(UUIDS, r.randint(0, 5))},
        "doc.prune_based_on": lambda r: {"based_on": _based_on(r), "drop_ids": r.sample(UUIDS, r.randint(0, 3))},
        "doc.drop_ids_from_text": _gen_drop_text,
        "doc.drop_inline_citations": lambda r: (lambda t: {"document": {"version": 2, "sections": [{"id": "s", "heading": "H", "level": 2,
                                                "blocks": [{"id": "b1", "text": t["text"]}, {"id": "b2", "text": UUIDS[0]}]}]}, "drop_ids": t["drop_ids"] + [UUIDS[0]]})(_gen_drop_text(r)),
        "mm.merge_trigger": lambda r: dict({"trigger": trigger(r)}, **({"base": trigger(r)} if r.random() < 0.6 else {})),
        "mm.resolve_refresh_tag_filtering": lambda r: {"model_tags": r.choice([None, [], r.sample(TAGS, 2)]), "trigger": trigger(r) or {}},
        "mm.scope_mental_model_trigger": lambda r: {"trigger": trigger(r), "tag_scope": r.choice([None, [], [tag_group(r) for _ in range(r.randint(1, 2))]])},
        "mm.mental_model_stale_scope": lambda r: {"key": "mm-1", "tags": r.choice([None, [], r.sample(TAGS, 2)]),
                                                  "trigger": r.choice([trigger(r), json.dumps(trigger(r)), "{bad"]),
                                                  "last_memory_seen_at": r.choice([None, "2026-03-07T12:00:00+00:00", "2026-03-07T12:00:00"]),
                                                  "last_refreshed_at": r.choice([None, "2026-01-01T00:00:00+01:00"])},
        "mm.count_retrieved_facts": lambda r: {"tool_trace": [trace_entry(r) for _ in range(r.randint(0, 4))]},
        "mm.summarize_refresh_tool_calls": lambda r: {"tool_trace": [trace_entry(r) for _ in range(r.randint(0, 4))],
                                                      "created_after": r.choice([None, "2026-03-07T12:00:00+00:00"])},
        "mm.operation_details": lambda r: {"operation_type": r.choice(["refresh_mental_model", "retain", "consolidation"]),
                                           "result_metadata": {k: v for k, v in (("outcome", r.choice(OUTCOMES + [None])), ("failure_reason", r.choice(FAILURES + [None]))) if r.random() < 0.85}},
        "mm.delta_failure_reason": lambda r: {"fallback": r.choice(FAILURES + [None])},
        "mm.scope_watermark": lambda r: {k: r.choice([None, "2026-03-07T12:00:00+00:00", "2026-03-07T13:00:00+01:00", "2026-03-07T12:00:00.000001+00:00", "2026-01-01T00:00:00-05:00"]) for k in ("newest", "current", "floor")},
        "mm.resolve_min_refresh_interval": lambda r: {"trigger": r.choice([trigger(r), json.dumps(trigger(r)), "{bad"]),
                                                      "bank_config": r.choice([{}, {"mental_model_min_refresh_interval_seconds": r.choice([0, 60, "30", "x", None, -4, 1.9])}])},
        "mm.refresh_due_at": lambda r: {"last": r.choice(["2026-12-01T00:00:00+00:00", "2026-12-01T10:20:30.000123+00:00", "9999-12-31T23:59:59+00:00"]),
                                        "interval": r.choice([1, 3600, 10**10, 2 * 10**11, 3 * 10**11, 86399999999999, 86400000000000, 10**15])},
        "difflib.unified_diff_text": lambda r: (lambda cur: {"current": cur, "preview": r.choice([cur, markdown(r), cur + "\n" + markdown(r, 2)])})(markdown(r)),
        "mm.refresh_model_dump": _gen_refresh_model,
        "pages.page_type": lambda r: {"tags": r.choice([None, r.sample(TAGS + ["type: doc ", "type:a", "type:b"], r.randint(0, 5))])},
        "pages.frontmatter": lambda r: {"mm": mm_row(r)},
        "pages.render_frontmatter": lambda r: {"fm": {k: r.choice([None, [], [text(r, 0, 2)], text(r, 0, 3), 5, True, 'a"b\\c\nd\re']) for k in r.sample(["id", "type", "title", "tags", "x"], r.randint(0, 5))}},
        "pages.render_document": _gen_page_document,
        "pages.page_filename": lambda r: {"page_id": r.choice(UUIDS + ["", "a/b"])},
        "pages.render_index": _gen_index,
        "pages.render_log": _gen_log,
        "pages.page_snippet": lambda r: {"content": r.choice([None, "", "  \n", markdown(r, 30), "é" * 400])},
        "pages.page_index_text": lambda r: {"name": r.choice([None, text(r, 0, 3)]), "content": r.choice([None, markdown(r, 4)])},
        "pages.store_rrf": _gen_store_rrf,
        "pages.page_rows_in_tag_scope": lambda r: {"rows": page_rows(r), "tag_scope": [tag_group(r) for _ in range(r.randint(1, 2))]},
        "pages.prune_page_rows": lambda r: {"rows": page_rows(r), "tag_filter": {k: v for k, v in (("tags", r.choice([None, r.sample(TAGS, 2)])),
                                            ("tags_match", r.choice(TAGS_MATCH)), ("tag_groups", r.choice([None, [tag_group(r)]]))) if r.random() < 0.7}},
        "pages.page_tree_sort": lambda r: {"rows": page_rows(r)},
        "pages.score_float": lambda r: {"score": r.choice([None, "1.00000000000000000000", "0.98387096774193548387", "0.4959349593495934959350"])},
        "mcp.build_content_dict": _gen_build_content,
        "mcp.tolerant_arguments": _gen_tolerant,
    }
    return g


# Hand-written cases: (fn, args, expected class).
_DOC = {"version": 2, "sections": [
    {"id": "preamble", "heading": "", "level": 2, "blocks": [{"id": "b11111111", "text": "Intro."}]},
    {"id": "overview", "heading": "Overview", "level": 2, "blocks": [{"id": "b22222222", "text": "| a | b |\n|---|---|\n| 1 | 2 |"},
                                                                    {"id": "b33333333", "text": "Said by " + UUIDS[0] + "."}]},
]}
_TOOLS = [{"type": "function", "function": {"name": "recall", "description": "Search memories. Then more.",
                                             "parameters": {"type": "object", "properties": {"reason": {"type": "string"}, "query": {"type": "string"},
                                                                                             "tags": {"type": "array", "items": {"type": "string"}}},
                                                            "required": ["reason", "query"]}}},
          {"type": "function", "function": {"name": "done", "description": "Finish.",
                                             "parameters": {"type": "object", "properties": {"answer": {"type": "string"},
                                                                                             "memory_ids": {"type": "array", "items": {"type": "string"}},
                                                                                             "observation_ids": {"type": "array", "items": {"type": "string"}}},
                                                            "required": ["answer"]}}}]

HAND = [
    ("reflect.tvs_response_schema", {"tools": _TOOLS, "tool_choice": {"mode": "named", "function_name": "recall"}}, "ok"),
    ("reflect.tvs_response_schema", {"tools": _TOOLS, "tool_choice": {"mode": "required"}}, "ok"),
    ("reflect.tvs_response_schema", {"tools": _TOOLS, "tool_choice": {"mode": "named", "function_name": "nope"}}, "ValueError"),
    ("reflect.tvs_response_schema", {"tools": _TOOLS, "tool_choice": {"mode": "named", "function_name": " recall"}}, "ValueError"),
    ("reflect.tvs_turn_request", {"tools": _TOOLS, "tool_choice": {"mode": "named", "function_name": "recall"}, "as_call": True}, "ok"),
    ("reflect.tvs_calls_from_reply", {"content": '{"done": {"answer": "x", "memory_ids": null}}', "tools": _TOOLS,
                                      "tool_choice": {"mode": "named", "function_name": "done"}}, "ok"),
    ("reflect.tvs_reply_violation", {"content": '{"call": {"name": "done", "answer": "x"}}', "tools": _TOOLS, "tool_choice": {"mode": "auto"}}, "ok"),
    ("reflect.tvs_native_call_reply", {"tool_calls": [{"function": {"name": "recall", "arguments": '{"query": "ü"}'}}]}, "ok"),
    ("reflect.compact_timestamp", {"value": "2026-03-07T12:00:00.123+00:00", "tz": "zone:Europe/Berlin"}, "ok"),
    ("reflect.compact_timestamp", {"value": "2026-13-07T12:00", "tz": "utc"}, "ValueError"),
    ("reflect.present", {"ops": [{"op": "present", "output": {"memories": [{"id": UUIDS[0], "text": "t", "occurred_start": "2026-03-07T12:00:00Z",
                                                                             "occurred_end": "2026-03-07T12:00:00Z"}], "count": 1}},
                                 {"op": "present", "output": {"memories": [{"id": UUIDS[0], "text": "t"}]}},
                                 {"op": "resolve_text", "text": "see f1, f1-x and tra64-v1-c2-ui1"},
                                 {"op": "drop_unseen_ids", "text": UUIDS[0] + " " + UUIDS[1]}]}, "ok"),
    ("reflect.present", {"ops": [{"op": "fly"}]}, "OracleArgError"),
    ("reflect.resolve_tool_arg_ceiling", {"remaining": None, "concurrent": 3}, "ok"),
    ("reflect.with_cited_handles", {"tools": _TOOLS, "counts": {"f": 2}}, "ok"),
    ("reflect.count_messages_tokens", {"messages": [{"role": "user", "content": "Привет"}]}, "ok"),
    ("reflect.is_context_overflow_error", {"message": "This model's maximum context length is 8192 tokens"}, "ok"),
    ("reflect.split_context_history", {"context_history": [{"tool": "recall", "output": {"memories": [{"id": str(i), "text": "word " * 120} for i in range(40)]}}],
                                       "max_context_tokens": 1000}, "ok"),
    ("reflect.structured_output", {"answer": "Kate likes tea.", "response_schema": {"type": "object", "properties": {
        "who": {"type": "string", "description": "Person"}, "likes": {"type": "array", "items": {"type": "object", "properties": {"what": {"type": "string"}}}}},
        "required": ["who"]}, "reply": {"who": "Kate", "likes": [{"what": "tea"}]}}, "ok"),
    ("reflect.structured_output", {"answer": "x", "response_schema": {"type": "object", "properties": {}}, "reply": {}}, "ok"),
    ("doc.split_markdown", {"markdown": "pre\r\n# A text\x1cmore\n```\n# not\n```\n\n## B  \n\n| a |\n|---|"}, "ok"),
    ("doc.document_from_sections", {"payload": {"sections": [{"heading": "H", "blocks": [{"text": "obj"}]}]}}, "DocumentSectionsInvalidError"),
    ("doc.parse_delta_operation_list", {"raw": '{"operations": [], "op": "append_block"}'}, "ValueError"),
    ("doc.parse_delta_operation_list", {"raw": [{"op": "append_block", "section_id": "overview"}]}, "DeltaOperationsInvalidError"),
    ("doc.parse_delta_operation_list", {"raw": "{not json"}, "DeltaOperationsInvalidError"),
    ("doc.parse_delta_operation_list", {"raw": "not json at all"}, "JSONDecodeError"),
    ("doc.parse_delta_operation_list", {"raw": 5}, "TypeError"),
    ("doc.delta_rejected", {"raw": [{"op": "append_block", "section_id": "overview", "text": "x", "why": 1}, {"op": "nope"}]}, "ok"),
    ("doc.delta_correction", {"raw": {"operations": [{"op": "replace_block", "section_id": "overview", "block_id": "b2222222", "text": "x"}]}, "document": _DOC}, "ok"),
    ("doc.apply_operations", {"document": _DOC, "operations": [
        {"op": "append_block", "section_id": "overview", "text": "| 3 | 4 |"},
        {"op": "add_section", "heading": "New", "blocks": ["a", {"id": "z", "text": "b"}], "after_section_id": "Overview"},
        {"op": "add_section", "heading": "Next", "after_section_id": "New"},
        {"op": "replace_block", "section_id": "preamble", "block_id": "b22222222", "text": "x"},
        {"op": "insert_block", "section_id": "overview", "after_block_id": None, "text": "### Sub\n\nunder"}]}, "ok"),
    ("doc.apply_operations", {"document": _DOC, "operations": [{"op": "bogus"}]}, "ValidationError"),
    ("doc.drop_ids_from_text", {"text": "A [x](/m/" + UUIDS[0] + ") [" + UUIDS[1] + ", " + UUIDS[0].upper() + "]\n- " + UUIDS[0] + "\n1. kept",
                                "drop_ids": [UUIDS[0]]}, "ok"),
    ("mm.merge_trigger", {"trigger": {"refresh_cron": "0 * * * *", "refresh_after_consolidation": True}}, "ValueError"),
    ("mm.merge_trigger", {"trigger": {"refresh_cron": "0 * * * *"}}, "ok"),
    ("mm.resolve_refresh_tag_filtering", {"model_tags": ["a"], "trigger": {"scope_tag_groups": [{"tags": ["user:dan"]}]}}, "ok"),
    ("mm.resolve_refresh_tag_filtering", {"model_tags": None, "trigger": {"tag_groups": [{"bogus": 1}]}}, "ValidationError"),
    ("mm.mental_model_stale_scope", {"key": "k", "tags": ["a"], "trigger": '{"fact_types": ["world"]}', "last_memory_seen_at": None,
                                     "last_refreshed_at": "2026-01-01T00:00:00"}, "ok"),
    ("mm.operation_details", {"operation_type": "refresh_mental_model", "result_metadata": {"outcome": "bogus"}}, "ok"),
    ("mm.resolve_min_refresh_interval", {"trigger": '{"min_refresh_interval_seconds": "45"}', "bank_config": {}}, "ok"),
    ("pages.render_document", {"mm": {"id": "p", "name": 'A "b"', "tags": ["type:note", "x"], "content": "",
                                      "last_refreshed_at": {"$datetime": "2026-03-07T12:00:00+00:00"}}, "notice_when_empty": True}, "ok"),
    ("pages.render_index", {"nodes": [{"id": "f", "kind": "folder", "name": "F", "parent_id": None},
                                      {"id": "p", "kind": "page", "name": "P", "parent_id": "f", "source_query": "q"}]}, "ok"),
    ("pages.page_snippet", {"content": None}, "ok"),
    ("pages.page_tree_sort", {"rows": [{"name": "b", "sort_order": None}, {"name": None, "sort_order": 0}, {"name": "a", "sort_order": 0}]}, "ok"),
    ("mcp.build_content_dict", {"content": "x", "context": "c", "timestamp": "2024-01-15", "tags": '["a", "b"]'}, "ok"),
    ("mcp.build_content_dict", {"content": "  ", "context": "c"}, "ok"),
    ("mcp.tolerant_arguments", {"parameters": {"properties": {"tags": {"anyOf": [{"type": "array"}, {"type": "null"}]}, "metadata": {"type": "object"}}},
                                "arguments": {"tags": '["a","b"]', "metadata": '{"k":"v"}', "explanation": "x"}}, "ok"),
]

GENERATED_PER_FN = 4


def seeds():
    import logging

    import oracle_fns

    out = list(HAND)
    logging.disable(logging.CRITICAL)
    try:
        for name, gen in sorted(generators().items()):
            rng = random.Random("p5-seed:" + name)
            for _ in range(GENERATED_PER_FN):
                args = json.loads(json.dumps(gen(rng)))
                try:
                    oracle_fns.to_json(oracle_fns.REGISTRY[name](args))
                    expect = "ok"
                except Exception as e:  # noqa: BLE001
                    expect = type(e).__name__
                out.append((name, args, expect))
    finally:
        logging.disable(logging.NOTSET)
    return out
