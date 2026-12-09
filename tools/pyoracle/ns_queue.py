"""queue.* oracle functions: slot accounting and the reserved-pool config (plan phase 4, P4.7; gate G4.2)."""

import asyncio
import os
import types

from oracle_fns import _arg, _hs, fn


@fn("queue.available_slots")
def _available_slots(a):
    """WorkerPoller._get_available_slots: reservations [[type, n]], in_flight int, by_type [[type, n]].

    Returns {"reserved": [[type, n]] in reservation order, "shared": n}.
    """
    poller = _hs("worker.poller")
    self = types.SimpleNamespace(
        _in_flight_lock=asyncio.Lock(),
        _in_flight_count=_arg(a, "in_flight", int),
        _in_flight_by_type={t: n for t, n in _arg(a, "by_type", list)},
        _slot_reservations={t: n for t, n in _arg(a, "reservations", list)},
        _max_slots=_arg(a, "max_slots", int),
    )
    got = asyncio.run(poller.WorkerPoller._get_available_slots(self))
    return {"reserved": [[t, n] for t, n in got.reserved.items()], "shared": got.shared}


def _with_env(env, f):
    saved = dict(os.environ)
    try:
        for k in [k for k in os.environ if k.startswith("HINDSIGHT_API_WORKER_")]:
            del os.environ[k]
        os.environ.update(env)
        return f()
    finally:
        os.environ.clear()
        os.environ.update(saved)


@fn("queue.parse_worker_slot_reservations")
def _parse_reservations(a):
    """config._parse_worker_slot_reservations under env (only these HINDSIGHT_API_WORKER_* vars set).

    Returns [[type, n]] in dict order.
    """
    cfg = _hs("config")
    got = _with_env(_arg(a, "env", dict), cfg._parse_worker_slot_reservations)
    return [[t, n] for t, n in got.items()]


@fn("queue.parse_bank_priority")
def _parse_bank_priority(a):
    """config._parse_bank_priority(raw) as [[pattern, priority]] in dict order."""
    return [[p, n] for p, n in _hs("config")._parse_bank_priority(_arg(a, "raw", str)).items()]


def seeds():
    out = [
        ("queue.available_slots", {"max_slots": 10, "reservations": [["consolidation", 2]], "in_flight": 3,
                                   "by_type": [["consolidation", 3]]}, "ok"),
        ("queue.available_slots", {"max_slots": 3, "reservations": [["consolidation", 2], ["retain", 1]],
                                   "in_flight": 0, "by_type": []}, "ok"),
        ("queue.parse_worker_slot_reservations", {"env": {}}, "ok"),
        ("queue.parse_worker_slot_reservations", {"env": {"HINDSIGHT_API_WORKER_RETAIN_MAX_SLOTS": " +1_0 "}}, "ok"),
        ("queue.parse_worker_slot_reservations", {"env": {"HINDSIGHT_API_WORKER_CONSOLIDATION_RESERVED_SLOTS": "-1"}},
         "ValueError"),
        ("queue.parse_worker_slot_reservations", {"env": {"HINDSIGHT_API_WORKER_RETAIN_RESERVED_SLOTS": "1",
                                                          "HINDSIGHT_API_WORKER_RETAIN_MAX_SLOTS": "1"}}, "ValueError"),
        ("queue.parse_bank_priority", {"raw": "shadow-*:1, prod-*:10,*:5,vip-*:10,shadow-*:3"}, "ok"),
        ("queue.parse_bank_priority", {"raw": "a:0"}, "ValueError"),
    ]
    return out
