"""pyre.* oracle functions (internal/pyre, plan P1.7); the generic re calls live in oracle_fns.py."""

import _sre
from re import _casefix

from oracle_fns import _arg, _hs, fn


@fn("pyre.tokenize_query")
def _tokenize_query(a):
    return _hs("engine.search.retrieval").tokenize_query(_arg(a, "text", str))


@fn("pyre.sre_case")
def _sre_case(a):
    """re's IGNORECASE view of each code point: its simple lowercase and whether it is cased."""
    text = _arg(a, "text", str)
    return {
        "lower": "".join(chr(_sre.unicode_tolower(ord(c))) for c in text),
        "cased": "".join("1" if _sre.unicode_iscased(ord(c)) else "0" for c in text),
    }


@fn("pyre.extra_cases")
def _extra_cases(a):
    return {chr(k): "".join(map(chr, v)) for k, v in sorted(_casefix._EXTRA_CASES.items())}


def seeds():
    out = []
    for text in ("", "Hello, World!", "Привет, мир! Grüße_aus 東京 ①②", "İSTANBUL ß ΣΑΣ", "a\x1cb\u2028c", "...!?"):
        out.append(("pyre.tokenize_query", {"text": text}, "ok"))
    out.append(("pyre.tokenize_query", {}, "OracleArgError"))
    out.append(("pyre.sre_case", {"text": "aİıſKσςǅ\U00010400"}, "ok"))
    out.append(("pyre.extra_cases", {}, "ok"))
    return out
