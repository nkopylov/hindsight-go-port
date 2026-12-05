"""Reference answers for internal/db/dburl: reads a JSON list of URLs on stdin, prints a JSON
list of {libpq, pg0, app} objects (an exception becomes {"error": class name})."""

import json
import sys

from hindsight_api.db_url import to_libpq_url
from hindsight_api.engine.db.postgresql import application_name_from_dsn
from hindsight_api.pg0 import parse_pg0_url


def guard(f, *a):
    try:
        return f(*a)
    except Exception as e:
        return {"error": type(e).__name__}


def pg0(url):
    p = parse_pg0_url(url)
    return {
        "is_pg0": p.is_pg0,
        "instance": p.instance_name,
        "port": p.port,
        "username": p.username,
        "password": p.password,
        "config": [list(kv) for kv in p.config.items()] if p.config is not None else None,
    }


out = []
for url in json.load(sys.stdin):
    out.append({"libpq": guard(to_libpq_url, url), "pg0": guard(pg0, url), "app": guard(application_name_from_dsn, url)})
json.dump(out, sys.stdout)
