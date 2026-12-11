"""Tests of scripts/harness/heavy.sh: python3 -I scripts/harness/heavy_test.py"""

import os
import signal
import subprocess
import sys
import tempfile
import time
import unittest

HEAVY = os.path.join(os.path.dirname(os.path.abspath(__file__)), "heavy.sh")


class HeavyTest(unittest.TestCase):
    def setUp(self):
        self.tmp = tempfile.TemporaryDirectory()
        self.dir = self.tmp.name
        self.env = {k: v for k, v in os.environ.items() if not k.startswith("HS_HEAVY")}
        self.env["HS_HEAVY_DIR"] = os.path.join(self.dir, "locks")

    def tearDown(self):
        self.tmp.cleanup()

    def start(self, *cmd, tokens=1, **kw):
        return subprocess.Popen([HEAVY, "--tokens", str(tokens), "--", *cmd], env=self.env,
                                stderr=subprocess.PIPE, text=True, **kw)

    def wait_for(self, path, timeout=10):
        end = time.monotonic() + timeout
        while not os.path.exists(path):
            if time.monotonic() > end:
                self.fail("timed out waiting for %s" % path)
            time.sleep(0.05)

    def interval(self, name):
        # holder script: records start, sleeps, records end
        now = "%s -I -c 'import time; print(time.time())'" % sys.executable
        return ["sh", "-c", '%s >"%s/%s.start"; sleep 1; %s >"%s/%s.end"'
                % (now, self.dir, name, now, self.dir, name)]

    def read_time(self, name):
        with open(os.path.join(self.dir, name)) as f:
            return float(f.read().strip())

    def test_two_holders_serialize_with_one_token(self):
        a = self.start(*self.interval("a"))
        self.wait_for(os.path.join(self.dir, "a.start"))
        b = self.start(*self.interval("b"))
        _, err_b = b.communicate(timeout=20)
        a.communicate(timeout=20)
        self.assertEqual((a.returncode, b.returncode), (0, 0))
        self.assertGreaterEqual(self.read_time("b.start"), self.read_time("a.end"))
        self.assertIn("all 1 tokens busy", err_b)
        self.assertIn('"cmd": "sh -c', err_b)

    def test_two_tokens_run_concurrently(self):
        a = self.start(*self.interval("a"), tokens=2)
        b = self.start(*self.interval("b"), tokens=2)
        a.communicate(timeout=20)
        b.communicate(timeout=20)
        self.assertLess(self.read_time("b.start"), self.read_time("a.end"))
        self.assertLess(self.read_time("a.start"), self.read_time("b.end"))

    def test_never_more_holders_than_tokens(self):
        names = ["h%d" % i for i in range(5)]
        procs = [self.start(*self.interval(n), tokens=2) for n in names]
        for p in procs:
            p.communicate(timeout=30)
            self.assertEqual(p.returncode, 0)
        events = sorted([(self.read_time(n + ".start"), 1) for n in names] + [(self.read_time(n + ".end"), -1) for n in names])
        live = peak = 0
        for _, d in events:
            live += d
            peak = max(peak, live)
        self.assertEqual(peak, 2)

    def test_exit_status_passes_through(self):
        p = self.start("sh", "-c", "exit 7")
        p.communicate(timeout=10)
        self.assertEqual(p.returncode, 7)
        p = self.start("no-such-command-heavy-test")
        p.communicate(timeout=10)
        self.assertEqual(p.returncode, 127)

    def test_signal_releases_token_and_reaches_command(self):
        marker = os.path.join(self.dir, "started")
        got = os.path.join(self.dir, "got-term")
        a = self.start("sh", "-c", 'trap \'touch "%s"; exit 143\' TERM; touch "%s"; while :; do sleep 0.1; done'
                       % (got, marker))
        self.wait_for(marker)
        a.send_signal(signal.SIGTERM)
        a.communicate(timeout=10)
        self.assertEqual(a.returncode, 143)
        self.assertTrue(os.path.exists(got))
        b = self.start("true")
        _, err = b.communicate(timeout=5)
        self.assertEqual(b.returncode, 0)
        self.assertNotIn("busy", err)

    def test_ignored_signals_stay_ignored(self):
        def ignore():
            signal.signal(signal.SIGHUP, signal.SIG_IGN)
            signal.signal(signal.SIGINT, signal.SIG_IGN)
        for sig in (signal.SIGHUP, signal.SIGINT):
            marker = os.path.join(self.dir, "started-%d" % sig)
            p = self.start("sh", "-c", 'touch "%s"; sleep 1' % marker, preexec_fn=ignore)
            self.wait_for(marker)
            p.send_signal(sig)
            p.communicate(timeout=10)
            self.assertEqual(p.returncode, 0, sig)

    def test_command_killed_by_signal_kills_wrapper_with_it(self):
        p = self.start("sh", "-c", "kill -TERM $$")
        p.communicate(timeout=10)
        self.assertEqual(p.returncode, -signal.SIGTERM)

    def test_sigkill_of_wrapper_releases_token(self):
        marker = os.path.join(self.dir, "started")
        a = self.start("sh", "-c", 'touch "%s"; sleep 3' % marker, start_new_session=True)
        self.wait_for(marker)
        a.send_signal(signal.SIGKILL)
        a.wait(timeout=5)
        t0 = time.monotonic()
        b = self.start("true")
        _, err = b.communicate(timeout=5)
        self.assertEqual(b.returncode, 0)
        self.assertLess(time.monotonic() - t0, 2.5)
        self.assertNotIn("busy", err)
        os.killpg(a.pid, signal.SIGKILL)
        a.stderr.close()

    def test_background_child_of_command_does_not_keep_token(self):
        a = self.start("sh", "-c", "sleep 3 >/dev/null 2>&1 &", start_new_session=True)
        a.communicate(timeout=10)
        t0 = time.monotonic()
        b = self.start("true")
        _, err = b.communicate(timeout=5)
        self.assertEqual(b.returncode, 0)
        self.assertLess(time.monotonic() - t0, 2.5)
        self.assertNotIn("busy", err)
        os.killpg(a.pid, signal.SIGKILL)

    def test_signal_while_waiting_exits_without_running(self):
        marker = os.path.join(self.dir, "started")
        ran = os.path.join(self.dir, "ran")
        a = self.start("sh", "-c", 'touch "%s"; sleep 2' % marker)
        self.wait_for(marker)
        b = self.start("touch", ran)
        time.sleep(1)
        b.send_signal(signal.SIGTERM)
        b.communicate(timeout=5)
        self.assertEqual(b.returncode, 128 + signal.SIGTERM)
        a.communicate(timeout=10)
        self.assertFalse(os.path.exists(ran))

    def test_nested_call_does_not_deadlock(self):
        p = self.start(HEAVY, "--tokens", "1", "--", "sh", "-c", 'test -n "$HS_HEAVY_HELD" && exit 5')
        p.communicate(timeout=10)
        self.assertEqual(p.returncode, 5)

    def test_unusable_lock_dir_runs_without_token(self):
        blocker = os.path.join(self.dir, "file")
        open(blocker, "w").close()
        self.env["HS_HEAVY_DIR"] = os.path.join(blocker, "locks")
        p = self.start("sh", "-c", "exit 3")
        _, err = p.communicate(timeout=10)
        self.assertEqual(p.returncode, 3)
        self.assertIn("running without a token", err)

    def test_usage_errors(self):
        for args in (["--tokens", "0", "--", "true"], ["--tokens", "x", "true"], ["--"], ["--bogus", "true"]):
            p = subprocess.run([HEAVY, *args], env=self.env, capture_output=True, text=True, timeout=10)
            self.assertEqual(p.returncode, 2, args)


if __name__ == "__main__":
    sys.exit(unittest.main())
