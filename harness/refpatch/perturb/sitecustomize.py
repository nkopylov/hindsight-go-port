"""Deterministic perturbation for the refpatch proof (plan P0.21, G0.10); never part of a normal run.

hsrun --permute-insert-order puts this directory on PYTHONPATH and sets HSRUN_PERMUTE_INSERT_ORDER to
`reverse` or `perm:<seed>`. PostgreSQLOps.insert_facts_batch then inserts the rows of every batch in that
order and hands the returned ids back in the caller's order, and PostgreSQLOps.bulk_insert_links inserts its
links in that order: the data is the same, only the heap order of memory_units and memory_links (and so every
tie that falls back to physical row order) changes.
"""

import importlib.abc
import importlib.util
import os
import random
import sys

_MODE = os.environ.get("HSRUN_PERMUTE_INSERT_ORDER", "")
_TARGET = "hindsight_api.engine.db.ops_postgresql"


def _permutation(n: int) -> list[int]:
    if _MODE == "reverse":
        return list(range(n - 1, -1, -1))
    perm = list(range(n))
    random.Random(int(_MODE.removeprefix("perm:"))).shuffle(perm)
    return perm


def _wrap(module) -> None:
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


class _Finder(importlib.abc.MetaPathFinder):
    def find_spec(self, name, path, target=None):
        if name != _TARGET:
            return None
        sys.meta_path.remove(self)
        spec = importlib.util.find_spec(name)
        loader = spec.loader
        exec_module = loader.exec_module

        def exec_and_wrap(module):
            exec_module(module)
            _wrap(module)

        loader.exec_module = exec_and_wrap
        return spec


if _MODE:
    if _MODE != "reverse" and not _MODE.startswith("perm:"):
        raise SystemExit(f"HSRUN_PERMUTE_INSERT_ORDER={_MODE!r}: want reverse or perm:<seed>")
    sys.meta_path.insert(0, _Finder())
