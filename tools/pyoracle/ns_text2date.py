"""text2date.* oracle functions: the text2date 0.1.3 library recall's default query analyzer runs (catch-up L3, D-1).

text2date.code {"text"} -> [code, confidence]                     Parser.code
text2date.chunks {"text"} -> [piece, ...]                        runtime._chunks
text2date.encode_code {"code"} -> [id, ...]; text2date.decode_code {"ids"} -> code
text2date.resolve {"code", "anchor", "tz"} -> [[start|null, end|null], ...]
text2date.parse {"text", "anchor", "tz", "min_confidence"?} -> ranges, as text2date.parse
text2date.analyze {"query", "ref"} -> null | [start, end]          Text2DateQueryAnalyzer.analyze (in-process model)

anchor and ref are ISO datetimes (naive = UTC); dates as ISO strings.
"""

import datetime as _dt

from oracle_fns import _arg, _hs, fn

_P = {}


def _parser():
    if "p" not in _P:
        from text2date.runtime import Parser

        _P["p"] = Parser()
    return _P["p"]


def _ranges(rs):
    return [[None if r.start is None else r.start.isoformat(), None if r.end is None else r.end.isoformat()] for r in rs]


@fn("text2date.code")
def _code(a):
    code, confidence = _parser().code(_arg(a, "text", str))
    return [code, confidence]


@fn("text2date.chunks")
def _chunks(a):
    from text2date.runtime import _chunks

    return _chunks(_arg(a, "text", str))


@fn("text2date.encode_code")
def _encode_code(a):
    from text2date.runtime import encode_code

    return encode_code(_arg(a, "code", str))


@fn("text2date.decode_code")
def _decode_code(a):
    from text2date.runtime import decode_code

    return decode_code(_arg(a, "ids", list))


@fn("text2date.resolve")
def _resolve(a):
    from text2date.resolve import resolve

    anchor = _dt.datetime.fromisoformat(_arg(a, "anchor", str))
    return _ranges(resolve(_arg(a, "code", str), anchor, _arg(a, "tz", str, "UTC")))


@fn("text2date.parse")
def _parse(a):
    from text2date.runtime import MIN_CONFIDENCE

    anchor = _dt.datetime.fromisoformat(_arg(a, "anchor", str))
    p = _parser()
    return _ranges(p.parse(_arg(a, "text", str), anchor, _arg(a, "tz", str, "UTC"),
                           float(a.get("min_confidence", MIN_CONFIDENCE))))


_A = {}


@fn("text2date.analyze")
def _analyze(a):
    if "a" not in _A:
        an = _hs("engine.query_analyzer").Text2DateQueryAnalyzer()
        an._parser = _parser()  # the child process gives the same answers; one per oracle process is enough
        _A["a"] = an
    c = _A["a"].analyze(_arg(a, "query", str), _dt.datetime.fromisoformat(_arg(a, "ref", str))).temporal_constraint
    return None if c is None else [c.start_date.isoformat(), c.end_date.isoformat()]


def seeds():
    anchor = "2026-03-12T10:00:00"
    out = [
        ("text2date.chunks", {"text": "What did I do last week? Notes from May 2025."}, "ok"),
        ("text2date.encode_code", {"code": "week -1"}, "ok"),
        ("text2date.decode_code", {"ids": [9, 156]}, "ok"),
        ("text2date.resolve", {"code": "week -1", "anchor": anchor, "tz": "Europe/Rome"}, "ok"),
        ("text2date.resolve", {"code": "none", "anchor": anchor}, "ok"),
        ("text2date.parse", {"text": "gestern", "anchor": anchor + "+00:00", "tz": "Europe/Rome", "min_confidence": 0.0}, "ok"),
    ]
    for text in ("what did I do last week", "wifi password", "в прошлом году"):
        out.append(("text2date.code", {"text": text}, "ok"))
        out.append(("text2date.parse", {"text": text, "anchor": anchor}, "ok"))
        out.append(("text2date.analyze", {"query": text, "ref": anchor + "+00:00"}, "ok"))
    return out
