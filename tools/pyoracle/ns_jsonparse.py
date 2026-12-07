"""jsonparse.* oracle functions (plan phase 2, P2.8): parse_llm_json of engine/llm_wrapper.py and
json_repair.repair_json(return_objects=True), the last-resort repair it falls back to.

Results are json.dumps(value, ensure_ascii=True): ASCII text that keeps int vs float, infinities and
lone surrogates. "raw_hex" gives the input as surrogatepass UTF-8 hex (DV-12), else "raw".
"""

import json

from oracle_fns import _arg, _hs, fn


def _text(a):
    h = _arg(a, "raw_hex", str, None)
    if h is not None:
        return bytes.fromhex(h).decode("utf-8", "surrogatepass")
    return _arg(a, "raw", str)


@fn("jsonparse.parse_llm_json")
def _parse_llm_json(a):
    return json.dumps(_hs("engine.llm_wrapper").parse_llm_json(_text(a)), ensure_ascii=True)


@fn("jsonparse.repair_json")
def _repair_json(a):
    from json_repair import repair_json

    return json.dumps(repair_json(_text(a), return_objects=True), ensure_ascii=True)


def seeds():
    out = []

    def add(name, args, expect="ok"):
        out.append((name, args, expect))

    for raw, expect in (
        ('{"a": 1}', "ok"),
        ('```json\n{"facts": [{"what": "x"}]}\n```', "ok"),
        ('{"a": "line\nbreak"}', "ok"),
        ('{"a": "x\x01y", "b": [1, 2,]}', "ok"),
        ("{'a': 'single', b: tru}", "ok"),
        ('{"facts": [{"what": "unterminated', "ok"),
        ("", "JSONDecodeError"),
        ("not json at all", "JSONDecodeError"),
        ('{"a": 1e999, "b": 01, "c": 1_000}', "ok"),
    ):
        add("jsonparse.parse_llm_json", {"raw": raw}, expect)
        add("jsonparse.repair_json", {"raw": raw})
    add("jsonparse.parse_llm_json", {"raw_hex": '{"a": "\ud83d"'.encode("utf-8", "surrogatepass").hex()})
    return out
