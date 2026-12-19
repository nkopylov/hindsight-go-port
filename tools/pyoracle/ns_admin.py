"""admin.* oracle functions (internal/admin, plan P6.3)."""

import io

from oracle_fns import _arg, _hs, fn


@fn("admin.iter_stripped_copy")
def _iter_stripped(a):
    """_iter_stripped_copy(BytesIO(bytes.fromhex(data_hex)), TableRestorePlan(...), chunk_size), each chunk as hex."""
    cli = _hs("admin.cli")
    plan = cli.TableRestorePlan(
        columns=[],
        dropped_field_indices=tuple(_arg(a, "dropped", list)),
        source_field_count=_arg(a, "source_field_count", int),
    )
    src = io.BytesIO(bytes.fromhex(_arg(a, "data_hex", str)))
    return [chunk.hex() for chunk in cli._iter_stripped_copy(src, plan, _arg(a, "chunk_size", int))]


def seeds():
    sig = b"PGCOPY\n\xff\r\n\x00".hex()
    header = sig + "00000000" + "00000000"
    tup = "0002" + "00000001" + "41" + "ffffffff"
    fn = "admin.iter_stripped_copy"
    return [
        (fn, {"data_hex": header + tup + "ffff", "dropped": [0], "source_field_count": 2, "chunk_size": 1 << 20}, "ok"),
        (fn, {"data_hex": header + tup + tup + "ffff", "dropped": [1], "source_field_count": 2, "chunk_size": 1}, "ok"),
        (fn, {"data_hex": "00" + header, "dropped": [1], "source_field_count": 2, "chunk_size": 1 << 20}, "ValueError"),
        (fn, {"data_hex": header + tup + "ffff", "dropped": [1], "source_field_count": 3, "chunk_size": 1 << 20}, "ValueError"),
        (fn, {"data_hex": header + "0002", "dropped": [1], "source_field_count": 2, "chunk_size": 1 << 20}, "ValueError"),
    ]
