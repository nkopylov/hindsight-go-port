"""Checks that prodmode_compare.py fails on each kind of difference: python3 -I scripts/p5/prodmode_compare_test.py"""

import importlib.util
import json
import tempfile
import unittest
from pathlib import Path

spec = importlib.util.spec_from_file_location("prodmode_compare", Path(__file__).with_name("prodmode_compare.py"))
pc = importlib.util.module_from_spec(spec)
spec.loader.exec_module(pc)

OPS = [("retain", "completed", None), ("refresh_mental_model", "completed", "content_written")]
HITS = [("reflect", ["recall"], 1, "1: reflect"), ("reflect", ["done"], 2, "2: reflect")]


def write(d: Path, ops=OPS, hits=HITS, rc="0", run=None, checks=True):
    run_dir = d / "run" / "S"
    (run_dir / "final-dump").mkdir(parents=True)
    (run_dir / "steps" / "01").mkdir(parents=True)
    (d / "stub").mkdir()
    (d / "rc").write_text(rc + "\n")
    (run_dir / "run.json").write_text(json.dumps(run or {}))
    if checks:
        (run_dir / "steps" / "01" / "invariants.json").write_text("{}")
    (run_dir / "final-dump" / "async_operations.jsonl").write_text("".join(
        json.dumps({"operation_type": t, "status": s, "result_metadata": {"outcome": o} if o else None}) + "\n" for t, s, o in ops))
    (d / "stub" / "hits.jsonl").write_text("".join(
        json.dumps({"step": s, "tools": t, "rule": r, "label": label}) + "\n" for s, t, r, label in hits))


class Compare(unittest.TestCase):
    def problems(self, **b):
        with tempfile.TemporaryDirectory() as tmp:
            out = Path(tmp)
            write(out / "a" / "S")
            write(out / "b" / "S", **b)
            return pc.compare(out, "S", ["python", "go"])["problems"]

    def test_equal_in_any_order(self):
        self.assertEqual(self.problems(ops=OPS[::-1], hits=HITS[::-1]), [])

    def test_differences(self):
        for name, b in {
            "outcome": {"ops": [OPS[0], ("refresh_mental_model", "failed", "refresh_failed_x")]},
            "one operation more": {"ops": [*OPS, OPS[0]]},
            "other tool": {"hits": [HITS[0], ("reflect", ["expand"], 2, "2: reflect")]},
            "one call less": {"hits": HITS[:1]},
            "no rule": {"hits": [HITS[0], ("reflect", ["done"], None, None)]},
            "exit code": {"rc": "1"},
            "status": {"run": {"status_mismatches": ["x"]}},
            "invariant": {"run": {"invariant_failures": ["x"]}},
            "no invariants": {"checks": False},
        }.items():
            with self.subTest(name):
                self.assertTrue(self.problems(**b))


if __name__ == "__main__":
    unittest.main()
