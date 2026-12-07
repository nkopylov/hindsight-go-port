"""Describe the values asyncpg returns for one query, as TestRecordsVsAsyncpg compares them.

Run: $REF_PY -I asyncpg_values.py <database url> <sql>  ->  one JSON object per row on stdout.
"""

import asyncio
import datetime
import decimal
import json
import sys
import uuid

import asyncpg
import pydantic_core


def describe(v):
    if v is None:
        return {"t": "NoneType"}
    if isinstance(v, bool):
        return {"t": "bool", "v": v}
    if isinstance(v, int):
        return {"t": "int", "v": str(v)}
    if isinstance(v, float):
        return {"t": "float", "v": repr(v)}
    if isinstance(v, str):
        try:
            parsed = json.dumps(json.loads(v))
        except ValueError:
            parsed = None
        return {"t": "str", "v": v, "parsed": parsed}
    if isinstance(v, datetime.datetime):
        return {"t": "datetime", "iso": v.isoformat(), "pydantic": pydantic_core.to_json(v).decode()}
    if isinstance(v, uuid.UUID):
        return {"t": "UUID", "v": str(v)}
    if isinstance(v, decimal.Decimal):
        return {"t": "Decimal", "v": str(v)}
    if isinstance(v, bytes):
        return {"t": "bytes", "v": v.hex()}
    if isinstance(v, list):
        return {"t": "list", "v": [describe(x) for x in v]}
    return {"t": type(v).__name__, "v": repr(v)}


async def main(url, sql):
    conn = await asyncpg.connect(url, statement_cache_size=0)
    try:
        await conn.execute("SET TimeZone = 'Europe/Berlin'")
        for row in await conn.fetch(sql):
            print(json.dumps([[k, describe(v)] for k, v in row.items()]))
    finally:
        await conn.close()


asyncio.run(main(sys.argv[1], sys.argv[2]))
