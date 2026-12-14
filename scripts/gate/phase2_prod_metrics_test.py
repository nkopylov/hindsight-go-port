"""Self-test of phase2_prod_metrics.py: each criterion of G2.6 fails on its own defect and nothing else does.

    python3 -I scripts/gate/phase2_prod_metrics_test.py
"""

import json
import sys
import tempfile
import unittest
from pathlib import Path

sys.path.insert(0, str(Path(__file__).resolve().parent))
import phase2_prod_metrics as m  # noqa: E402


def run(facts=("a", "b", "c"), names=("Ann", "Bob"), links=(("semantic", 0, 1), ("temporal", 0, 1)), doc="d", **meta) -> dict:
    with tempfile.TemporaryDirectory() as t:
        dump = Path(t) / "final-dump"
        dump.mkdir()
        (Path(t) / "run.json").write_text(json.dumps({"final_dump": "final-dump", **meta}))
        for name, rs in {
            "memory_units": [{"id": f"MU{i}", "bank_id": "k", "document_id": doc, "fact_type": "world", "text": x} for i, x in enumerate(facts)],
            "memory_links": [{"link_type": t_, "from_unit_id": f"MU{a}", "to_unit_id": f"MU{b}"} for t_, a, b in links],
            "entities": [{"bank_id": "k", "canonical_name": n} for n in names],
        }.items():
            (dump / f"{name}.jsonl").write_text("".join(json.dumps(r) + "\n" for r in rs))
        return m.read_run(Path(t))


class Judge(unittest.TestCase):
    def fails(self, python, go):
        return m.judge("S", python, go)["failures"]

    def assertOne(self, fails, text):
        self.assertEqual(len(fails), 1, fails)
        self.assertIn(text, fails[0])

    def test_equal(self):
        self.assertEqual(self.fails([run()] * 2, [run(), run(names=("ANN", "bob"), facts=("a", "b", "c"))]), [])

    def test_unit_labels_do_not_matter(self):
        self.assertEqual(self.fails([run()] * 2, [run(facts=("c", "b", "a"), links=(("semantic", 2, 1), ("temporal", 2, 1)))]), [])

    def test_run_problems(self):
        for meta, text in (({"misses": 2}, "2 replay misses"), ({"error": "boom"}, "boom"),
                           ({"invariant_failures": ["x"]}, "invariant: x"), ({"status_mismatches": ["y"]}, "unexpected status: y")):
            self.assertOne(self.fails([run()], [run(**meta)]), text)
        self.assertOne(self.fails([run()], [m.read_run(Path("/nonexistent"))]), "no run.json")

    def test_facts(self):
        self.assertOne(self.fails([run()], [run(facts=("a", "b", "c", "c"))]), "go run 1: facts of")
        self.assertOne(self.fails([run(), run(facts=("a", "b", "x"))], [run()]), "python run 2: facts of")

    def test_names(self):
        self.assertOne(self.fails([run()], [run(names=("Ann",))]), "entity names differ")

    def test_link_counts(self):
        one, two = (("causes", 0, 1),), (("causes", 0, 1), ("causes", 1, 2))
        self.assertOne(self.fails([run(links=one)], [run(links=two)]), "2 causes links outside python [1, 1]")
        self.assertOne(self.fails([run(links=one)], [run(links=())]), "0 causes links outside python [1, 1]")
        self.assertEqual(self.fails([run(links=one), run(links=two)], [run(links=one), run(links=two)]), [])

    def test_jaccard(self):
        a, b, c = (("semantic", 0, 1), ("semantic", 0, 2)), (("semantic", 0, 1), ("semantic", 1, 2)), (("semantic", 2, 0), ("semantic", 2, 1))
        r = m.judge("S", [run(links=a), run(links=b)], [run(links=a)])
        self.assertEqual(r["failures"], [])
        self.assertAlmostEqual(r["links"]["semantic"]["threshold"], 1 / 3)
        self.assertAlmostEqual(r["links"]["semantic"]["go_mean"][0], 2 / 3)
        self.assertOne(self.fails([run(links=a), run(links=b)], [run(links=c)]), "mean semantic Jaccard 0.0000 below")


if __name__ == "__main__":
    unittest.main()
