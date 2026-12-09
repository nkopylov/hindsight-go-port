"""Oracle throughput per target (plan P2.5; sets the G2.2 fuzz time budget).

Run: .venv-ref/bin/python -I tools/pyoracle/bench.py [--calls 100] [--execs 1000000] [--procs 8] [prefix ...]
For every function whose name starts with one of the prefixes (default: the phase-2 namespaces),
sends --calls requests cycling through its "ok" seeds, one line at a time to one warm server
process, and prints calls/s and the minutes --execs calls take on --procs oracle processes.
"""

import argparse
import json
import os
import subprocess
import sys
import time

HERE = os.path.dirname(os.path.abspath(__file__))
SEEDS = os.path.join(os.path.dirname(os.path.dirname(HERE)), "testdata", "oracle", "seeds")
DEFAULT = ("retain.", "llm.", "difflib.", "defense.", "mock.build_mock_facts")


def main():
    ap = argparse.ArgumentParser()
    ap.add_argument("--calls", type=int, default=100)
    ap.add_argument("--execs", type=int, default=1_000_000)
    ap.add_argument("--procs", type=int, default=os.cpu_count() or 1)
    ap.add_argument("prefixes", nargs="*", default=DEFAULT)
    opt = ap.parse_args()

    by_fn = {}
    for name in sorted(os.listdir(SEEDS)):
        with open(os.path.join(SEEDS, name), encoding="utf-8") as f:
            for line in f:
                r = json.loads(line)
                if r["expect"] == "ok" and r["fn"].startswith(tuple(opt.prefixes)):
                    by_fn.setdefault(r["fn"], []).append(r["args"])

    p = subprocess.Popen([sys.executable, "-I", os.path.join(HERE, "server.py")], stdin=subprocess.PIPE, stdout=subprocess.PIPE, stderr=subprocess.DEVNULL)

    def call(fn, args):
        p.stdin.write((json.dumps({"id": 0, "fn": fn, "args": args}) + "\n").encode())
        p.stdin.flush()
        resp = json.loads(p.stdout.readline())
        if not resp["ok"]:
            raise SystemExit(f"{fn}: {resp['error_class']}: {resp['error_msg'][:200]}")

    print(f"{'function':45} {'calls/s':>10} {'min per ' + format(opt.execs, '.0e') + f' on {opt.procs} procs':>26}")
    total_min = 0.0
    for fn, seeds in sorted(by_fn.items()):
        call(fn, seeds[0])
        start = time.perf_counter()
        for i in range(opt.calls):
            call(fn, seeds[i % len(seeds)])
        rate = opt.calls / (time.perf_counter() - start)
        minutes = opt.execs / rate / opt.procs / 60
        total_min += minutes
        print(f"{fn:45} {rate:10.0f} {minutes:26.1f}")
    print(f"{'total (' + str(len(by_fn)) + ' targets)':45} {'':10} {total_min:26.1f}")
    p.stdin.close()
    p.wait()


if __name__ == "__main__":
    main()
