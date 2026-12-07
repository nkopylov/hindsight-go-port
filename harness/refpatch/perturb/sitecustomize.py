"""Deterministic perturbation for the refpatch proof (plan P0.21, G0.10); never part of a normal run.

hsrun --permute-insert-order puts this directory on PYTHONPATH and sets HSRUN_PERMUTE_INSERT_ORDER to
`reverse` or `perm:<seed>`. PostgreSQLOps.insert_facts_batch then inserts the rows of every batch in that
order and hands the returned ids back in the caller's order, and PostgreSQLOps.bulk_insert_links inserts its
links in that order: the data is the same, only the heap order of memory_units and memory_links (and so every
tie that falls back to physical row order) changes.

hsrun --reverse-unordered sets HSRUN_REVERSE_UNORDERED to a comma list of orders that carry no meaning, each
handed to the reference reversed: `spreading`, the rows of recall's temporal spreading query (the LATERAL link
query, whose outer SELECT has no ORDER BY; another plan may return them so); `obs-sources`, each observation's
source ids as recall reads them (array_agg(DISTINCT) stored them in random-UUID order).
"""

import importlib.abc
import importlib.util
import os
import random
import sys

_MODE = os.environ.get("HSRUN_PERMUTE_INSERT_ORDER", "")
_REVERSE = set(filter(None, os.environ.get("HSRUN_REVERSE_UNORDERED", "").split(",")))
_OPS = "hindsight_api.engine.db.ops_postgresql"
_RECALL = "hindsight_api.engine.memories.pg.recall"
_DOCUMENTS = "hindsight_api.engine.memories.pg.documents"
_TYPES = "hindsight_api.engine.search.types"


def _permutation(n: int) -> list[int]:
    if _MODE == "reverse":
        return list(range(n - 1, -1, -1))
    perm = list(range(n))
    random.Random(int(_MODE.removeprefix("perm:"))).shuffle(perm)
    return perm


def _wrap_ops(module) -> None:
    cls = module.PostgreSQLOps
    orig = cls.insert_facts_batch

    async def insert_facts_batch(self, conn, bank_id, *lists, **kwargs):
        n = len(lists[0])
        perm = _permutation(n)
        ids = await orig(self, conn, bank_id, *[[col[i] for i in perm] for col in lists], **kwargs)
        out = [None] * n
        for k, i in enumerate(perm):
            out[i] = ids[k]
        return out

    cls.insert_facts_batch = insert_facts_batch
    orig_links = cls.bulk_insert_links

    async def bulk_insert_links(self, conn, table, sorted_links, *args, **kwargs):
        perm = _permutation(len(sorted_links))
        return await orig_links(self, conn, table, [sorted_links[i] for i in perm], *args, **kwargs)

    cls.bulk_insert_links = bulk_insert_links


class _ReversedSpreading:
    """A connection whose fetch of the spreading query returns its rows reversed; everything else passes."""

    def __init__(self, conn):
        self._conn = conn

    def __getattr__(self, name):
        return getattr(self._conn, name)

    async def fetch(self, query, *args, **kwargs):
        rows = await self._conn.fetch(query, *args, **kwargs)
        if "AS src(from_unit_id)" in query and "CROSS JOIN LATERAL" in query:
            return list(reversed(rows))
        return rows


def _wrap_recall(module) -> None:
    orig = module.retrieve_temporal_combined_sql

    async def retrieve_temporal_combined_sql(conn, *args, **kwargs):
        return await orig(_ReversedSpreading(conn), *args, **kwargs)

    module.retrieve_temporal_combined_sql = retrieve_temporal_combined_sql


def _wrap_documents(module) -> None:
    orig = module.recall_observation_sources

    async def recall_observation_sources(*args, **kwargs):
        out = await orig(*args, **kwargs)
        return {k: list(reversed(v)) if v is not None else v for k, v in out.items()}

    module.recall_observation_sources = recall_observation_sources


def _wrap_types(module) -> None:
    # recall attaches an observation's sources to its result from several reads; every one goes through here
    cls = module.RetrievalResult
    orig = cls.__setattr__

    def __setattr__(self, name, value):
        if name == "source_memory_ids" and isinstance(value, list):
            value = list(reversed(value))
        orig(self, name, value)

    cls.__setattr__ = __setattr__


class _Finder(importlib.abc.MetaPathFinder):
    def __init__(self, targets):
        self._targets = dict(targets)

    def find_spec(self, name, path, target=None):
        wrap = self._targets.pop(name, None)
        if wrap is None:
            return None
        if not self._targets:
            sys.meta_path.remove(self)
        spec = importlib.util.find_spec(name)
        loader = spec.loader
        exec_module = loader.exec_module

        def exec_and_wrap(module):
            exec_module(module)
            wrap(module)

        loader.exec_module = exec_and_wrap
        return spec


_targets = {}
if _MODE:
    if _MODE != "reverse" and not _MODE.startswith("perm:"):
        raise SystemExit(f"HSRUN_PERMUTE_INSERT_ORDER={_MODE!r}: want reverse or perm:<seed>")
    _targets[_OPS] = _wrap_ops
if _REVERSE - {"spreading", "obs-sources"}:
    raise SystemExit(f"HSRUN_REVERSE_UNORDERED: unknown {sorted(_REVERSE - {'spreading', 'obs-sources'})}")
if "spreading" in _REVERSE:
    _targets[_RECALL] = _wrap_recall
if "obs-sources" in _REVERSE:
    _targets[_DOCUMENTS] = _wrap_documents
    _targets[_TYPES] = _wrap_types
if _targets:
    sys.meta_path.insert(0, _Finder(_targets))
