"""InSubset of the Go cron port (plan P4.13, DV4-4): the expressions whose get_prev is compared with croniter 7.0.0.

The subset is croniter's whole grammar except hashed (H) and random (R) fields: H needs a hash id the maintenance loop
never passes (always invalid), R draws a value per croniter instance, so its get_prev is not reproducible. The Go twin
is maintenance.InSubset; the fuzz compares the two on every generated expression.
"""

import re

_ALIASES = {
    "@midnight": "0 0 * * *",
    "@hourly": "0 * * * *",
    "@daily": "0 0 * * *",
    "@weekly": "0 0 * * 0",
    "@monthly": "0 0 1 * *",
    "@yearly": "0 0 1 1 *",
    "@annually": "0 0 1 1 *",
}
_FIELD = re.compile(r"\S+", re.ASCII)
_HASHED = re.compile(r"^(h|r)(\(\d+-\d+\))?(/\d+)?$", re.ASCII)


def in_subset(expr: str) -> bool:
    efl = expr.lower()
    efl = _ALIASES.get(efl, efl)
    fields = _FIELD.findall(efl)
    return len(fields) in (5, 6, 7) and not any(_HASHED.match(f) for f in fields)
