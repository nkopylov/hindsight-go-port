"""admin.* oracle functions (internal/admin, plan P6.3)."""

from oracle_fns import _arg, _hs, fn


@fn("admin.strip_binary_copy_fields")
def _strip(a):
    """_strip_binary_copy_fields(bytes.fromhex(data_hex), TableRestorePlan(...)) as hex."""
    cli = _hs("admin.cli")
    plan = cli.TableRestorePlan(
        columns=[],
        dropped_field_indices=tuple(_arg(a, "dropped", list)),
        source_field_count=_arg(a, "source_field_count", int),
    )
    return cli._strip_binary_copy_fields(bytes.fromhex(_arg(a, "data_hex", str)), plan).hex()


def seeds():
    sig = b"PGCOPY\n\xff\r\n\x00".hex()
    header = sig + "00000000" + "00000000"
    tup = "0002" + "00000001" + "41" + "ffffffff"
    return [
        ("admin.strip_binary_copy_fields", {"data_hex": header + tup + "ffff", "dropped": [0], "source_field_count": 2}, "ok"),
        ("admin.strip_binary_copy_fields", {"data_hex": header + tup + "ffff", "dropped": [], "source_field_count": 9}, "ok"),
        ("admin.strip_binary_copy_fields", {"data_hex": "00" + header, "dropped": [1], "source_field_count": 2}, "ValueError"),
        ("admin.strip_binary_copy_fields", {"data_hex": header + tup + "ffff", "dropped": [1], "source_field_count": 3}, "ValueError"),
        ("admin.strip_binary_copy_fields", {"data_hex": header + "0002", "dropped": [1], "source_field_count": 2}, "error"),
    ]
