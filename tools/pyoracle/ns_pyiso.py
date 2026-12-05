"""pyiso.* oracle functions (internal/pyiso, plan P1.8)."""

import datetime as _dt

from fastapi import HTTPException

from oracle_fns import _arg, _dt_out, _hs, fn


def _text(a, key):
    """``key`` as str, or ``key + "_hex"`` as surrogatepass UTF-8; with hex, exception messages
    come back hex-encoded the same way (lone surrogates cannot cross the protocol, H-7)."""
    hexed = _arg(a, key + "_hex", str, None)
    if hexed is None:
        return _arg(a, key, str), False
    return bytes.fromhex(hexed).decode("utf-8", "surrogatepass"), True


def _hexing(f):
    def run(a, key):
        text, hexed = _text(a, key)
        try:
            return f(text)
        except Exception as e:
            if not hexed:
                raise
            raise type(type(e).__name__, (Exception,), {})(str(e).encode("utf-8", "surrogatepass").hex()) from e

    return run


@fn("pyiso.parse_iso_datetime")
def _parse_iso_datetime(a):
    if a.get("value") is None and "value_hex" not in a:
        return None
    param = _arg(a, "param", str, "start_date")
    return _hexing(lambda v: _dt_out(_hs("api.http")._parse_iso_datetime(v, param)))(a, "value")


@fn("pyiso.fromisoformat")
def _fromisoformat(a):
    return _hexing(lambda v: _dt_out(_dt.datetime.fromisoformat(v)))(a, "text")


def _retain(v):
    v = _hs("api.http").MemoryItem.validate_timestamp(v)
    return v if v is None or isinstance(v, str) else _dt_out(v)


@fn("pyiso.retain_timestamp")
def _retain_timestamp(a):
    return _hexing(_retain)(a, "value")


@fn("pyiso.query_timestamp")
def _query_timestamp(a):
    return _hexing(_query)(a, "value")


def _query(query_timestamp):
    # The inline query_timestamp parse of the recall handler (api/http.py:5598-5605).
    question_date = None
    if query_timestamp:
        try:
            question_date = _dt.datetime.fromisoformat(query_timestamp.replace("Z", "+00:00"))
        except ValueError as e:
            raise HTTPException(
                status_code=400,
                detail=f"Invalid query_timestamp format. Expected ISO format (e.g., '2023-05-30T23:40:00'): {str(e)}",
            )
    return None if question_date is None else _dt_out(question_date)


def _placeholder(v):
    return _hs("engine.stored_dates").is_placeholder_date(_dt.datetime.fromisoformat(v))


@fn("pyiso.is_placeholder_date")
def _is_placeholder_date(a):
    return _hexing(_placeholder)(a, "text")


def seeds():
    out = [("pyiso.parse_iso_datetime", {"value": None}, "ok")]
    for v in ("2026-01-02T03:04:05Z", "2026-01-02", "2026-01-02T03:04:05.123456+05:30", "2026-01-02 03:04"):
        out.append(("pyiso.parse_iso_datetime", {"value": v}, "ok"))
    for v in ("nope", "2026-01-02TZ", "2026-02-30", ""):
        out.append(("pyiso.parse_iso_datetime", {"value": v, "param": "end_date"}, "HTTPException"))
    for v in ("2024-01-01T12:34:56:78", "2024-W01-1", "2024-01-01T00:00+00:00:00.5", "20240101T1234"):
        out.append(("pyiso.fromisoformat", {"text": v}, "ok"))
    for v in ("2024-01-01T00:00+24:00", "0000-W01-1", "9999-W52-7", "2024-01-01Z"):
        out.append(("pyiso.fromisoformat", {"text": v}, "ValueError"))
    for v in ("", "UNSET", "2024-01-01Z", "2024-01-01T10:00:00Z"):
        out.append(("pyiso.retain_timestamp", {"value": v}, "ok"))
    for v in ("x", "0001-01-01", "9999-12-31T00:00Z"):
        out.append(("pyiso.retain_timestamp", {"value": v}, "ValueError"))
    for v in ("", "2023-05-30T23:40:00", "2023-05-30Z"):
        out.append(("pyiso.query_timestamp", {"value": v}, "ok"))
    out.append(("pyiso.query_timestamp", {"value": "2023-02-30"}, "HTTPException"))
    for v in ("0001-01-01", "2024-01-01", "9999-12-31T23:59:59+05:00"):
        out.append(("pyiso.is_placeholder_date", {"text": v}, "ok"))
    return out
