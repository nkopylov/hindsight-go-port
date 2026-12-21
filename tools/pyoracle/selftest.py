"""Self-test of the Python oracle (plan P0.13, gate G0.7).

Run: .venv-ref/bin/python -I tools/pyoracle/selftest.py
     .venv-ref/bin/python -I tools/pyoracle/selftest.py --registry p5 [--n 10000]
Checks: the committed seeds are current; every phase-1 namespace is registered; every registry
function answers its seeds with the expected result class in two fresh server processes,
identically, and the same through one batch line; protocol errors are reported in-band, per item
inside a batch; _ctl.exit ends the process. Prints the C19 strftime probe.
"""

import importlib
import json
import os
import random
import subprocess
import sys

HERE = os.path.dirname(os.path.abspath(__file__))
sys.path.insert(0, HERE)

import oracle_fns  # noqa: E402
import seeds  # noqa: E402

SERVER = os.path.join(HERE, "server.py")
# Functions that only answer on a live database: they keep their argument-error seeds, and selftest runs no
# database. recall.consolidation_recall: MemoryEngine.initialize connects to dsn (TestOracleConsolidationRecall
# runs it on a snapshot database).
DATABASE_ONLY = {"recall.consolidation_recall"}
NAMESPACES = ("pyfmt", "pyjson", "pyre", "pyiso", "tokenizer", "tags", "config", "routing", "binding", "apiresp", "retain", "llm", "difflib", "defense")
failures = []


def fail(msg):
    failures.append(msg)
    print("FAIL", msg, file=sys.stderr)


def run_server(lines):
    """Feed raw request lines to a fresh server; return (responses, exit code)."""
    p = subprocess.run(
        [sys.executable, "-I", SERVER],
        input=b"".join(lines),
        capture_output=True,
        timeout=600,
    )
    # Split on b"\n" only: str.splitlines would also cut at U+2028 and \x1c inside strings.
    return [json.loads(x) for x in p.stdout.split(b"\n") if x], p.returncode


def req(rid, fn, args):
    return (json.dumps({"id": rid, "fn": fn, "args": args}, ensure_ascii=False) + "\n").encode("utf-8")


def batch_req(rid, calls):
    return (json.dumps({"id": rid, "batch": calls}, ensure_ascii=False) + "\n").encode("utf-8")


REGISTRIES = {"p5": "ns_p5"}
HARNESS_CLASSES = {"ProtocolError", "UnknownFunction", "OracleArgError", "OracleEncodeError"}
FUZZ_BATCH = 250


def _fuzz_batch(proc, rid, calls):
    proc.stdin.write(batch_req(rid, calls))
    proc.stdin.flush()
    line = proc.stdout.readline()
    if not line:
        return None
    resp = json.loads(line)
    if resp.get("id") != rid or not resp.get("ok") or len(resp.get("results", [])) != len(calls):
        return None
    return resp["results"]


def registry_mode(name, n):
    """Every function of one task's registry answers n generated inputs without a harness failure.

    A Python exception from the function under test is an answer; ProtocolError, UnknownFunction,
    OracleArgError, OracleEncodeError or a dead server is not. The first batch of every function is
    replayed in a second server process (another hash seed) and must answer identically.
    """
    modname = REGISTRIES.get(name)
    if modname is None:
        fail(f"unknown registry {name!r}; known: {', '.join(sorted(REGISTRIES))}")
        return
    gens = importlib.import_module(modname).generators()
    fns = sorted(k for k, f in oracle_fns.REGISTRY.items() if f.__module__ == modname)
    for k in sorted(set(fns) ^ set(gens)):
        fail(f"{k}: registered without a generator, or a generator without a function")
    proc = subprocess.Popen([sys.executable, "-I", SERVER], stdin=subprocess.PIPE, stdout=subprocess.PIPE, stderr=subprocess.DEVNULL)
    stats, replay = {}, []
    for fname in fns:
        rng = random.Random(f"{name}-fuzz:{fname}")
        ok, classes, harness = 0, {}, []
        for start in range(0, n, FUZZ_BATCH):
            calls = [{"fn": fname, "args": gens[fname](rng)} for _ in range(min(FUZZ_BATCH, n - start))]
            results = _fuzz_batch(proc, f"{fname}:{start}", calls)
            if results is None:
                fail(f"{fname}: server gave no batch answer at call {start}")
                break
            if start == 0:
                replay.append((fname, calls, results))
            for call, res in zip(calls, results):
                if res["ok"]:
                    ok += 1
                    continue
                cls = res["error_class"]
                classes[cls] = classes.get(cls, 0) + 1
                if cls in HARNESS_CLASSES and len(harness) < 3:
                    harness.append(f"{cls}: {res.get('error_msg', '')[:160]} args={json.dumps(call['args'], ensure_ascii=True)[:200]}")
        stats[fname] = (ok, classes)
        for h in harness:
            fail(f"{fname}: {h}")
        if ok == 0:
            fail(f"{fname}: no successful answer in {n} calls")
    proc.stdin.close()
    if proc.wait(timeout=600) != 0:
        fail(f"fuzz server exit code {proc.returncode}")
    proc2 = subprocess.Popen([sys.executable, "-I", SERVER], stdin=subprocess.PIPE, stdout=subprocess.PIPE, stderr=subprocess.DEVNULL)
    for fname, calls, results in replay:
        if _fuzz_batch(proc2, f"{fname}:replay", calls) != results:
            fail(f"{fname}: a second server process answered the first batch differently")
    proc2.stdin.close()
    proc2.wait(timeout=600)
    for fname, (ok, classes) in stats.items():
        errs = ", ".join(f"{k}={v}" for k, v in sorted(classes.items()))
        print(f"{fname}: {ok} ok" + (f", {errs}" if errs else ""))
    if failures:
        print(f"selftest --registry {name}: {len(failures)} failures", file=sys.stderr)
        sys.exit(1)
    print(f"selftest --registry {name}: ok ({len(fns)} functions x {n} calls, no harness failure, first batches replayed identically)")


def main():
    argv = sys.argv[1:]
    if "--registry" in argv:
        n = int(argv[argv.index("--n") + 1]) if "--n" in argv else 10000
        registry_mode(argv[argv.index("--registry") + 1], n)
        return
    for ns in NAMESPACES:
        if not any(name.startswith(ns + ".") for name in oracle_fns.REGISTRY):
            fail(f"namespace {ns}.* has no function")
    files = seeds.render(seeds.seeds())
    for name, text in files.items():
        path = os.path.join(seeds.OUT, name + ".jsonl")
        with open(path, encoding="utf-8") as f:
            if f.read() != text:
                fail(f"seed file stale: {name}.jsonl (run tools/pyoracle/seeds.py)")
    rows = [json.loads(line) for text in files.values() for line in text.splitlines()]

    lines = [req(i, r["fn"], r["args"]) for i, r in enumerate(rows)]
    first, code1 = run_server(lines)
    second, code2 = run_server(lines)
    if code1 or code2:
        fail(f"server exit codes {code1}, {code2}")
    if len(first) != len(rows):
        fail(f"{len(first)} responses for {len(rows)} seeds")
    if first != second:
        fail("two server processes answered the seeds differently")
    calls = [{"fn": r["fn"], "args": r["args"]} for r in rows if r["fn"] != "_ctl.sleep"]
    single = [{k: v for k, v in resp.items() if k != "id"} for r, resp in zip(rows, first) if r["fn"] != "_ctl.sleep"]
    batched, code = run_server([batch_req("b", calls)])
    if code or len(batched) != 1 or batched[0].get("id") != "b" or batched[0].get("results") != single:
        fail("one batch line answered the seeds differently from one line per seed")

    ok_by_fn = {}
    errors_by_class = {}
    for i, (r, resp) in enumerate(zip(rows, first)):
        if resp.get("id") != i:
            fail(f"seed {i}: id {resp.get('id')!r}")
            continue
        got = "ok" if resp["ok"] else resp["error_class"]
        if got != r["expect"]:
            detail = resp.get("error_msg", "")[:200]
            fail(f"seed {i} {r['fn']}: expected {r['expect']}, got {got} {detail}")
        if got == "ok":
            ok_by_fn[r["fn"]] = ok_by_fn.get(r["fn"], 0) + 1
        else:
            errors_by_class[got] = errors_by_class.get(got, 0) + 1
    for name in sorted(DATABASE_ONLY - set(oracle_fns.REGISTRY)):
        fail(f"DATABASE_ONLY names {name}, which is not registered")
    for name in sorted(set(oracle_fns.REGISTRY) - {"_ctl.exit"} - DATABASE_ONLY - set(ok_by_fn)):
        fail(f"no successful seed for {name}")

    proto = [
        b"not json\n",
        b"[1, 2]\n",
        b'{"id": "s", "args": {}}\n',
        b'{"id": {"k": [1]}, "fn": "no.such", "args": {}}\n',
        b'{"id": 7, "fn": "pyfmt.len", "args": {"text": "\\ud800"}}\n',
        b'{"id": 8, "fn": "pyfmt.len", "args": {"text": "\xff\xfe"}}\n',
        b'{"id": 9, "fn": "pyfmt.len", "args": "text"}\n',
        b'{"id": 10, "fn": "pyfmt.len", "args": {"text": "\\u00e9\xe2\x80\xa8"}}\n',
        batch_req(
            "mix",
            [
                {"fn": "pyfmt.len", "args": {"text": "ab"}},
                {"fn": "pyfmt.format", "args": {"template": "{x}"}},
                {"fn": "no.such"},
                {"fn": 5},
                {"fn": "pyfmt.len", "args": {}},
                "not an object",
            ],
        ),
        batch_req("bad", {"fn": "pyfmt.len"}),
        req(11, "pyfmt.strftime", {"dt": {"y": 999, "mo": 3, "d": 7}, "format": "%Y|%B %d %Y"}),
        req(12, "_ctl.info", {}),
        req(13, "_ctl.exit", {"code": 3}),
        req(14, "pyfmt.len", {"text": "never answered"}),
    ]
    got, code = run_server(proto)
    want = [
        (None, "ProtocolError"),
        (None, "ProtocolError"),
        ("s", "ProtocolError"),
        ({"k": [1]}, "UnknownFunction"),
        (7, "ProtocolError"),
        (None, "ProtocolError"),
        (9, "OracleArgError"),
        (10, "ok"),
        ("mix", "ok"),
        ("bad", "ProtocolError"),
        (11, "ok"),
        (12, "ok"),
    ]
    if len(got) != len(want) or code != 3:
        fail(f"protocol run: {len(got)} responses (want {len(want)}), exit {code} (want 3)")
    for resp, (rid, cls) in zip(got, want):
        result = "ok" if resp["ok"] else resp["error_class"]
        if resp["id"] != rid or result != cls:
            fail(f"protocol: want ({rid!r}, {cls}), got ({resp['id']!r}, {result})")
    if len(got) >= 12 and got[7].get("result") != 2:
        fail(f"protocol: U+2028 raw in a request line, len = {got[7].get('result')!r}, want 2")
    if len(got) >= 12:
        items = [it.get("result") if it["ok"] else it["error_class"] for it in got[8].get("results", [])]
        want_items = [2, "KeyError", "UnknownFunction", "ProtocolError", "OracleArgError", "ProtocolError"]
        if items != want_items:
            fail(f"protocol: batch items {items!r}, want {want_items!r}")
        info = got[11]["result"]
        print(
            f"C19 strftime year 999: {got[10]['result']!r} "
            f"({info['platform']} {info['machine']} libc={info['libc'] or 'none'}, python {info['python']}, "
            f"pads_year={info['strftime_pads_year']})"
        )

    if failures:
        print(f"selftest: {len(failures)} failures", file=sys.stderr)
        sys.exit(1)
    errs = ", ".join(f"{k}={v}" for k, v in sorted(errors_by_class.items()))
    print(
        f"selftest: ok ({len(rows)} seeds, {len(ok_by_fn)} functions answered, "
        f"{sum(errors_by_class.values())} expected errors: {errs}; {len(calls)} seeds in one batch line; "
        f"namespaces {', '.join(NAMESPACES)}; protocol {len(want)} cases + exit)"
    )


if __name__ == "__main__":
    main()
