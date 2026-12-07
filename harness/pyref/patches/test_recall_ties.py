"""RP-3c check (plan phase 3 P3.0): the graph arm's order is content-determined with the patch, and not without it.

  .venv-ref/bin/python -I harness/pyref/patches/test_recall_ties.py --snapshot DUMP
      [--queries 120] [--budget 300] [--seeds 0,1,2,3] [--out runs/p3/recall-ties]

DUMP is a pg_dump -Fc archive of a phase-0 corpus database with semantic links (runs/p023/dumps/*.dump). The
script restores it into a scratch cluster (harness/pg/postgresql.exact.conf), copies it and maps every uuid value
of the copy to md5('hsperm:' || uuid) (keys and references alike, co-occurrence pairs kept ordered, so the copy holds the same graph under other ids
and another heap order), then runs LinkExpansionRetriever.retrieve on --queries stored embeddings (spread over the
banks and fact types in content order) for every PYTHONHASHSEED in --seeds on both databases, once with the
patched module of .venv-ref and once with the 1.3.0 module. Each result is written as its content label (the tie
key without the id) and repr(activation).

Exit 0 when every patched run gives the same labels and activations for every query, and the 1.3.0 runs differ
on at least one query (otherwise the check is not sensitive). The runs are child processes started without -I:
-I ignores PYTHONHASHSEED. <out>/report.json holds the counts.
"""

import argparse
import asyncio
import itertools
import json
import os
import shutil
import socket
import subprocess
import sys
import time
from pathlib import Path

HERE = Path(__file__).resolve().parent
ROOT = HERE.parents[2]
PERM_DB = "perm"
SNAP_DB = "snap"
USER = "hindsight"


def pg_bin() -> Path:
    if os.environ.get("HSREF_PG_BIN"):
        return Path(os.environ["HSREF_PG_BIN"])
    pg0 = Path.home() / ".pg0" / "installation" / "18.7.0" / "bin"
    return pg0 if (pg0 / "postgres").exists() else Path("/usr/lib/postgresql/18/bin")


def free_port() -> int:
    with socket.socket() as s:
        s.bind(("127.0.0.1", 0))
        return s.getsockname()[1]


class Cluster:
    def __init__(self, base: Path):
        self.bin = pg_bin()
        self.data = base / "pgdata"
        self.port = free_port()
        self.env = {"PATH": "/usr/bin:/bin", "TZ": "UTC", "LC_ALL": "en_US.UTF-8"}
        self.proc = None

    def url(self, db: str) -> str:
        return f"postgresql://{USER}@127.0.0.1:{self.port}/{db}"

    def start(self) -> None:
        subprocess.run([self.bin / "initdb", "-D", self.data, "-U", USER, "--auth=trust", "--encoding=UTF8",
                        "--locale=en_US.UTF-8", "--no-sync"], env=self.env, check=True, capture_output=True)
        shutil.copy(ROOT / "harness" / "pg" / "postgresql.exact.conf", self.data / "harness-exact.conf")
        with (self.data / "postgresql.conf").open("a") as f:
            f.write("\ninclude 'harness-exact.conf'\n")
        log = (self.data.parent / "postgres.log").open("w")
        self.proc = subprocess.Popen([self.bin / "postgres", "-D", self.data, "-c", f"port={self.port}",
                                      "-c", "listen_addresses=127.0.0.1", "-c", "unix_socket_directories="],
                                     env=self.env, stdout=log, stderr=log)
        for _ in range(600):
            if subprocess.run([self.bin / "pg_isready", "-h", "127.0.0.1", "-p", str(self.port)],
                              capture_output=True, check=False).returncode == 0:
                return
            time.sleep(0.1)
        raise SystemExit("postgres did not start")

    def psql(self, db: str, sql: str) -> str:
        p = subprocess.run([self.bin / "psql", "-X", "-q", "-At", "-v", "ON_ERROR_STOP=1", "-d", self.url(db),
                            "-c", sql], env=self.env, capture_output=True, text=True, check=False)
        if p.returncode:
            raise SystemExit(f"psql {db}: {p.stderr}")
        return p.stdout

    def stop(self) -> None:
        if self.proc and self.proc.poll() is None:
            self.proc.terminate()
            self.proc.wait(60)


PERMUTE = r"""
SET session_replication_role = replica;
DO $$
DECLARE c record;
BEGIN
  FOR c IN
    SELECT n.nspname, cl.relname, a.attname, t.typname
    FROM pg_attribute a
    JOIN pg_class cl ON cl.oid = a.attrelid AND cl.relkind = 'r'
    JOIN pg_namespace n ON n.oid = cl.relnamespace
    JOIN pg_type t ON t.oid = a.atttypid
    WHERE t.typname IN ('uuid', '_uuid') AND a.attnum > 0 AND NOT a.attisdropped
      AND n.nspname NOT IN ('pg_catalog', 'information_schema')
      AND NOT (cl.relname = 'entity_cooccurrences' AND a.attname IN ('entity_id_1', 'entity_id_2'))
    ORDER BY 1, 2, 3
  LOOP
    IF c.typname = 'uuid' THEN
      EXECUTE format('UPDATE %I.%I SET %I = md5(''hsperm:'' || %I::text)::uuid WHERE %I IS NOT NULL',
                     c.nspname, c.relname, c.attname, c.attname, c.attname);
    ELSE
      EXECUTE format('UPDATE %I.%I SET %I = ARRAY(SELECT md5(''hsperm:'' || e::text)::uuid '
                     'FROM unnest(%I) WITH ORDINALITY u(e, o) ORDER BY o) WHERE %I IS NOT NULL',
                     c.nspname, c.relname, c.attname, c.attname, c.attname);
    END IF;
  END LOOP;
END $$;
UPDATE entity_cooccurrences SET
  entity_id_1 = least(md5('hsperm:' || entity_id_1::text)::uuid, md5('hsperm:' || entity_id_2::text)::uuid),
  entity_id_2 = greatest(md5('hsperm:' || entity_id_1::text)::uuid, md5('hsperm:' || entity_id_2::text)::uuid);
"""

QUERIES = r"""
SELECT json_agg(q ORDER BY q.bank_id, q.fact_type, q.text COLLATE "C", q.mentioned_at, q.occurred_start)
FROM (
  SELECT bank_id, fact_type, text, mentioned_at, occurred_start, embedding::text AS embedding
  FROM memory_units
  WHERE embedding IS NOT NULL AND fact_type IN ('world', 'experience', 'observation')
) q
"""


def pick(rows: list[dict], n: int) -> list[dict]:
    if len(rows) <= n:
        return rows
    step = len(rows) / n
    return [rows[int(i * step)] for i in range(n)]


def run_child(dsn: str, variant: str, seed: int, queries: Path, budget: int, out: Path) -> list:
    env = {"PATH": "/usr/bin:/bin", "HOME": os.environ.get("HOME", "/tmp"), "TZ": "UTC", "PYTHONHASHSEED": str(seed),
           "HINDSIGHT_API_DATABASE_URL": dsn, "HINDSIGHT_API_EMBEDDINGS_PROVIDER": "openai",
           "HINDSIGHT_API_RERANKER_PROVIDER": "flashrank", "HINDSIGHT_API_LINK_EXPANSION_TIMEOUT": "60",
           "HINDSIGHT_API_DB_STATEMENT_TIMEOUT": "0", "HINDSIGHT_API_DB_MAX_PARALLEL_WORKERS_PER_GATHER": "0"}
    log = out / f"child-{variant}-{seed}-{dsn.rsplit('/', 1)[1]}.log"
    with log.open("w") as f:
        p = subprocess.run([sys.executable, "-s", "-P", str(Path(__file__).resolve()), "--child", variant, "--dsn", dsn,
                            "--queries-file", str(queries), "--budget", str(budget)],
                           env=env, stdout=subprocess.PIPE, stderr=f, check=False)
    if p.returncode:
        raise SystemExit(f"child {variant} seed {seed} {dsn}: exit {p.returncode} (see {log})")
    return json.loads(p.stdout)


async def child(variant: str, dsn: str, queries_file: str, budget: int) -> None:
    sys.path.insert(0, str(HERE))
    import recall_ties

    if variant == "pristine":
        mod = recall_ties.pristine_link_expansion()
    else:
        recall_ties.check_installed()
        from hindsight_api.engine.memories.pg import link_expansion as mod
    from hindsight_api.engine.db.postgresql import PostgreSQLBackend

    queries = json.loads(Path(queries_file).read_text())
    backend = PostgreSQLBackend()
    await backend.initialize(dsn, min_size=1, max_size=1)
    retriever = mod.LinkExpansionRetriever()
    out = []
    try:
        for q in queries:
            g = await retriever.retrieve(backend, q["embedding"], q["bank_id"], q["fact_type"], budget)
            out.append([[recall_ties.content_label(r), repr(r.activation)] for r in g.results])
    finally:
        await backend.shutdown()
    sys.stdout.write(json.dumps(out, ensure_ascii=False))


def has_tie(rows: list) -> bool:
    return any(a[1] == b[1] for a, b in itertools.pairwise(rows))


def main() -> int:
    ap = argparse.ArgumentParser()
    ap.add_argument("--snapshot")
    ap.add_argument("--queries", type=int, default=120)
    ap.add_argument("--budget", type=int, default=300)
    ap.add_argument("--seeds", default="0,1,2,3")
    ap.add_argument("--out", default=str(ROOT / "runs" / "p3" / "recall-ties"))
    ap.add_argument("--child")
    ap.add_argument("--dsn")
    ap.add_argument("--queries-file")
    a = ap.parse_args()
    if a.child:
        asyncio.run(child(a.child, a.dsn, a.queries_file, a.budget))
        return 0
    if not a.snapshot:
        ap.error("--snapshot is required")

    sys.path.insert(0, str(HERE))
    import recall_ties

    recall_ties.check_installed()
    out = Path(a.out)
    if out.exists():
        shutil.rmtree(out)
    out.mkdir(parents=True)
    seeds = [int(s) for s in a.seeds.split(",")]
    cl = Cluster(out)
    cl.start()
    try:
        cl.psql("postgres", f"CREATE DATABASE {SNAP_DB}")
        subprocess.run([cl.bin / "pg_restore", "--no-owner", "--no-acl", "-d", cl.url(SNAP_DB), a.snapshot],
                       env=cl.env, check=True, capture_output=True)
        cl.psql("postgres", f"CREATE DATABASE {PERM_DB} TEMPLATE {SNAP_DB}")
        cl.psql(PERM_DB, PERMUTE)
        for db in (SNAP_DB, PERM_DB):
            cl.psql(db, "ANALYZE")
        if cl.psql(SNAP_DB, "SELECT min(id::text) FROM memory_units") == cl.psql(PERM_DB, "SELECT min(id::text) FROM memory_units"):
            raise SystemExit("the copy kept its uuids")
        links = int(cl.psql(SNAP_DB, "SELECT count(*) FROM memory_links WHERE link_type = 'semantic'"))
        if links == 0:
            raise SystemExit(f"{a.snapshot}: no semantic links")
        queries = pick(json.loads(cl.psql(SNAP_DB, QUERIES)), a.queries)
        qfile = out / "queries.json"
        qfile.write_text(json.dumps(queries))

        results = {}
        for variant in ("patched", "pristine"):
            for seed in seeds:
                for db in (SNAP_DB, PERM_DB):
                    results[(variant, seed, db)] = run_child(cl.url(db), variant, seed, qfile, a.budget, out)
    finally:
        cl.stop()

    def differing(variant: str) -> list[int]:
        runs = [v for k, v in sorted(results.items()) if k[0] == variant]
        return [i for i in range(len(queries)) if any(r[i] != runs[0][i] for r in runs[1:])]

    base = results[("patched", seeds[0], SNAP_DB)]
    report = {
        "snapshot": os.path.basename(a.snapshot),
        "semantic_links": links,
        "queries": len(queries),
        "queries_by_fact_type": {t: sum(q["fact_type"] == t for q in queries) for t in ("world", "experience", "observation")},
        "budget": a.budget,
        "hash_seeds": seeds,
        "databases": [SNAP_DB, PERM_DB + " (uuids mapped to md5('hsperm:' || uuid))"],
        "runs_per_variant": 2 * len(seeds),
        "nonempty_queries": sum(bool(r) for r in base),
        "results": sum(len(r) for r in base),
        "queries_with_equal_activations": sum(has_tie(r) for r in base),
        "patched_differing_queries": differing("patched"),
        "pristine_differing_queries": len(differing("pristine")),
    }
    ok = len(queries) >= 100 and not report["patched_differing_queries"] and report["pristine_differing_queries"] > 0
    report["ok"] = ok
    (out / "report.json").write_text(json.dumps(report, indent=2) + "\n")
    print(json.dumps(report, indent=2))
    print("recall_ties: " + ("ok" if ok else "FAIL"))
    return 0 if ok else 1


if __name__ == "__main__":
    sys.exit(main())
