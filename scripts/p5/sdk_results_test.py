"""The comparison of scripts/p5/sdk_results.py fails on every kind of difference (P5.33).

    python3 -I scripts/p5/sdk_results_test.py
"""

import json
import subprocess
import sys
import tempfile
import unittest
from pathlib import Path

SCRIPT = Path(__file__).resolve().with_name("sdk_results.py")


def go_report(**tests):
    return "".join(json.dumps({"Action": action, "Test": name}) + "\n" for name, action in tests.items())


class SdkResults(unittest.TestCase):
    def setUp(self):
        tmp = tempfile.TemporaryDirectory()
        self.addCleanup(tmp.cleanup)
        self.out = Path(tmp.name)
        (self.out / "left-out").write_text("ts\tTestKnowledgeBanks\tout of scope\n")
        (self.out / "base.json").write_text(json.dumps({"suites": {
            "go": {"passed": ["TestA", "TestB"]}, "py": {"passed": ["test_x::test_a"]},
            "ts": {"passed": ["TestA one"]}, "rust": {"passed": ["tests::a"]}}}))
        (self.out / "stub").mkdir()
        self.hits({"rule": 0})
        for side in "AB":
            (self.out / side).mkdir()
            self.report(side, "go", "go.json", go_report(TestA="pass", TestB="pass"))
            self.report(side, "py", "py.xml", '<testsuites><testsuite><testcase classname="tests.test_x" name="test_a"/></testsuite></testsuites>')
            self.report(side, "rust", "rust.txt", "running 1 test\ntest tests::a ... ok\n")
            self.report(side, "ts", "ts.json", json.dumps({"testResults": [{"assertionResults": [
                {"ancestorTitles": ["TestA"], "fullName": "TestA one", "status": "passed"},
                {"ancestorTitles": ["TestKnowledgeBanks"], "fullName": "TestKnowledgeBanks x", "status": "pending"}]}]}))

    def hits(self, *rows):
        (self.out / "stub" / "hits.jsonl").write_text("".join(json.dumps(r) + "\n" for r in rows))

    def report(self, side, suite, name, text, rc=0):
        (self.out / side / name).write_text(text)
        (self.out / side / f"{suite}.rc").write_text(str(rc))

    def check(self, want, needle=""):
        p = subprocess.run([sys.executable, "-I", str(SCRIPT), "--server", "go", "--suites", "py,ts,go,rust", "--out", str(self.out),
                            "--left-out", str(self.out / "left-out"), "--baseline", str(self.out / "base.json")],
                           capture_output=True, text=True)
        self.assertEqual(p.returncode, want, p.stdout + p.stderr)
        self.assertIn(needle, p.stderr)

    def test_equal(self):
        self.check(0)

    def test_failed_on_one_side(self):
        self.report("B", "go", "go.json", go_report(TestA="pass", TestB="fail"), rc=1)
        self.check(1, "go side B: TestB passed on Python, not here")

    def test_skipped(self):
        self.report("A", "go", "go.json", go_report(TestA="pass", TestB="skip"))
        self.check(1, "go side A: TestB passed on Python, not here")

    def test_passed_only_here(self):
        self.report("A", "go", "go.json", go_report(TestA="pass", TestB="pass", TestC="pass"))
        self.check(1, "TestC passed here, not on Python")

    def test_teardown_error(self):
        self.report("A", "py", "py.xml", '<testsuite><testcase classname="tests.test_x" name="test_a"/>'
                    '<testcase classname="tests.test_x" name="test_a"><error/></testcase></testsuite>', rc=1)
        self.check(1, "test_x::test_a passed on Python, not here")

    def test_no_report(self):
        (self.out / "A" / "ts.json").unlink()
        self.check(1, "ts side A: no report")

    def test_exit_code_without_failure(self):
        (self.out / "A" / "rust.rc").write_text("101")
        self.check(1, "rust side A: exit code 101 with 0 failed tests")

    def test_call_without_rule(self):
        self.hits({"rule": 0}, {"rule": None, "step": "reflect"})
        self.check(1, "1 chat calls without a rule")


if __name__ == "__main__":
    unittest.main()
