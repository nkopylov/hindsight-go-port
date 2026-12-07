"""SQL goldens for the recall arms (plan phase 3 P3.4, P3.5; gate G3-B).

Run: .venv-ref/bin/python -I tools/pyoracle/gen_recall_sql.py --grid a --out testdata/recall/sql/a
     .venv-ref/bin/python -I tools/pyoracle/gen_recall_sql.py --grid all --out testdata/recall/sql

The real recall functions run against a fake asyncpg pool that records every (sql, args) pair and
answers from canned rows, so both the pure arm builders and the f-strings inside pg/recall.py are
captured. Each grid is a fixed-seed sample of request shapes; a case file holds the inputs, the
environment overrides the config was built from, and the statements in execution order. Args are
encoded as {"float": repr}, {"datetime": isoformat()} or plain JSON values.

--pristine imports the unpatched package of tag v1.3.0 (git archive of reference/, checked against
harness/ref/hindsight_api.sha256) instead of the refpatched venv;
--pristine-check generates both and requires them to differ only where refpatch 08 (RP-3h) edits
the SQL text (plan section 1.3 item 4).
"""

import argparse
import asyncio
import contextlib
import datetime as dt
import hashlib
import io
import json
import os
import pathlib
import random
import subprocess
import sys
import tarfile
import tempfile
import types
import uuid
import zlib

ROOT = pathlib.Path(__file__).resolve().parents[2]
TAG = "v1.3.0"
CASES_PER_FILE = 100

RP3H_PRISTINE = (
    "                    FROM {links} ml\n"
    "                    WHERE ml.from_unit_id = src.from_unit_id\n"
    "                      AND ml.link_type IN ('temporal', 'causes', 'caused_by', 'enables', 'prevents')\n"
    "                      AND ml.weight >= 0.1\n"
    "                    ORDER BY ml.weight DESC\n"
)
RP3H_PATCHED = (
    "                    FROM {links} ml\n"
    "                    JOIN {units} mt ON mt.id = ml.to_unit_id\n"
    "                    WHERE ml.from_unit_id = src.from_unit_id\n"
    "                      AND ml.link_type IN ('temporal', 'causes', 'caused_by', 'enables', 'prevents')\n"
    "                      AND ml.weight >= 0.1\n"
    '                    ORDER BY ml.weight DESC, mt.text COLLATE "C", mt.fact_type, mt.occurred_start NULLS FIRST,\n'
    "                             mt.mentioned_at NULLS FIRST, ml.link_type, ml.to_unit_id\n"
)


def _pristine_tree(dest):
    """Extract hindsight_api of TAG into dest and return the directory to put on sys.path."""
    arc = subprocess.run(
        ["git", "-C", str(ROOT / "reference"), "archive", "--format=tar", TAG, "hindsight-api-slim/hindsight_api"],
        capture_output=True,
        check=True,
    ).stdout
    with tarfile.open(fileobj=io.BytesIO(arc)) as tar:
        tar.extractall(dest, filter="data")
    base = pathlib.Path(dest) / "hindsight-api-slim"
    for line in (ROOT / "harness" / "ref" / "hindsight_api.sha256").read_text().splitlines():
        digest, _, rel = line.partition("  ")
        path = base / rel
        if not path.is_file() or hashlib.sha256(path.read_bytes()).hexdigest() != digest:
            sys.exit(f"gen_recall_sql: {TAG}:{rel} does not match harness/ref/hindsight_api.sha256")
    return base


def _encode(v):
    if v is None or isinstance(v, (bool, int, str)):
        return v
    if isinstance(v, float):
        return {"float": repr(v)}
    if isinstance(v, dt.datetime):
        return {"datetime": v.isoformat()}
    if isinstance(v, uuid.UUID):
        return str(v)
    if isinstance(v, (list, tuple)):
        return [_encode(x) for x in v]
    raise TypeError(f"cannot encode {type(v).__name__}")


# ---- fake asyncpg -------------------------------------------------------------------------------


class _Conn:
    backend_type = "postgresql"

    def __init__(self, respond):
        self.calls = []
        self._respond = respond

    async def fetch(self, sql, *args):
        kind = _kind(sql)
        call = {"kind": kind, "sql": sql, "args": _encode(list(args))}
        self.calls.append(call)
        return self._respond(kind, args, call)


class _Pool:
    _wraps_backend = True

    def __init__(self, conn):
        self._conn = conn

    @contextlib.asynccontextmanager
    async def acquire(self):
        yield self._conn


def _kind(sql):
    if "FROM pg_stats" in sql:
        return "bm25_term_df"
    if "'semantic' AS source" in sql:
        return "semantic_bm25"
    if "unnest($2::uuid[]) AS src(from_unit_id)" in sql:
        return "temporal_neighbors"
    if "occurred_start <= $4 AND occurred_end >= $3" in sql:
        return "temporal_pool"
    raise AssertionError(f"unexpected statement: {sql[:120]!r}")


class _GraphStub:
    async def retrieve(self, **kw):
        return types.SimpleNamespace(results=[])


# ---- grid A: semantic + BM25 UNION, term selection, temporal pool and spreading ------------------

FACT_TYPE_SETS = [
    ["world"],
    ["experience"],
    ["observation"],
    ["world", "experience"],
    ["world", "observation"],
    ["experience", "observation"],
    ["observation", "world"],
    ["world", "experience", "observation"],
    ["experience", "world", "observation"],
    ["observation", "experience", "world"],
]
TAG_SETS = [None, [], ["work"], ["work", "family"], ["тег:семья", "Ärger", "user:bob"], ["a'b", "c d"]]
MATCHES = ["any", "all", "any_strict", "all_strict", "exact"]
GROUP_SETS = [
    None,
    [],
    [{"tags": ["work"]}],
    [{"tags": ["a", "b"], "match": "all_strict"}],
    [{"or": [{"tags": ["x"]}, {"not": {"tags": ["y"], "match": "any_strict"}}]}],
    [
        {"and": [{"tags": ["p"], "match": "exact"}, {"or": [{"tags": ["q"]}, {"tags": ["r", "s"], "match": "all"}]}]},
        {"tags": ["z"], "match": "any"},
    ],
    [{"not": {"and": [{"tags": ["u"]}, {"tags": ["v"], "match": "exact"}]}}],
    [{"tags": ["проект:альфа"], "match": "all_strict"}, {"tags": ["tag"], "match": "any_strict"}],
]
QUERIES = [
    "What did Alice say about the project?",
    "Что Маша говорила про отпуск в августе?",
    "Wann hat Jörg über die Größe des Gartens gesprochen?",
    "!!! ??? ...",
    "",
    "   \t\n",
    "hello",
    "Café naïve résumé déjà vu — coöperate",
    "emoji 🎉 party 🎉 tonight, with 👩‍💻 coders",
    "combining é and ä marks; ДЖ́ and ﬁ ligature",
    "one two three four five six seven eight nine ten eleven twelve thirteen fourteen fifteen sixteen",
    "the quick brown fox jumps over the lazy dog while the cat sleeps and the bird sings in the tall old tree",
    "Как прошла встреча с командой во вторник и что решили про бюджет на следующий квартал и найм новых людей",
    "Was haben wir am Montag über das Budget, die Planung, die Reise nach Berlin und den neuen Vertrag mit der Firma besprochen?",
    "a a a a a a a a a a a a a a a a a a b",
    "snake_case_token and CamelCase plus x²³ and ½ and ٣٤٥ digits",
    "ǅungla İstanbul ΣΊΣΥΦΟΣ straße",
    "x" * 40 + " " + " ".join(f"w{i}" for i in range(30)),
    "under_score __init__ 12:30 2024-05-06 v1.2.3 e-mail foo@bar.com",
    "line1\x1cline2\x1dline3\x1eline4\x1fline5\x85line6 line7　line8\xa0end",
]
LIMITS = [1, 5, 20, 21, 100, 300, 1000]
MIN_SEMANTIC = [None, None, 0.0, 0.3, 0.25, 0.5, 1e-05, 0.1 + 0.2, 1.0, 0.2999999999999]
MIN_KEYWORD = [None, None, 0.0, 0.5, 1e-05, 2.5, 0.1 + 0.2]
ENVS = [
    {},
    {},
    {},
    {"HINDSIGHT_API_BM25_SELECTIVE_TERMS": "false"},
    {"HINDSIGHT_API_BM25_MAX_QUERY_TERMS": "4"},
    {"HINDSIGHT_API_BM25_MAX_QUERY_TERMS": "0"},
    {"HINDSIGHT_API_SEMANTIC_MIN_SIMILARITY": "0.5"},
    {"HINDSIGHT_API_GRAPH_SEED_MIN_SIMILARITY": "0.2", "HINDSIGHT_API_BM25_MIN_SCORE": "0.25"},
    {"HINDSIGHT_API_TEXT_SEARCH_EXTENSION_NATIVE_LANGUAGE": "german"},
]
UTC = dt.UTC
WINDOW_BOUNDS = [
    dt.datetime(2024, 3, 1, 0, 0, 0),
    dt.datetime(2024, 3, 31, 23, 59, 59, 999999),
    dt.datetime(2024, 3, 1, tzinfo=UTC),
    dt.datetime(2024, 3, 8, 12, 30, tzinfo=UTC),
    dt.datetime(2024, 3, 15, 9, 0, tzinfo=dt.timezone(dt.timedelta(hours=2))),
    dt.datetime(2023, 12, 31, 23, 0, tzinfo=dt.timezone(dt.timedelta(hours=-5, minutes=-30))),
]
CREATED_BOUNDS = [
    dt.datetime(2024, 1, 1, tzinfo=UTC),
    dt.datetime(2024, 6, 30, 12, 0, 0, 123456, tzinfo=UTC),
    dt.datetime(2024, 2, 2, 2, 2, 2),
    dt.datetime(2024, 4, 1, 8, 0, tzinfo=dt.timezone(dt.timedelta(hours=3))),
]


def _grid_a_cases(n):
    rng = random.Random(20261207)
    cases = []
    for i in range(n):
        window = None
        if rng.random() < 0.55:
            a, b = rng.choice(WINDOW_BOUNDS), rng.choice(WINDOW_BOUNDS)
            if rng.random() < 0.1:
                b = a
            window = (a, b)
        after = rng.choice(CREATED_BOUNDS) if rng.random() < 0.35 else None
        before = rng.choice(CREATED_BOUNDS) if rng.random() < 0.35 else None
        emb = [round(rng.uniform(-1, 1), rng.choice([3, 6, 17])) for _ in range(rng.choice([3, 4, 8]))]
        cases.append(
            {
                "id": f"a{i:04d}",
                "env": rng.choice(ENVS),
                "input": {
                    "bank_id": rng.choice(["bank-1", "hermes", "Bank 'quoted'", "банк"]),
                    "fact_types": rng.choice(FACT_TYPE_SETS),
                    "query_embedding": str(emb),
                    "query_text": rng.choice(QUERIES),
                    "limit": rng.choice(LIMITS),
                    "temporal_window": window,
                    "temporal_semantic_threshold": rng.choice([0.1, 0.1, 0.0, 0.25]),
                    "tags": rng.choice(TAG_SETS),
                    "tags_match": rng.choice(MATCHES),
                    "tag_groups": rng.choice(GROUP_SETS),
                    "created_after": after,
                    "created_before": before,
                    "min_semantic": rng.choice(MIN_SEMANTIC),
                    "min_keyword": rng.choice(MIN_KEYWORD),
                    "enable_text_search": rng.random() < 0.6,
                    "enable_graph": rng.random() < 0.7,
                },
                "canned": {
                    "term_df": rng.choice(["rows", "rows", "rows", "empty", "error", "no_lexeme"]),
                    "pool_rows": rng.choice([0, 3, 10, 11, 25, 60]),
                    "neighbor_rounds": rng.choice([0, 1, 2, 3]),
                    "seed": rng.getrandbits(32),
                },
            }
        )
    return cases


def _df_rows(tokens, mode):
    rows = []
    for i, tok in enumerate(tokens, start=1):
        h = zlib.crc32(tok.encode("utf-8"))
        has = mode != "no_lexeme" and h % 5 != 0
        rows.append({"ord": i, "has_lexeme": has, "df": (h % 97) / 1000.0 if has else 0.0})
    return rows


def _uuid(rng):
    return str(uuid.UUID(int=rng.getrandbits(128), version=4))


def _unit_row(rng, ft, window):
    lo, hi = window
    lo = lo if lo.tzinfo else lo.replace(tzinfo=UTC)
    hi = hi if hi.tzinfo else hi.replace(tzinfo=UTC)
    span = max((hi - lo).total_seconds(), 1.0)

    def when():
        r = rng.random()
        if r < 0.2:
            return None
        return lo + dt.timedelta(seconds=rng.uniform(-0.2, 1.2) * span)

    start, end = when(), when()
    if start and end and end < start:
        start, end = end, start
    return {
        "id": _uuid(rng),
        "text": rng.choice(["Alice met Bob", "Маша в отпуске", "Jörg plant den Garten", "x"])
        + f" #{rng.randrange(50)}",
        "context": rng.choice([None, "chat", "email"]),
        "event_date": when(),
        "occurred_start": start,
        "occurred_end": end,
        "mentioned_at": when(),
        "fact_type": ft,
        "proof_count": rng.randrange(1, 4),
        "document_id": rng.choice([None, "doc-1"]),
        "chunk_id": rng.choice([None, "doc-1_0"]),
        "tags": rng.choice([None, [], ["work"], ["b", "a"]]),
        "metadata": None,
        "similarity": rng.uniform(0.1, 1.0),
    }


def _responder(case):
    canned = case["canned"]
    rng = random.Random(canned["seed"])
    window = case["input"]["temporal_window"]
    fact_types = case["input"]["fact_types"]
    rounds = {"left": canned["neighbor_rounds"]}

    def respond(kind, args, call):
        if kind == "bm25_term_df":
            mode = canned["term_df"]
            if mode == "error":
                call["response"] = {"error": "UndefinedTable"}
                raise RuntimeError("canned pg_stats failure")
            rows = [] if mode == "empty" else _df_rows(list(args[0]), mode)
            call["response"] = {"rows": [dict(r, df=_encode(r["df"])) for r in rows]}
            return rows
        if kind == "semantic_bm25":
            return []
        if kind == "temporal_pool":
            return [_unit_row(rng, rng.choice(fact_types), window) for _ in range(canned["pool_rows"])]
        if rounds["left"] <= 0:
            return []
        rounds["left"] -= 1
        out = []
        for src in args[1]:
            for _ in range(rng.randrange(0, 4)):
                row = _unit_row(rng, args[2], window)
                row["from_unit_id"] = src
                row["weight"] = rng.uniform(0.1, 1.0)
                row["link_type"] = rng.choice(["temporal", "causes", "caused_by", "enables", "prevents"])
                out.append(row)
        return out

    return respond


def _config_for(env):
    from hindsight_api import config as cfg

    for k in [k for k in os.environ if k.startswith("HINDSIGHT_API_")]:
        del os.environ[k]
    os.environ.update(env)
    cfg.clear_config_cache()
    c = cfg.get_config()
    return {
        "semantic_min_similarity": _encode(c.semantic_min_similarity),
        "bm25_min_score": _encode(c.bm25_min_score),
        "graph_seed_min_similarity": _encode(c.graph_seed_min_similarity),
        "bm25_max_query_terms": c.bm25_max_query_terms,
        "bm25_selective_terms": c.bm25_selective_terms,
        "text_search_extension": c.text_search_extension,
        "text_search_extension_native_language": c.text_search_extension_native_language,
        "database_schema": c.database_schema,
    }


async def _run_a(case):
    from hindsight_api.engine.memories.postgres import PostgresMemories
    from hindsight_api.engine.search import retrieval
    from hindsight_api.engine.search.tags import TagGroup
    from pydantic import TypeAdapter

    inp = case["input"]
    conn = _Conn(_responder(case))
    groups = inp["tag_groups"]
    if groups is not None:
        groups = TypeAdapter(list[TagGroup]).validate_python(groups)
    retrieval.get_default_graph_retriever = lambda: _GraphStub()
    await PostgresMemories({}).recall_unified(
        conn=_Pool(conn),
        bank_id=inp["bank_id"],
        fact_types=list(inp["fact_types"]),
        query_embedding=inp["query_embedding"],
        query_text=inp["query_text"],
        limit=inp["limit"],
        temporal_window=inp["temporal_window"],
        temporal_semantic_threshold=inp["temporal_semantic_threshold"],
        tags=inp["tags"],
        tags_match=inp["tags_match"],
        tag_groups=groups,
        created_after=inp["created_after"],
        created_before=inp["created_before"],
        min_semantic=inp["min_semantic"],
        min_keyword=inp["min_keyword"],
        enable_text_search=inp["enable_text_search"],
        enable_graph=inp["enable_graph"],
    )
    return conn.calls


def _grid_a(n=1200):
    out = []
    for case in _grid_a_cases(n):
        config = _config_for(case["env"])
        calls = asyncio.run(_run_a(case))
        inp = dict(case["input"])
        if inp["temporal_window"] is not None:
            inp["temporal_window"] = list(inp["temporal_window"])
        out.append(
            {
                "id": case["id"],
                "env": case["env"],
                "config": config,
                "input": {k: (_encode(v) if k != "tag_groups" else v) for k, v in inp.items()},
                "statements": calls,
            }
        )
    return out


GRIDS = {"a": _grid_a}


# ---- output -------------------------------------------------------------------------------------


def _write(cases, out_dir):
    out_dir.mkdir(parents=True, exist_ok=True)
    keep = set()
    for start in range(0, len(cases), CASES_PER_FILE):
        name = f"{start // CASES_PER_FILE:03d}.json"
        keep.add(name)
        chunk = cases[start : start + CASES_PER_FILE]
        text = "[\n" + ",\n".join(json.dumps(c, ensure_ascii=False) for c in chunk) + "\n]\n"
        (out_dir / name).write_text(text, encoding="utf-8")
    for stale in out_dir.glob("*.json"):
        if stale.name not in keep:
            stale.unlink()


def _generate(grids):
    return {g: GRIDS[g]() for g in grids}


def _rp3h(sql):
    links, units = "public.memory_links", "public.memory_units"
    return sql.replace(RP3H_PRISTINE.format(links=links), RP3H_PATCHED.format(links=links, units=units))


def _pristine_check(grids, patched):
    with tempfile.TemporaryDirectory(prefix="gen_recall_sql.") as tmp:
        for g in grids:
            subprocess.run(
                [sys.executable, "-I", __file__, "--grid", g, "--out", os.path.join(tmp, g), "--pristine"], check=True
            )
        same = rewritten = 0
        for g in grids:
            pristine = []
            for f in sorted(pathlib.Path(tmp, g).glob("*.json")):
                pristine.extend(json.loads(f.read_text(encoding="utf-8")))
            if len(pristine) != len(patched[g]):
                sys.exit(f"pristine-check: grid {g}: {len(pristine)} cases vs {len(patched[g])}")
            for p, q in zip(pristine, patched[g]):
                if len(p["statements"]) != len(q["statements"]) or p["input"] != q["input"]:
                    sys.exit(f"pristine-check: {q['id']}: statement count or input differs")
                for sp, sq in zip(p["statements"], q["statements"]):
                    if sp == sq:
                        same += 1
                        continue
                    fixed = dict(sp, sql=_rp3h(sp["sql"]))
                    if sp["kind"] != "temporal_neighbors" or fixed != sq:
                        sys.exit(f"pristine-check: {q['id']}: {sp['kind']} differs beyond RP-3h")
                    rewritten += 1
    print(f"pristine-check: ok ({same} statements equal, {rewritten} temporal_neighbors differ only by RP-3h)")


def main():
    ap = argparse.ArgumentParser(description=__doc__.splitlines()[0])
    ap.add_argument("--grid", required=True, choices=[*GRIDS, "all"])
    ap.add_argument("--out", required=True, type=pathlib.Path)
    ap.add_argument("--pristine", action="store_true")
    ap.add_argument("--pristine-check", action="store_true")
    a = ap.parse_args()
    if a.pristine:
        tmp = tempfile.TemporaryDirectory(prefix="gen_recall_sql.v130.")
        sys.path.insert(0, str(_pristine_tree(tmp.name)))
    grids = list(GRIDS) if a.grid == "all" else [a.grid]
    result = json.loads(json.dumps(_generate(grids)))
    for g in grids:
        _write(result[g], a.out / g if a.grid == "all" else a.out)
    if a.pristine_check:
        _pristine_check(grids, result)


if __name__ == "__main__":
    main()
