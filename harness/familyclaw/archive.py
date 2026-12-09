"""Reads tables of the private familyclaw pg_dump archive and maps stored retain items to API items (plan P2.3)."""

import json
import os
import re
import subprocess
from datetime import UTC, datetime
from pathlib import Path

BANK = "family"
PG_RESTORE = Path(os.environ.get("HS_PG_BIN", Path.home() / ".pg0/installation/18.7.0/bin")) / "pg_restore"
_ESC = {"b": "\b", "f": "\f", "n": "\n", "r": "\r", "t": "\t", "v": "\v"}
# task_payload.contents keys that are MemoryItem fields under the same name; event_date is the item's timestamp.
_SAME_NAME = ("content", "context", "metadata", "document_id", "entities", "resolve_entities", "tags",
              "observation_scopes", "update_mode", "strategy")
ITEM_FIELDS = frozenset(_SAME_NAME) | {"timestamp"}


def _unescape(field):
    if field == r"\N":
        return None

    def sub(m):
        s = m.group(1)
        if s[0] in _ESC:
            return _ESC[s[0]]
        if s[0] == "x":
            return chr(int(s[1:], 16))
        if s[0].isdigit():
            return chr(int(s, 8))
        return s

    return re.sub(r"\\(x[0-9a-fA-F]{1,2}|[0-7]{1,3}|.)", sub, field)


def tables(dump, names):
    """Rows of the named public tables as dicts of COPY text values (None for NULL)."""
    args = [str(PG_RESTORE), "-a", "-f", "-"] + [a for t in names for a in ("-t", t)] + [str(dump)]
    text = subprocess.run(args, capture_output=True, text=True, check=True).stdout
    out, cols, name = {t: [] for t in names}, None, None
    for line in text.split("\n"):
        if cols is None:
            m = re.match(r"COPY public\.(\w+) \((.*)\) FROM stdin;$", line)
            if m:
                name, cols = m.group(1), [c.strip() for c in m.group(2).split(",")]
            continue
        if line == "\\.":
            cols = None
            continue
        out[name].append(dict(zip(cols, (_unescape(f) for f in line.split("\t")))))
    return out


def parse_ts(s):
    return datetime.fromisoformat(s).astimezone(UTC)


def retain_ops(arch):
    """The bank's child retain operations in created_at order."""
    ops = [o for o in arch["async_operations"] if o["operation_type"] == "retain" and o["bank_id"] == BANK]
    return sorted(ops, key=lambda o: (parse_ts(o["created_at"]), o["operation_id"]))


def api_item(stored):
    """The MemoryItem whose retain request stores `stored` as its content dict."""
    item = {}
    for k, v in stored.items():
        if k == "event_date":
            item["timestamp"] = "unset" if v is None else v
        elif k in _SAME_NAME:
            item[k] = v
        else:
            raise ValueError(f"stored retain item key {k!r} has no MemoryItem field")
    return item


def stored_item(item):
    """Inverse of api_item for the keys the retain handler copies."""
    out = {}
    for k, v in item.items():
        if k == "timestamp":
            out["event_date"] = None if v == "unset" else v
        else:
            out[k] = v
    return out


def payload_contents(op):
    return json.loads(op["task_payload"])["contents"]
