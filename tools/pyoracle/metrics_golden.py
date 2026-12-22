"""Print the reference's /metrics text after the calls of testdata/golden/metrics/calls.json.

Usage: HINDSIGHT_API_... python metrics_golden.py < calls.json > default.prom
The settings come from the environment, as in internal/metrics/golden_test.go.
"""

import asyncio
import importlib.util  # noqa: F401  (hindsight_api.metrics needs it loaded)
import json
import sys

from hindsight_api import metrics as m
from prometheus_client import generate_latest


class Pool:
    def __init__(self, a):
        self.get_size = lambda: a["size"]
        self.get_idle_size = lambda: a["idle"]
        self.get_min_size = lambda: a["min"]
        self.get_max_size = lambda: a["max"]


async def main():
    m.initialize_metrics()
    c = m.create_metrics_collector()
    for fn, a in json.load(sys.stdin):
        if fn == "record_operation_result":
            c.record_operation_result(**{**a, "outcome": m.OperationOutcome(a["outcome"])})
        elif fn == "record_http_request":
            with c.record_http_request(a["method"], a["endpoint"], lambda a=a: a["status"]):
                pass
        elif fn == "set_db_pool":
            c.set_db_pool(Pool(a))
        elif fn == "backlog":
            bank = (lambda b: b) if c._include_bank_id else (lambda b: None)
            c._async_ops_counts = {m._AsyncOpKey(s, t, st, bank(b)): n for s, t, st, b, n in a["operations"]}
            c._consolidation_backlog = {m._BacklogKey(s, bank(b)): n for s, b, n in a["unconsolidated"]}
            c._consolidation_failed = {m._BacklogKey(s, bank(b)): n for s, b, n in a["failed"]}
        else:
            getattr(c, fn)(**a)
    for line in generate_latest().decode().splitlines(keepends=True):
        # The interpreter's own series, and on Linux prometheus_client's process ones.
        if not line.removeprefix("# HELP ").removeprefix("# TYPE ").startswith(("python_", "process_")):
            sys.stdout.write(line)


asyncio.run(main())
