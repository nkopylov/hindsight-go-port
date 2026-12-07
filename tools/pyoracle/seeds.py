"""Seed corpus for the oracle and the phase-1 Go fuzz targets (plan P0.13).

Run: .venv-ref/bin/python -I tools/pyoracle/seeds.py [--check]
Writes testdata/oracle/seeds/<group>.jsonl: {"fn", "args", "expect"} per line, where "expect" is
"ok" or the error class the oracle must answer with. Deterministic: no randomness, fixed order.
No lone surrogates (H-7): they cannot cross the JSON protocol into Go strings.
"""

import json
import os
import sys

ROOT = os.path.dirname(os.path.dirname(os.path.dirname(os.path.abspath(__file__))))
OUT = os.path.join(ROOT, "testdata", "oracle", "seeds")
sys.path.insert(0, os.path.dirname(os.path.abspath(__file__)))

import oracle_fns  # noqa: E402

STRINGS = [
    "",
    "a",
    "Hello, World! It's 3.14.",
    "  padded\t \n",
    "日本語のテキスト。東京",
    "中文 汉字，标点",
    "👨\u200d👩\u200d👧\u200d👦 family",
    "🧠 naïve café",
    "\U0001f600\U0001f1e9\U0001f1ea flags",
    "e\u0301 combining a\u0308o\u0308",
    "İstanbul ı I i",
    "ß straße STRASSE ﬁ",
    "ΣΊΣΥΦΟΣ ὈΔΥΣΣΕΎΣ σς",
    "\u00a0nbsp\u00a0",
    "\x1c\x1d\x1e\x1f separators",
    "\x85 next line",
    "line\u2028sep\u2029para",
    "tab\tcr\r\nlf\nvt\x0bff\x0c",
    "\x00\x07\x7f\x9f controls",
    "{x} {{y}} {{{z}}} }{",
    "Привет, мир! Ёжик в тумане.",
    "Grüße aus München, Übermorgen",
    "\ufeffBOM\u200bZWSP",
    "'quote' \"mix\" back\\slash",
    "١٢٣ ٤٥ Arabic-Indic ½ ² Ⅻ",
    "Hello World. This is a test sentence. Another one here!",
]

# Python format templates and how they must end.
FORMAT_CASES = [
    ("{a} and {b}", {"a": "x", "b": "y"}, "ok"),
    ("{{literal}} {a}", {"a": "{x}"}, "ok"),
    ("{a!r} {a!s} {a:>8}", {"a": "ü"}, "ok"),
    ("{n:.2f} {n:e} {i:05d}", {"n": 3.14159, "i": 42}, "ok"),
    ("{d[k]} {l[0]}", {"d": {"k": "v"}, "l": ["z"]}, "ok"),
    ("{missing}", {}, "KeyError"),
    ("{{{c}}}", {}, "KeyError"),
    ("{0}", {}, "IndexError"),
    ("{", {}, "ValueError"),
    ("}", {}, "ValueError"),
    ("{a:%Y}", {"a": "x"}, "ValueError"),
    ("{a!x}", {"a": "x"}, "ValueError"),
    ("{a.b}", {"a": "x"}, "AttributeError"),
]

DATES = [
    {"y": 2026, "mo": 1, "d": 2, "h": 3, "mi": 4},
    {"y": 2026, "mo": 12, "d": 31, "h": 23, "mi": 59, "s": 59, "us": 999999},
    {"y": 2024, "mo": 2, "d": 29, "us": 1, "tz": "utc"},
    {"y": 2026, "mo": 3, "d": 29, "h": 2, "mi": 30, "tz": "zone:Europe/Berlin"},
    {"y": 2026, "mo": 6, "d": 15, "h": 12, "tz": "zone:Asia/Shanghai"},
    {"y": 2026, "mo": 7, "d": 1, "tz": "fixed:+05:45"},
    {"y": 2026, "mo": 7, "d": 1, "tz": "fixed:-03:30:15"},
    {"y": 1, "mo": 1, "d": 1},
    {"y": 999, "mo": 3, "d": 7, "h": 4, "mi": 5},
    {"y": 9999, "mo": 12, "d": 31, "h": 23, "mi": 59, "s": 59, "us": 999999, "tz": "utc"},
]

ISO_TEXTS = [
    ("2026-01-02", "ok"),
    ("2026-01-02T03:04:05", "ok"),
    ("2026-01-02 03:04:05.123", "ok"),
    ("2026-01-02T03:04:05.123456+08:00", "ok"),
    ("2026-01-02T03:04:05Z", "ok"),
    ("20260102T030405", "ok"),
    ("2026-W01-1", "ok"),
    ("2026-01-02T03:04:05,5", "ok"),
    ("0001-01-01T00:00:00-23:59", "ok"),
    ("2026-13-01", "ValueError"),
    ("2026-02-30", "ValueError"),
    ("", "ValueError"),
    ("yesterday", "ValueError"),
]

FLOATS = [0.0, -0.0, 0.1, 1.0, 2.5, 3.5, -2.5, 2.675, 1e-05, 1e16, 123456789.123456789, 0.30000000000000004]
F64_SPECIALS = ["7ff8000000000000", "7ff0000000000000", "fff0000000000000", "0000000000000001", "7fefffffffffffff"]

RE_CASES = [
    # (engine, pattern, flags, text) — patterns from the server (escape_for_prompt, mock, trigram, sanitize)
    ("re", r"(?<!\{)\{(?!\{)", [], "{x} {{y}} {"),
    ("re", r"(?<=\.)\s+|\n+", [], "One. Two.\n\nThree.  Four"),
    ("re", r"\b[A-Z][a-z]+\b", [], "Alice met Bob in Berlin. İzmir Ärger"),
    ("re", r"^\[(F\d+)\]\s*(.+?)(?:\n|$)", ["M"], "[F1] one\n[F2]  two\n[F١] three"),
    ("re", r"[^\W_]+", [], "naïve_café e\u0301 x١٢"),
    ("regex", r"[^\W_]+", [], "naïve_café e\u0301 x١٢"),
    ("re", r"\w+", ["I"], "Straße İstanbul"),
    ("regex", r"\p{L}+", [], "Grüße 日本 ١٢"),
    ("re", r"[\x00-\x08\x0b\x0c\x0e-\x1f\x7f]", [], "a\x00b\x0bc\x1fd\x7f"),
    ("re", r"\s+", [], "a\u00a0b\x1cc\x85d\u2028e"),
    ("re", r"(?P<year>\d{4})-(?P<mo>\d\d)", [], "on 2026-01 and ٢٠٢٦-٠١"),
]


def seeds():
    g = {}

    def add(group, fn, args, expect="ok"):
        g.setdefault(group, []).append({"fn": fn, "args": args, "expect": expect})

    # pyfmt
    for tmpl, kw, exp in FORMAT_CASES:
        add("pyfmt", "pyfmt.format", {"template": tmpl, "kwargs": kw}, exp)
    add("pyfmt", "pyfmt.format", {"template": "{0}-{1}", "args": ["a", "b"]})
    add("pyfmt", "pyfmt.format", {"template": "{now:%Y-%m-%d %H:%M}", "kwargs": {"now": {"$datetime": DATES[0]}}})
    for s in STRINGS:
        add("pyfmt", "pyfmt.escape_for_prompt", {"text": s})
        add("pyfmt", "pyfmt.repr", {"value": s})
        add("pyfmt", "pyfmt.strip", {"text": s})
        add("pyfmt", "pyfmt.isspace", {"text": s})
        add("pyfmt", "pyfmt.char_props", {"text": s})
        add("pyfmt", "pyfmt.split", {"text": s})
        add("pyfmt", "pyfmt.splitlines", {"text": s, "keepends": True})
        add("pyfmt", "pyfmt.slice", {"text": s, "stop": 5})
        add("pyfmt", "pyfmt.len", {"text": s})
        add("pyfmt", "pyfmt.title", {"text": s})
        add("pyfmt", "pyfmt.format", {"template": s.replace("{", "{{").replace("}", "}}") + "{v}", "kwargs": {"v": s}})
    for side in ("left", "right"):
        add("pyfmt", "pyfmt.strip", {"text": " \x1c\x85x\u3000 ", "side": side})
    add("pyfmt", "pyfmt.strip", {"text": "xxhixx", "chars": "x"})
    add("pyfmt", "pyfmt.strip", {"text": "x", "side": "middle"}, "OracleArgError")
    add("pyfmt", "pyfmt.splitlines", {"text": "a\rb\x1cc\x1dd\x1ee\x85f\u2028g\x0bh\x0ci"})
    add("pyfmt", "pyfmt.split", {"text": "a,b,,c", "sep": ",", "maxsplit": 2})
    add("pyfmt", "pyfmt.slice", {"text": STRINGS[6], "start": -3})
    add("pyfmt", "pyfmt.slice", {"text": STRINGS[9], "start": 1, "stop": 600, "step": 2})
    for v in (True, False, None, 1, 1.0, -0.0, 1e-05, 1e16, [1, "a"], {"a": 1, "b": [None, True]}):
        add("pyfmt", "pyfmt.repr", {"value": v})
        add("pyfmt", "pyfmt.str", {"value": v})
    add("pyfmt", "pyfmt.str", {"value": {"$datetime": DATES[2]}})
    add("pyfmt", "pyfmt.str", {"value": {"$uuid": "6F9619FF-8B86-D011-B42D-00C04FC964FF"}})
    for d in DATES:
        add("pyfmt", "pyfmt.isoformat", {"dt": d})
        add("pyfmt", "pyfmt.isoformat", {"dt": d, "sep": " ", "timespec": "minutes"})
        for fmt in ("%A, %B %d, %Y", "%B %d %Y", "%B %Y", "%Y", "%Y-%m-%d %H:%M", "%z", "%Y-%m-%dT%H:%M:%S.%f%z"):
            add("pyfmt", "pyfmt.strftime", {"dt": d, "format": fmt})
    add("pyfmt", "pyfmt.isoformat", {"dt": DATES[0], "timespec": "hours"})
    add("pyfmt", "pyfmt.isoformat", {"dt": DATES[0], "timespec": "nanoseconds"}, "ValueError")
    add("pyfmt", "pyfmt.strftime", {"dt": DATES[0], "format": "%G-W%V"}, "OracleArgError")
    add("pyfmt", "pyfmt.strftime", {"dt": "2026-01-02T03:04:05+00:00", "format": "%Z %z"})
    add("pyfmt", "pyfmt.isoformat", {"dt": {"y": 2026, "mo": 2, "d": 30}}, "ValueError")
    for text, exp in ISO_TEXTS:
        add("pyfmt", "pyfmt.fromisoformat", {"text": text}, exp)
    for x in FLOATS:
        add("pyfmt", "pyfmt.str_float", {"x": x})
        add("pyfmt", "pyfmt.round", {"x": x, "ndigits": 2})
        add("pyfmt", "pyfmt.round", {"x": x, "ndigits": None})
        add("pyfmt", "pyfmt.round", {"x": x, "ndigits": 6})
        add("pyfmt", "pyfmt.format_spec", {"x": x, "spec": ".9g"})
    for bits in F64_SPECIALS:
        add("pyfmt", "pyfmt.str_float", {"x": {"f64": bits}})
        add("pyfmt", "pyfmt.format_spec", {"x": {"f64": bits}, "spec": ".9g"})
    add("pyfmt", "pyfmt.round", {"x": {"f64": "7ff8000000000000"}, "ndigits": None}, "ValueError")
    add("pyfmt", "pyfmt.round", {"x": {"f64": "7ff0000000000000"}, "ndigits": None}, "OverflowError")
    add("pyfmt", "pyfmt.round", {"x": {"f64": "7ff0000000000000"}, "ndigits": 2})
    add("pyfmt", "pyfmt.round", {"x": True}, "OracleArgError")

    # pyjson
    values = [
        {"b": 1, "a": [1.0, 2.5, 1e-05, 1e16, -0.0], "c": None, "d": True},
        {"text": s for s in STRINGS[4:8]},
        ["<tag>&amp;", "line\u2028sep", "\x7f\x1f", "é", "\U0001f600", 12345678901234567890],
        {"nested": {"z": {"y": []}, "a": {}}, "": ""},
        [],
        "plain",
    ]
    modes = [
        {},
        {"ensure_ascii": False},
        {"ensure_ascii": False, "indent": 1},
        {"ensure_ascii": False, "indent": 2},
        {"ensure_ascii": True, "indent": 2},
        {"separators": [",", ":"], "ensure_ascii": False},
        {"sort_keys": True, "ensure_ascii": False},
        {"indent": "\t"},
    ]
    for v in values:
        for m in modes:
            add("pyjson", "pyjson.dumps", dict(m, value=v))
    tagged = {"when": {"$datetime": DATES[2]}, "id": {"$uuid": "00000000-0000-4000-8000-00000000000a"}, "f": {"$f64": "7ff8000000000000"}}
    add("pyjson", "pyjson.dumps", {"value": tagged, "tags": True, "default_str": True, "ensure_ascii": False})
    add("pyjson", "pyjson.dumps", {"value": {"when": {"$datetime": DATES[0]}}, "tags": True}, "TypeError")
    doc = {
        "version": 2,
        "sections": [
            {
                "id": "preamble",
                "heading": "",
                "level": 2,
                "blocks": [{"id": "b1", "text": "Grüße — «тест» \u2028 {x}\n| a | b |"}],
            }
        ],
    }
    add("pyjson", "pyjson.model_dump_json", {"model": "StructuredDocument", "value": doc})
    add("pyjson", "pyjson.model_dump_json", {"model": "StructuredDocument", "value": {"version": 2, "sections": []}})
    add("pyjson", "pyjson.model_dump_json", {"model": "StructuredDocument", "value": {"bogus": 1}}, "ValidationError")
    add("pyjson", "pyjson.model_dump_json", {"model": "Nope", "value": {}}, "OracleArgError")

    # pyre
    for engine, pat, flags, text in RE_CASES:
        base = {"engine": engine, "pattern": pat, "flags": flags, "text": text}
        for f in ("pyre.match", "pyre.search", "pyre.fullmatch", "pyre.findall", "pyre.finditer", "pyre.split"):
            add("pyre", f, base)
        add("pyre", "pyre.sub", dict(base, repl="<\\g<0>>"))
    add("pyre", "pyre.sub", {"pattern": r"(?<!\})\}(?!\})", "text": "a}b}}c", "repl": "}}"})
    add("pyre", "pyre.sub", {"pattern": "x", "text": "xxx", "repl": "y", "count": 2})
    add("pyre", "pyre.search", {"pattern": "(", "text": "x"}, "error")
    add("pyre", "pyre.search", {"engine": "regex", "pattern": "(", "text": "x"}, "error")
    add("pyre", "pyre.search", {"engine": "pcre", "pattern": "x", "text": "x"}, "OracleArgError")
    add("pyre", "pyre.sub", {"pattern": "(a)", "text": "a", "repl": "\\2"}, "error")
    for s in STRINGS:
        for engine in ("re", "regex"):
            add("pyre", "pyre.classes", {"engine": engine, "text": s})
        add("pyre", "pyre.lower", {"text": s})
        add("pyre", "pyre.upper", {"text": s})
        add("pyre", "pyre.casefold", {"text": s})

    # tokenizer
    long_text = " ".join(STRINGS) * 3
    for s in STRINGS + [long_text, "<|endoftext|> special"]:
        add("tokenizer", "tokenizer.count", {"text": s})
        for n in (0, 1, 2, 7):
            add("tokenizer", "tokenizer.truncate", {"text": s, "max_tokens": n})
    add("tokenizer", "tokenizer.count", {"text": STRINGS[7], "encoding": "cl100k_base"})
    add("tokenizer", "tokenizer.truncate", {"text": "hello 🧠", "max_tokens": -1})
    add("tokenizer", "tokenizer.truncate_many", {"texts": STRINGS, "max_tokens": 3})
    add("tokenizer", "tokenizer.count", {"text": "x", "encoding": "nope"}, "ValueError")
    # lone surrogates as surrogatepass UTF-8 (DV-12): one U+FFFD each, an adjacent pair joins
    for h in ("eda0be", "61eda0be7a20646566", "616263eda0beedb080646566", "edb080eda080"):
        add("tokenizer", "tokenizer.count", {"text_hex": h})
        for n in (1, 2, 100):
            add("tokenizer", "tokenizer.truncate", {"text_hex": h, "max_tokens": n})
    add("tokenizer", "tokenizer.truncate_many", {"texts_hex": ["eda0be", "616263eda0beedb080646566"], "max_tokens": 3})

    # render (free-text slots of the builders, 09 §5.2)
    now = {"y": 2026, "mo": 1, "d": 2, "h": 3, "mi": 4, "tz": "utc"}
    disp = {"skepticism": 3, "literalism": 3, "empathy": 3}
    for s in STRINGS[:8] + STRINGS[13:21]:
        add("render", "render.call", {"builder": "consolidation.build_consolidation_system_prompt", "args": [s or None]},
            "KeyError" if "{" in s else "ok")
        add("render", "render.call", {"builder": "consolidation.build_mission_section", "args": [s]})
        add("render", "render.call", {"builder": "reflect.build_final_system_prompt", "args": [s, None, None]})
        add("render", "render.call", {"builder": "reflect.build_agent_user_prompt", "args": [s, None, s]})
        add("render", "render.call", {"builder": "reflect.build_done_request_prompt", "args": [s, None, None]})
        add("render", "render.call", {"builder": "prompt_utils.output_language_directive", "args": [s]})
        prof = {"name": s, "mission": s, "disposition": disp}
        add("render", "render.call", {"builder": "reflect.build_system_prompt_for_tools",
                                      "args": [prof, None, None, True, True, "mid"], "now": now})
    for tz in ("utc", "zone:Asia/Shanghai", "fixed:+08:00", "zone:UTC"):
        add("render", "render.call", {"builder": "reflect._current_datetime", "args": [{"$tz": tz}], "now": now})
    add("render", "render.call", {"builder": "consolidation.build_consolidation_input", "args": ["[F1] x", "[]", None, None, None]})
    add("render", "render.call", {"builder": "reflect.build_mental_model_refresh_context", "args": ["Team"], "kwargs": {"delta": True}})
    add("render", "render.call", {"builder": "nope.fn"}, "OracleArgError")
    add("render", "render.call", {"builder": "reflect.datetime"}, "OracleArgError")
    add("render", "render.call", {"builder": "reflect.build_agent_user_prompt"}, "TypeError")

    # mock (MockLLM tables)
    for s in STRINGS + ["\n".join(STRINGS), "Dr. Smith went to Washington. He arrived at 3.30 p.m. Then left."]:
        add("mock", "mock.build_mock_facts", {"messages": [{"role": "system", "content": "sys"}, {"role": "user", "content": s}]})
    add("mock", "mock.build_mock_facts", {"messages": [{"role": "user", "content": [{"type": "text", "text": "Alice moved to Berlin last year."}, {"type": "image_url"}, {"type": "text", "text": "Bob stayed."}]}]})
    add("mock", "mock.build_mock_facts", {"messages": []})
    cons_user = "Facts:\n[F1] Alice moved to Berlin.\n[F2]   Bob likes tea  \n[F12] Карл любит чай\n [F3] indented\n[F4]\n"
    add("mock", "mock.build_mock_consolidation", {"messages": [{"role": "user", "content": cons_user}]})
    add("mock", "mock.build_mock_consolidation", {"messages": [{"role": "user", "content": cons_user}], "fact_ids": ["F1", "F2", "F12"]})
    add("mock", "mock.build_mock_consolidation", {"messages": [{"role": "user", "content": "no facts"}], "fact_ids": []})
    tools = [{"type": "function", "function": {"name": n}} for n in ("recall", "search_observations", "done")]
    msgs = [{"role": "user", "content": "first"}, {"role": "assistant", "content": "x"}, {"role": "user", "content": "  "}]
    add("mock", "mock.compliant_tool_call", {"tools": tools, "tool_choice": {"mode": "named", "function_name": "recall"}, "messages": msgs})
    add("mock", "mock.compliant_tool_call", {"tools": tools, "tool_choice": {"mode": "auto"}, "messages": msgs})
    add("mock", "mock.compliant_tool_call", {"tools": tools[:1], "tool_choice": {"mode": "required"}, "messages": []})
    add("mock", "mock.compliant_tool_call", {"tools": tools, "tool_choice": {"mode": "named", "function_name": "search_observations"},
                                             "messages": [{"role": "user", "content": "q" * 300}]})
    add("mock", "mock.compliant_tool_call", {"tools": tools, "tool_choice": {"mode": "named"}, "messages": []}, "ValueError")

    for mod in oracle_fns.NAMESPACE_MODULES:
        for f, args, expect in mod.seeds():
            add(f.split(".")[0], f, args, expect)

    # control
    add("ctl", "_ctl.info", {})
    add("ctl", "_ctl.echo", {"s": STRINGS})
    add("ctl", "_ctl.sleep", {"seconds": 0})
    return g


def render(g):
    return {
        name: "".join(json.dumps(r, ensure_ascii=True, separators=(", ", ": ")) + "\n" for r in rows)
        for name, rows in sorted(g.items())
    }


def main():
    check = "--check" in sys.argv[1:]
    files = render(seeds())
    bad = 0
    os.makedirs(OUT, exist_ok=True)
    for name, text in files.items():
        path = os.path.join(OUT, name + ".jsonl")
        if check:
            try:
                with open(path, encoding="utf-8") as f:
                    same = f.read() == text
            except FileNotFoundError:
                same = False
            if not same:
                print(f"stale: {os.path.relpath(path, ROOT)}", file=sys.stderr)
                bad += 1
        else:
            with open(path, "w", encoding="utf-8", newline="\n") as f:
                f.write(text)
    stale = sorted(set(os.listdir(OUT)) - {n + ".jsonl" for n in files})
    for n in stale:
        print(f"unexpected file: testdata/oracle/seeds/{n}", file=sys.stderr)
        bad += 1
    if bad:
        sys.exit(1)
    print(f"seeds: {sum(t.count(chr(10)) for t in files.values())} in {len(files)} files" + (" (up to date)" if check else ""))


if __name__ == "__main__":
    main()
