"""Checks the G6.9 verdicts of quality_gate.py on synthetic baselines: python3 -I scripts/p6/quality_gate_test.py"""

import json
import subprocess
import sys
import tempfile
import unittest
from pathlib import Path

GATE = Path(__file__).with_name("quality_gate.py")
CASES = ("a", "b", "c")


def seed(k, py=0.50, go=0.50, go_cases=("a", "b"), py_cases=("a", "b"), misses=0):
    def metrics(v):
        return {m: {"10": v} for m in ("ndcg", "map", "recall")}

    def cases(ok):
        return {q: {"category": "x", "correct": q in ok, "reason": "ok"} for q in CASES}

    return {"seed": k, "chat_requests_after_startup": 0, "misses_in_session": misses, "upstream_embeddings": False,
            "exit_code": 0, "python": {**metrics(py), "cases": cases(py_cases), "correct": len(py_cases)},
            "go": {**metrics(go), "cases": cases(go_cases), "correct": len(go_cases)}}


class Gate(unittest.TestCase):
    def run_gate(self, seeds, p0=(("a", "b"),), parts="scifact,recall-cases"):
        with tempfile.TemporaryDirectory() as tmp:
            t = Path(tmp)
            (t / "go").mkdir()
            (t / "py").mkdir()
            for name in ("scifact", "recall-cases"):
                (t / "go" / f"{name}.json").write_text(json.dumps({"seeds": seeds}))
            runs = [{"variant": "prod", "cases": {q: {"correct": q in ok} for q in CASES}} for ok in p0]
            runs.append({"variant": "prod-py", "cases": {q: {"correct": False} for q in CASES}})
            (t / "py" / "recall-cases.json").write_text(json.dumps({"runs": runs}))
            p = subprocess.run([sys.executable, "-I", str(GATE), "--parts", parts, "--go-dir", str(t / "go"),
                                "--py-dir", str(t / "py"), "--out", str(t / "out")], capture_output=True, text=True)
            return p.returncode, json.loads((t / "out" / "report.json").read_text())

    def test_pass(self):
        rc, r = self.run_gate([seed(k, go=0.50 + k / 100) for k in range(1, 6)])
        self.assertEqual((rc, r["verdict"]), (0, "pass"), r)
        self.assertEqual(r["parts"]["recall-cases"]["required"], ["a", "b"])

    def test_scifact_median_below_python_min(self):
        seeds = [seed(k, py=0.50, go=0.49 if k <= 3 else 0.60) for k in range(1, 6)]
        rc, r = self.run_gate(seeds, parts="scifact")
        self.assertEqual(rc, 1)
        self.assertEqual(len(r["parts"]["scifact"]["failures"]), 3)

    def test_scifact_median_at_python_min(self):
        seeds = [seed(k, py=0.50 if k == 1 else 0.70, go=0.40 if k <= 2 else 0.50) for k in range(1, 6)]
        rc, _ = self.run_gate(seeds, parts="scifact")
        self.assertEqual(rc, 0)

    def test_go_misses_required_case_once(self):
        seeds = [seed(k, go_cases=("a",) if k == 4 else ("a", "b", "c")) for k in range(1, 6)]
        rc, r = self.run_gate(seeds, parts="recall-cases")
        self.assertEqual(rc, 1)
        self.assertEqual(r["parts"]["recall-cases"]["per_seed"]["4"]["missing"], ["b"])

    def test_required_needs_every_python_run(self):
        seeds = [seed(k, go_cases=("a",), py_cases=("a",) if k == 2 else ("a", "b")) for k in range(1, 6)]
        rc, r = self.run_gate(seeds, parts="recall-cases")
        self.assertEqual((rc, r["parts"]["recall-cases"]["required"]), (0, ["a"]))
        rc, r = self.run_gate([seed(k, go_cases=("a",)) for k in range(1, 6)], p0=(("a", "b"), ("a",)),
                              parts="recall-cases")
        self.assertEqual((rc, r["parts"]["recall-cases"]["required"]), (0, ["a"]))

    def test_unclean_or_short_seeding_fails(self):
        rc, _ = self.run_gate([seed(k, misses=1 if k == 2 else 0) for k in range(1, 6)], parts="scifact")
        self.assertEqual(rc, 1)
        rc, _ = self.run_gate([seed(k) for k in range(1, 5)], parts="recall-cases")
        self.assertEqual(rc, 1)

    def test_paid_parts_pending(self):
        rc, r = self.run_gate([seed(k) for k in range(1, 6)], parts="scifact,recall-cases,amb-locomo,evals-retain")
        self.assertEqual((rc, r["verdict"]), (3, "pending"))
        self.assertEqual(r["parts"]["amb-locomo"]["status"], "pending")


if __name__ == "__main__":
    unittest.main()
