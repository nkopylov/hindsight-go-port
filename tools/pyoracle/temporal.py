"""temporal.* oracle functions: the recall query analyzer split into its stages (plan phase 3 P3.12).

temporal.analyze_staged {"query", "ref": ISO datetime (naive or aware), "languages": [codes] | null}
-> {"languages", "path", "period", "can_score", "best_language", "matches", "dateparser_error", "error", "window"}

path: "extract_period" (the period rules decided: a window or "no_constraint"), "no_signal" (_query_can_score is
false), "dateparser" (the dateparser search ran), "error" (the analyzer raised; window null as in
extract_temporal_constraint). can_score and best_language are computed on every row; matches only on the
dateparser path, in dateparser order, each {"span", "date", "score", "cjk_embedded"}. "languages" defaults to
["en", "ru", "de"] (D7); null means every dateparser locale (production 1.3.0 default). The staged window is
checked against extract_temporal_constraint on the same analyzer; a mismatch raises StageMismatch.
"""

import datetime as _dt

from oracle_fns import OracleArgError, _arg, _hs, fn

DEFAULT_LANGUAGES = ("en", "ru", "de")

_ANALYZERS = {}


class StageMismatch(Exception):
    pass


def _analyzer(languages):
    key = None if languages is None else tuple(languages)
    a = _ANALYZERS.get(key)
    if a is None:
        qa = _hs("engine.query_analyzer")
        a = qa.DateparserQueryAnalyzer(None if key is None else list(key))
        a.load()
        _ANALYZERS[key] = a
    return a


def _iso(d):
    return d.isoformat()


def _window(w):
    return None if w is None else [_iso(w[0]), _iso(w[1])]


def _best_language(analyzer, query):
    from dateparser.search import _search_with_detection

    tld = _hs("engine.temporal_language_detection")
    qa = _hs("engine.query_analyzer")
    with qa._DATEPARSER_LOCK:
        text = _search_with_detection.preprocess_text(query, analyzer._languages)
        return tld.best_language(text, analyzer._locales)


def analyze_staged(query, ref, languages=DEFAULT_LANGUAGES):
    qa = _hs("engine.query_analyzer")
    tp = _hs("engine.temporal_periods")
    te = _hs("engine.search.temporal_extraction")
    analyzer = _analyzer(languages)
    out = {
        "languages": None if languages is None else list(languages),
        "path": None,
        "period": None,
        "can_score": qa._query_can_score(query),
        "best_language": _best_language(analyzer, query),
        "matches": None,
        "dateparser_error": None,
        "error": None,
        "window": None,
    }
    try:
        period = tp.extract_period(query.lower(), ref)
        if period is tp.NO_TEMPORAL_CONSTRAINT:
            out["path"], out["period"] = "extract_period", "no_constraint"
        elif isinstance(period, tuple):
            out["path"], out["period"] = "extract_period", _window(period)
            out["window"] = _window(period)
        elif not out["can_score"]:
            out["path"] = "no_signal"
        else:
            out["path"] = "dateparser"
            settings = {"RELATIVE_BASE": ref, "PREFER_DATES_FROM": "past", "RETURN_AS_TIMEZONE_AWARE": False}
            try:
                results = analyzer._find_dates(query, settings=settings)
            except Exception as e:
                results = None
                out["dateparser_error"] = f"{type(e).__name__}: {e}"
            out["matches"] = [
                {
                    "span": text,
                    "date": _iso(date),
                    "score": qa._date_match_score(text),
                    "cjk_embedded": tp.is_embedded_cjk_dateparser_match(query, text),
                }
                for text, date in results or []
            ]
            scored = [(m["score"], len(m["span"]), d) for m, (_, d) in zip(out["matches"], results or []) if not m["cjk_embedded"] and m["score"] > 0]
            if scored:
                _, _, d = max(scored, key=lambda e: (e[0], e[1]))
                out["window"] = [
                    _iso(d.replace(hour=0, minute=0, second=0, microsecond=0)),
                    _iso(d.replace(hour=23, minute=59, second=59, microsecond=999999)),
                ]
    except Exception as e:
        out["path"], out["window"] = "error", None
        out["error"] = f"{type(e).__name__}: {e}"
    want = _window(te.extract_temporal_constraint(query, reference_date=ref, analyzer=analyzer))
    if want != out["window"]:
        raise StageMismatch(f"staged window {out['window']} != analyzer window {want}")
    return out


def _languages_arg(a):
    if "languages" not in a:
        return DEFAULT_LANGUAGES
    v = a["languages"]
    if v is None:
        return None
    if not isinstance(v, list) or not v or not all(isinstance(x, str) for x in v):
        raise OracleArgError("languages must be a non-empty list of strings or null")
    return tuple(v)


@fn("temporal.analyze_staged")
def _analyze_staged(a):
    try:
        ref = _dt.datetime.fromisoformat(_arg(a, "ref", str))
    except ValueError as e:
        raise OracleArgError(f"ref: {e}") from None
    return analyze_staged(_arg(a, "query", str), ref, _languages_arg(a))


def seeds():
    ref = "2026-08-12T14:30:45.123456"
    return [
        ("temporal.analyze_staged", {"query": "what happened last week", "ref": ref}, "ok"),
        ("temporal.analyze_staged", {"query": "встреча 3 марта 2025", "ref": ref}, "ok"),
        ("temporal.analyze_staged", {"query": "Besprechung am 3. März 2025", "ref": "2026-08-12T14:30:45+01:00"}, "ok"),
        ("temporal.analyze_staged", {"query": "what did I do on 2026-06-10", "ref": ref, "languages": None}, "ok"),
        ("temporal.analyze_staged", {"query": "hello world", "ref": ref}, "ok"),
        ("temporal.analyze_staged", {"query": "june 0000", "ref": ref}, "ok"),
        ("temporal.analyze_staged", {"query": "上海的天气", "ref": ref}, "ok"),
        ("temporal.analyze_staged", {"query": "x", "ref": "not a date"}, "OracleArgError"),
        ("temporal.analyze_staged", {"query": "x", "ref": ref, "languages": []}, "OracleArgError"),
        ("temporal.analyze_staged", {"query": "x", "ref": ref, "languages": ["xx"]}, "ValueError"),
    ]
