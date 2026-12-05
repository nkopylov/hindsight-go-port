"""pyiso.* oracle functions (internal/pyiso, plan P1.8)."""

from oracle_fns import _arg, _dt_out, _hs, fn


@fn("pyiso.parse_iso_datetime")
def _parse_iso_datetime(a):
    d = _hs("api.http")._parse_iso_datetime(_arg(a, "value", str, None), _arg(a, "param", str, "start_date"))
    return None if d is None else _dt_out(d)


def seeds():
    out = [("pyiso.parse_iso_datetime", {"value": None}, "ok")]
    for v in ("2026-01-02T03:04:05Z", "2026-01-02", "2026-01-02T03:04:05.123456+05:30", "2026-01-02 03:04"):
        out.append(("pyiso.parse_iso_datetime", {"value": v}, "ok"))
    for v in ("nope", "2026-01-02TZ", "2026-02-30", ""):
        out.append(("pyiso.parse_iso_datetime", {"value": v, "param": "end_date"}, "HTTPException"))
    return out
