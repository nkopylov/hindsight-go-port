"""operations.* oracle functions (internal/operations, plan P1.23)."""

import asyncio
import json
import uuid

from oracle_fns import _arg, _hs, fn


@fn("operations.parse_uuid")
def _parse_uuid(a):
    """uuid.UUID(value) as the routes call it: the canonical form, or the ValueError."""
    return str(uuid.UUID(_arg(a, "value", str)))


@fn("operations.summarise_child_errors")
def _summarise(a):
    """worker.poller._summarise_child_error_messages over siblings given as [status, error_message]."""
    siblings = [{"status": s, "error_message": e} for s, e in _arg(a, "siblings", list)]
    return _hs("worker.poller")._summarise_child_error_messages(siblings)


class _Conn:
    """The asyncpg connection _maybe_update_parent_operation sees: canned rows, recorded writes."""

    def __init__(self, child, parent_exists, siblings):
        self._rows = [child, {"operation_id": "p"} if parent_exists else None]
        self._siblings = siblings
        self.calls = []

    def parse_json(self, value):
        if isinstance(value, str):
            try:
                return json.loads(value)
            except (json.JSONDecodeError, TypeError):
                return value
        return value

    async def fetchrow(self, sql, *args):
        self.calls.append(["fetchrow", [str(x) for x in args]])
        return self._rows.pop(0)

    async def fetch(self, sql, *args):
        self.calls.append(["fetch", [str(x) for x in args]])
        return self._siblings

    async def execute(self, sql, *args):
        self.calls.append(["execute", [str(x) if isinstance(x, uuid.UUID) else x for x in args]])


@fn("operations.maybe_update_parent")
def _maybe_update_parent(a):
    """MemoryEngine._maybe_update_parent_operation on canned rows.

    child: null (no row) or {"result_metadata": <json text>, "bank_id": str}; siblings:
    [{"status", "error_message", "result_metadata"}] in the order the query returns them. Returns
    the statements' arguments, or the exception it re-raises with them.
    """
    me = _hs("engine.memory_engine")
    conn = _Conn(_arg(a, "child", dict, None), _arg(a, "parent_exists", bool), _arg(a, "siblings", list))
    child_id = _arg(a, "child_id", str)
    try:
        asyncio.run(me.MemoryEngine._maybe_update_parent_operation(None, child_id, conn))
    except Exception as e:  # noqa: BLE001 - the error class is the answer
        return {"calls": conn.calls, "error": type(e).__name__}
    return {"calls": conn.calls, "error": None}


@fn("operations.details")
def _details(a):
    """_operation_details(operation_type, result_metadata)."""
    me = _hs("engine.memory_engine")
    return me._operation_details(_arg(a, "operation_type", str), _arg(a, "result_metadata", dict))


@fn("operations.metadata")
def _metadata(a):
    """to_dict() of an operation_metadata dataclass built from kwargs."""
    om = _hs("engine.operation_metadata")
    return getattr(om, _arg(a, "cls", str))(**_arg(a, "kwargs", dict)).to_dict()


def seeds():
    out = []
    for v in (
        "12345678-1234-5678-1234-567812345678",
        "{urn:uuid:12345678123456781234567812345678}",
        "0x345678123456781234567812345678",
        " 2345678_1234567812345678123456 ",
        "+2345678123456781234567812345678",
        "٣" * 32,
    ):
        out.append(("operations.parse_uuid", {"value": v}, "ok"))
    for v in ("", "-2345678123456781234567812345678", "1234", "g" * 32, "__345678123456781234567812345678"):
        out.append(("operations.parse_uuid", {"value": v}, "ValueError"))
    out.append(("operations.summarise_child_errors", {"siblings": [["failed", " a "], ["failed", "b"], ["completed", "a"]]}, "ok"))
    out.append(("operations.summarise_child_errors", {"siblings": [["failed", None]]}, "ok"))
    sib = {"status": "completed", "error_message": None, "result_metadata": '{"unit_ids_count": 2}'}
    child = {"result_metadata": json.dumps({"parent_operation_id": "12345678-1234-5678-1234-567812345678"}), "bank_id": "b"}
    out.append(("operations.maybe_update_parent", {"child_id": "12345678-1234-5678-1234-567812345679", "child": child, "parent_exists": True, "siblings": [sib]}, "ok"))
    out.append(("operations.details", {"operation_type": "refresh_mental_model", "result_metadata": {"outcome": "content_written"}}, "ok"))
    out.append(("operations.metadata", {"cls": "RetainOutcomeMetadata", "kwargs": {"unit_ids_count": 1}}, "ok"))
    return out
