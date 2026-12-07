"""C8 (plan P0.16): how the reference resolves the HINDSIGHT_API_* variables of a profile.

Run with the reference interpreter and the server env: .venv-ref/bin/python -I c8_config.py
Prints one JSON object: for every HINDSIGHT_API_* variable in the environment the HindsightConfig field
of the same name (prefix dropped, lower-cased) and its resolved value; plus the fields the exact profile
cares about that no variable of that name sets (slot reservations, per-operation chat retries).
"""

from __future__ import annotations

import dataclasses
import json
import os

from hindsight_api.config import HindsightConfig

PREFIX = "HINDSIGHT_API_"
SECRET = ("KEY", "TOKEN", "SECRET", "PASSWORD", "DATABASE_URL")

EXTRA = (
    "worker_slot_reservations",
    "llm_max_retries",
    "retain_llm_max_retries",
    "reflect_llm_max_retries",
    "consolidation_llm_max_retries",
    "mental_model_refresh_llm_max_retries",
    "query_analyzer_languages",
)


def plain(v):
    if v is None or isinstance(v, (bool, int, float, str)):
        return v
    if isinstance(v, dict):
        return {str(k): plain(x) for k, x in v.items()}
    if isinstance(v, (list, tuple, set, frozenset)):
        return [plain(x) for x in v]
    return repr(v)


def main() -> None:
    cfg = HindsightConfig.from_env()
    fields = {f.name for f in dataclasses.fields(cfg)}
    env = []
    for name in sorted(k for k in os.environ if k.startswith(PREFIX)):
        field = name[len(PREFIX) :].lower()
        secret = any(s in name for s in SECRET)
        row = {"env": name, "raw": "<set>" if secret else os.environ[name], "field": field if field in fields else None}
        if field in fields and not secret:
            row["value"] = plain(getattr(cfg, field))
        env.append(row)
    print(json.dumps({"env": env, "fields": {f: plain(getattr(cfg, f)) for f in EXTRA}}))


if __name__ == "__main__":
    main()
