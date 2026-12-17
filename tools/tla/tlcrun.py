"""Run TLC on the queue/consolidation models and compare with tla/expected.json.

  tools/tla/run.sh --all [--check-expected tla/expected.json]
  tools/tla/run.sh --spec QueueTLA [--cfg Q1,Q2] [--workers auto|N] (env TLC_WORKERS) [--timeout-min 30]
  tools/tla/run.sh --nightly | --all --skip-nightly (env HS_TLC_SKIP_NIGHTLY=1)

Nightly set (tools/tla/nightly.txt): the long liveness cfgs. --nightly selects them;
--skip-nightly (or HS_TLC_SKIP_NIGHTLY=1) drops them from any selection, for fix rounds only:
the wave-end gate runs without it, so every cfg is checked.

Result cache (INF.4): a cfg whose every verdict is holds or violates is stored under the sha256 of
its inputs (cfg bytes, the spec and the tla/ modules it EXTENDS or INSTANCEs, the tla2tools jar,
java -version and the JAVA option env vars, the TLC command line with workers, lncheck and timeout,
this script, the platform) in $HS_TLCCACHE_DIR (default ~/.cache/hindsight-go-port/tlccache) and
restored (json, log and traces as stored) instead of running TLC. --no-cache or HS_NO_CACHE=1
bypasses it; --cache-verify N (default $HS_CACHE_VERIFY) reruns N random hits fresh and fails,
deleting the entry, unless the verdicts and the distinct states of every holding run are equal;
--cache-key prints the keys and exits.

Each tla/cfg/<name>.cfg starts with a line "\\* spec: <Module>". Every
INVARIANT and PROPERTY named in a cfg gets its own verdict (holds | violates):
TLC stops at the first violation, so a violated name is dropped and TLC runs
again on the rest; when TLC reports a temporal violation without a name, the
invariants and then each property are checked in runs of their own. Per-cfg results go to out/tla/<cfg>.json and each
counterexample to out/tla/traces/<cfg>-<property>.txt; TLC's own output of
every run is appended to out/tla/<cfg>.log while it runs.

Optional cfg header lines: "\\* lncheck: final" (TLC checks liveness once on
the full graph instead of periodically) and "\\* timeout-min: N" (this cfg's
limit instead of --timeout-min).

--check-expected exit codes: 0 every verdict matches; 1 mismatch, TLC error,
timeout or a property without an expectation; 2 matches except findings marked
"violates-unreproduced" that carry no "signed_off".
"""

import argparse
import hashlib
import json
import os
import platform
import random
import re
import shutil
import subprocess
import sys
import tempfile
import time
import urllib.request

ROOT = os.path.dirname(os.path.dirname(os.path.dirname(os.path.abspath(__file__))))
TLA_DIR = os.path.join(ROOT, "tla")
CFG_DIR = os.path.join(TLA_DIR, "cfg")
NIGHTLY = os.path.join(ROOT, "tools", "tla", "nightly.txt")
CACHE_SCHEMA = "tlccache/1"
JAVA_ENV = ("JAVA_TOOL_OPTIONS", "_JAVA_OPTIONS", "JDK_JAVA_OPTIONS", "JAVA_HOME")
KEYWORDS = {
    "SPECIFICATION", "INIT", "NEXT", "CONSTANT", "CONSTANTS", "INVARIANT", "INVARIANTS",
    "PROPERTY", "PROPERTIES", "SYMMETRY", "CONSTRAINT", "CONSTRAINTS", "ACTION_CONSTRAINT",
    "ACTION_CONSTRAINTS", "VIEW", "CHECK_DEADLOCK", "POSTCONDITION", "ALIAS",
}


def read_version():
    out = {}
    with open(os.path.join(ROOT, "tools", "tla", "VERSION")) as f:
        for line in f:
            if "=" in line:
                k, v = line.strip().split("=", 1)
                out[k] = v
    return out


def ensure_jar():
    ver = read_version()
    jar = os.environ.get("TLA2TOOLS_JAR") or os.path.join(
        os.environ.get("XDG_CACHE_HOME") or os.path.expanduser("~/.cache"),
        "hindsight-go-port", "tla", f"tla2tools-{ver['version']}.jar")
    if not os.path.exists(jar):
        os.makedirs(os.path.dirname(jar), exist_ok=True)
        tmp = jar + ".part"
        with urllib.request.urlopen(ver["url"]) as r, open(tmp, "wb") as f:
            shutil.copyfileobj(r, f)
        os.replace(tmp, jar)
    digest = sha_file(jar)
    if digest != ver["sha256"]:
        sys.exit(f"tlcrun: {jar}: sha256 {digest} != {ver['sha256']} (tools/tla/VERSION)")
    return jar


def sha_file(path):
    with open(path, "rb") as f:
        return hashlib.sha256(f.read()).hexdigest()


def parse_cfg(path):
    """Return (spec, body lines without INVARIANT/PROPERTY sections, invariants, properties)."""
    spec = None
    body, invariants, properties = [], [], []
    section = None
    with open(path) as f:
        for raw in f:
            m = re.match(r"\\\*\s*spec:\s*(\w+)", raw.strip())
            if m:
                spec = m.group(1)
            line = re.sub(r"\\\*.*", "", raw).rstrip()
            toks = line.split()
            if toks and toks[0] in KEYWORDS:
                section = toks[0]
                rest = toks[1:]
            else:
                rest = toks
            if section in ("INVARIANT", "INVARIANTS"):
                invariants += rest
            elif section in ("PROPERTY", "PROPERTIES"):
                properties += rest
            else:
                body.append(raw.rstrip("\n"))
    if spec is None:
        sys.exit(f"tlcrun: {path}: missing '\\* spec: <Module>' line")
    return spec, body, invariants, properties


def directives(path):
    """Header lines "\\* <key>: <value>" of a cfg."""
    out = {}
    with open(path) as f:
        for raw in f:
            m = re.match(r"\\\*\s*([\w-]+):\s*(\S+)\s*$", raw.strip())
            if m:
                out[m.group(1)] = m.group(2)
    return out


def tlc_cmd(jar, workers, lncheck, meta, spec):
    return ["java", "-XX:+UseParallelGC", "-cp", jar, "tlc2.TLC", "-workers", str(workers),
            "-lncheck", lncheck, "-checkpoint", "0", "-deadlock", "-metadir", meta, "-config", "run.cfg", spec + ".tla"]


def run_tlc(jar, spec, body, invariants, properties, workers, timeout_s, workdir, log_path, lncheck):
    cfg = os.path.join(workdir, "run.cfg")
    with open(cfg, "w") as f:
        f.write("\n".join(body) + "\n")
        if invariants:
            f.write("INVARIANT " + " ".join(invariants) + "\n")
        if properties:
            f.write("PROPERTY " + " ".join(properties) + "\n")
    meta = os.path.join(workdir, "states")
    shutil.copy(os.path.join(TLA_DIR, spec + ".tla"), workdir)
    cmd = tlc_cmd(jar, workers, lncheck, meta, spec)
    started = time.monotonic()
    out_path = os.path.join(workdir, "tlc.out")
    with open(out_path, "w") as out_f:
        proc = subprocess.Popen(cmd, cwd=workdir, stdout=out_f, stderr=subprocess.STDOUT)
        try:
            proc.wait(timeout=timeout_s)
            timed_out = False
        except subprocess.TimeoutExpired:
            proc.kill()
            proc.wait()
            timed_out = True
    with open(out_path) as f:
        out = f.read()
    with open(log_path, "a") as f:
        f.write(f"### INVARIANT {' '.join(invariants)} PROPERTY {' '.join(properties)}\n{out}\n")
    shutil.rmtree(meta, ignore_errors=True)
    return out, timed_out, time.monotonic() - started


def stats(out):
    s = {}
    m = re.findall(r"([\d,]+) states generated, ([\d,]+) distinct states found", out)
    if m:
        s["states_generated"] = int(m[-1][0].replace(",", ""))
        s["distinct_states"] = int(m[-1][1].replace(",", ""))
    m = re.search(r"depth of the complete state graph search is (\d+)", out)
    if m:
        s["depth"] = int(m.group(1))
    return s


def trace_of(out):
    m = re.search(r"Error: The (?:behavior up to this point is|following behavior constitutes "
                  r"a counter-example):\n(.*?)(?:\n[\d,]+ states generated|\nFinished checking temporal|\Z)",
                  out, re.S)
    text = m.group(1) if m else ""
    return text, len(re.findall(r"^State \d+:", text, re.M))


def cfg_settings(name, timeout_s):
    path = os.path.join(CFG_DIR, name + ".cfg")
    spec, body, invariants, properties = parse_cfg(path)
    d = directives(path)
    if "timeout-min" in d:
        timeout_s = float(d["timeout-min"]) * 60
    return path, spec, body, invariants, properties, d.get("lncheck", "default"), timeout_s


def check_cfg(jar, name, workers, timeout_s, out_dir):
    _, spec, body, invariants, properties, lncheck, timeout_s = cfg_settings(name, timeout_s)
    verdicts, runs = {}, []
    t0 = time.monotonic()
    log_path = os.path.join(out_dir, name + ".log")
    open(log_path, "w").close()

    def once(inv, prop, workdir):
        """One TLC run; returns 'holds', ('violates', name), 'temporal', 'timeout' or 'error'."""
        out, timed_out, secs = run_tlc(jar, spec, body, inv, prop, workers, timeout_s, workdir, log_path, lncheck)
        run = {"invariants": inv, "properties": prop, "seconds": round(secs, 1), **stats(out)}
        runs.append(run)
        if timed_out:
            run["result"] = "timeout"
            return "timeout"
        m = re.search(r"Error: (?:Invariant|Action property) (\w+) is violated", out)
        temporal = "Temporal properties were violated" in out
        if m or (temporal and len(prop) == 1 and not inv):
            bad = m.group(1) if m else prop[0]
            text, length = trace_of(out)
            run.update(result="violates", property=bad, trace_length=length)
            os.makedirs(os.path.join(out_dir, "traces"), exist_ok=True)
            with open(os.path.join(out_dir, "traces", f"{name}-{bad}.txt"), "w") as f:
                f.write(text)
            return ("violates", bad)
        if temporal:
            run["result"] = "temporal-unattributed"
            return "temporal"
        if "Model checking completed. No error has been found." in out:
            run["result"] = "holds"
            return "holds"
        run["result"] = "error"
        run["tail"] = out[-3000:]
        return "error"

    def drain(inv, prop, workdir):
        """Run until the remaining names hold; returns the names left unattributed."""
        while inv or prop:
            r = once(inv, prop, workdir)
            if isinstance(r, tuple):
                verdicts[r[1]] = "violates"
                inv = [x for x in inv if x != r[1]]
                prop = [x for x in prop if x != r[1]]
            elif r == "temporal":
                return inv, prop
            else:
                for n in inv + prop:
                    verdicts[n] = r
                return [], []
        return [], []

    with tempfile.TemporaryDirectory(dir=out_dir) as workdir:
        inv, prop = drain(list(invariants), list(properties), workdir)
        if inv or prop:
            drain(inv, [], workdir)
            for p in prop:
                drain([], [p], workdir)
    result = {"spec": spec, "cfg": name, "properties": verdicts, "runs": runs,
              "seconds": round(time.monotonic() - t0, 1)}
    with open(os.path.join(out_dir, name + ".json"), "w") as f:
        json.dump(result, f, indent=2, sort_keys=True)
        f.write("\n")
    return result


def modules(spec):
    """sha256 of the spec and of every tla/ module it EXTENDS or INSTANCEs, transitively."""
    out, todo = {}, [spec]
    while todo:
        m = todo.pop()
        p = os.path.join(TLA_DIR, m + ".tla")
        if m in out or not os.path.exists(p):
            continue
        out[m] = sha_file(p)
        with open(p) as f:
            text = re.sub(r"\\\*.*", "", f.read())
        for ext in re.findall(r"^\s*EXTENDS\s+(.+)$", text, re.M):
            todo += [x.strip() for x in ext.split(",") if x.strip()]
        todo += re.findall(r"\bINSTANCE\s+(\w+)", text)
    return out


_java = None


def java_version():
    global _java
    if _java is None:
        r = subprocess.run(["java", "-version"], capture_output=True, text=True)
        _java = r.stdout + r.stderr
    return _java


def cache_key(jar, name, workers, timeout_s):
    """The key of one cfg's result, and its inputs."""
    path, spec, _, _, _, lncheck, timeout_s = cfg_settings(name, timeout_s)
    u = platform.uname()
    inputs = {
        "cfg": sha_file(path),
        "modules": modules(spec),
        "jar": sha_file(jar),
        "java": java_version(),
        "java_env": {k: os.environ[k] for k in JAVA_ENV if k in os.environ},
        "command": tlc_cmd("<jar>", workers, lncheck, "<metadir>", spec),
        "workers_auto_cpus": os.cpu_count() if str(workers) == "auto" else None,
        "timeout_s": timeout_s,
        "tlcrun": sha_file(os.path.abspath(__file__)),
        "platform": [u.system, u.release, u.machine],
    }
    blob = json.dumps({"schema": CACHE_SCHEMA, "name": name, "inputs": inputs}, sort_keys=True)
    return hashlib.sha256(blob.encode()).hexdigest(), inputs


def cache_dir():
    return os.environ.get("HS_TLCCACHE_DIR") or os.path.join(
        os.environ.get("XDG_CACHE_HOME") or os.path.expanduser("~/.cache"), "hindsight-go-port", "tlccache")


def entry_dir(cdir, key):
    return os.path.join(cdir, key[:2], key)


def cache_get(cdir, key, name):
    """The stored entry of key, or None; an entry that fails its checks is deleted."""
    d = entry_dir(cdir, key)
    if not os.path.isdir(d):
        return None
    try:
        with open(os.path.join(d, "meta.json")) as f:
            meta = json.load(f)
        with open(os.path.join(d, "result.json"), "rb") as f:
            raw = f.read()
        with open(os.path.join(d, "tlc.log"), "rb") as f:
            log = f.read()
        traces = {}
        for t, digest in meta["traces"].items():
            with open(os.path.join(d, "traces", t), "rb") as f:
                traces[t] = f.read()
            if hashlib.sha256(traces[t]).hexdigest() != digest:
                raise ValueError(f"trace {t} altered")
        result = json.loads(raw)
        if (meta["key"] != key or meta["name"] != name or result["cfg"] != name
                or hashlib.sha256(raw).hexdigest() != meta["result"] or hashlib.sha256(log).hexdigest() != meta["log"]
                or not cacheable(result)):
            raise ValueError("entry does not match its key")
    except (OSError, ValueError, KeyError, TypeError) as e:
        print(f"tlcrun: cache entry {key} unreadable, deleted: {e}", flush=True)
        shutil.rmtree(d, ignore_errors=True)
        return None
    return {"result": result, "json": raw, "log": log, "traces": traces, "meta": meta}


def cacheable(result):
    return bool(result["properties"]) and all(v in ("holds", "violates") for v in result["properties"].values())


def cache_put(cdir, key, inputs, name, out_dir):
    """Store the files check_cfg wrote for name; the rename makes the entry appear whole."""
    with open(os.path.join(out_dir, name + ".json"), "rb") as f:
        raw = f.read()
    with open(os.path.join(out_dir, name + ".log"), "rb") as f:
        log = f.read()
    traces = {}
    for prop, v in json.loads(raw)["properties"].items():
        t = f"{name}-{prop}.txt"
        p = os.path.join(out_dir, "traces", t)
        if v == "violates" and os.path.exists(p):
            with open(p, "rb") as f:
                traces[t] = f.read()
    final = entry_dir(cdir, key)
    os.makedirs(os.path.dirname(final), exist_ok=True)
    tmp = tempfile.mkdtemp(dir=os.path.dirname(final), prefix=".tmp-")
    try:
        os.makedirs(os.path.join(tmp, "traces"))
        for t, b in traces.items():
            with open(os.path.join(tmp, "traces", t), "wb") as f:
                f.write(b)
        with open(os.path.join(tmp, "result.json"), "wb") as f:
            f.write(raw)
        with open(os.path.join(tmp, "tlc.log"), "wb") as f:
            f.write(log)
        meta = {"schema": CACHE_SCHEMA, "key": key, "name": name, "inputs": inputs,
                "created": time.strftime("%Y-%m-%dT%H:%M:%SZ", time.gmtime()), "origin": os.path.abspath(out_dir),
                "result": hashlib.sha256(raw).hexdigest(), "log": hashlib.sha256(log).hexdigest(),
                "traces": {t: hashlib.sha256(b).hexdigest() for t, b in traces.items()}}
        with open(os.path.join(tmp, "meta.json"), "w") as f:
            json.dump(meta, f, indent=2, sort_keys=True)
        try:
            os.rename(tmp, final)
        except OSError:
            if not os.path.isdir(final):
                raise
    finally:
        shutil.rmtree(tmp, ignore_errors=True)


def cache_restore(entry, name, out_dir):
    with open(os.path.join(out_dir, name + ".json"), "wb") as f:
        f.write(entry["json"])
    with open(os.path.join(out_dir, name + ".log"), "wb") as f:
        f.write(entry["log"])
    if entry["traces"]:
        os.makedirs(os.path.join(out_dir, "traces"), exist_ok=True)
    for t, b in entry["traces"].items():
        with open(os.path.join(out_dir, "traces", t), "wb") as f:
            f.write(b)


def same_result(a, b):
    """Equal verdicts, and equal distinct states in the runs that held (the worker count does not change them)."""
    def held(r):
        return sorted((sorted(x["invariants"]), sorted(x["properties"]), x.get("distinct_states", -1))
                      for x in r["runs"] if x.get("result") == "holds")
    return a["properties"] == b["properties"] and held(a) == held(b)


def read_nightly():
    with open(NIGHTLY) as f:
        return [n for n in (ln.split("#")[0].strip() for ln in f) if n]


def compare(expected, results):
    code = 0
    lines = []
    for res in results:
        exp = expected.get(res["spec"], {}).get(res["cfg"])
        if exp is None:
            lines.append(f"{res['cfg']}: no entry in expected.json")
            code = 1
            continue
        props = exp["properties"]
        for name in sorted(set(props) | set(res["properties"])):
            got = res["properties"].get(name, "missing")
            e = props.get(name)
            if e is None:
                lines.append(f"{res['cfg']}.{name}: {got}, not in expected.json")
                code = 1
                continue
            if isinstance(e, str):
                e = {"expect": e}
            want = e["expect"]
            if want == "violates-unreproduced":
                if got != "violates":
                    lines.append(f"{res['cfg']}.{name}: expected a violation (unreproduced), got {got}")
                    code = 1
                elif not e.get("signed_off"):
                    lines.append(f"{res['cfg']}.{name}: violates, finding {e.get('finding', '?')} "
                                 f"awaits a Python repro or signed_off")
                    if code == 0:
                        code = 2
                else:
                    lines.append(f"{res['cfg']}.{name}: violates (signed off: {e['signed_off']})")
            elif want != got:
                lines.append(f"{res['cfg']}.{name}: expected {want}, got {got}")
                code = 1
            else:
                lines.append(f"{res['cfg']}.{name}: {got} ok")
    return code, lines


def main():
    ap = argparse.ArgumentParser()
    ap.add_argument("--spec", help="only cfgs of this module")
    ap.add_argument("--cfg", help="comma-separated cfg names")
    ap.add_argument("--all", action="store_true")
    ap.add_argument("--check-expected")
    ap.add_argument("--workers", default=os.environ.get("TLC_WORKERS", "auto"))
    ap.add_argument("--timeout-min", type=float, default=float(os.environ.get("TLC_TIMEOUT_MIN") or 30),
                    help="per-cfg limit unless the cfg sets its own (also TLC_TIMEOUT_MIN)")
    ap.add_argument("--out", default=os.path.join(ROOT, "out", "tla"))
    ap.add_argument("--nightly", action="store_true", help="the cfgs of tools/tla/nightly.txt")
    ap.add_argument("--skip-nightly", action="store_true", default=os.environ.get("HS_TLC_SKIP_NIGHTLY") == "1",
                    help="drop the nightly set, fix rounds only (also HS_TLC_SKIP_NIGHTLY=1)")
    ap.add_argument("--no-cache", action="store_true", default=os.environ.get("HS_NO_CACHE") == "1",
                    help="run TLC on every cfg (also HS_NO_CACHE=1)")
    ap.add_argument("--cache-verify", type=int, default=int(os.environ.get("HS_CACHE_VERIFY") or 0),
                    help="rerun N random cache hits fresh, fail unless equal (default $HS_CACHE_VERIFY)")
    ap.add_argument("--cache-key", action="store_true", help="print the cache keys and their inputs and exit")
    ap.add_argument("--tla-dir", help=argparse.SUPPRESS)
    a = ap.parse_args()
    global TLA_DIR, CFG_DIR
    if a.tla_dir:
        TLA_DIR = os.path.abspath(a.tla_dir)
        CFG_DIR = os.path.join(TLA_DIR, "cfg")
    names = sorted(f[:-4] for f in os.listdir(CFG_DIR) if f.endswith(".cfg"))
    if a.cfg:
        names = [n for n in a.cfg.split(",") if n]
    if a.spec:
        names = [n for n in names if parse_cfg(os.path.join(CFG_DIR, n + ".cfg"))[0] == a.spec]
    nightly = read_nightly()
    if a.nightly:
        names = [n for n in names if n in nightly]
    if not (a.all or a.spec or a.cfg or a.nightly):
        ap.error("give --all, --spec, --cfg or --nightly")
    skipped = []
    if a.skip_nightly:
        skipped = [n for n in names if n in nightly]
        names = [n for n in names if n not in nightly]
        print(f"tlcrun: NIGHTLY SET SKIPPED: {', '.join(skipped) or 'none selected'} "
              "(fix rounds only; the wave-end gate runs every cfg)", file=sys.stderr, flush=True)
    os.makedirs(a.out, exist_ok=True)
    jar = ensure_jar()
    cdir = cache_dir()
    keys = {n: cache_key(jar, n, a.workers, a.timeout_min * 60) for n in names}
    if a.cache_key:
        print(json.dumps({n: {"key": k, "inputs": i} for n, (k, i) in keys.items()}, indent=2, sort_keys=True))
        return 0
    entries = {}
    if a.no_cache:
        print("tlcrun: cache off (--no-cache or HS_NO_CACHE=1)", flush=True)
    else:
        entries = {n: e for n in names if (e := cache_get(cdir, keys[n][0], n))}
    verify = set(random.sample(sorted(entries), min(max(a.cache_verify, 0), len(entries))))
    results = []
    worst = 0.0
    bad_verify = []
    for n in names:
        key, inputs = keys[n]
        e = entries.get(n)
        note = ""
        if e and n not in verify:
            cache_restore(e, n, a.out)
            r = e["result"]
            note = f" (cached {key[:12]}, stored {e['meta']['created']})"
        else:
            r = check_cfg(jar, n, a.workers, a.timeout_min * 60, a.out)
            if e and same_result(e["result"], r):
                note = f" (cache-verify {key[:12]}: the fresh run equals the cached one)"
            elif e:
                shutil.rmtree(entry_dir(cdir, key), ignore_errors=True)
                bad_verify.append(n)
                note = f" (CACHE-VERIFY MISMATCH {key[:12]}, entry deleted; cached {e['result']['properties']})"
            elif not a.no_cache and cacheable(r):
                cache_put(cdir, key, inputs, n, a.out)
                note = f" (stored {key[:12]})"
        results.append(r)
        worst = max(worst, r["seconds"])
        summary = ", ".join(f"{k}={v}" for k, v in sorted(r["properties"].items()))
        print(f"{n} [{r['spec']}] {r['seconds']}s: {summary}{note}", flush=True)
    if bad_verify:
        print(f"tlcrun: cache-verify failed: {', '.join(bad_verify)}", flush=True)
    if not a.check_expected:
        return 1 if bad_verify else 0
    with open(a.check_expected) as f:
        expected = json.load(f)
    code, lines = compare(expected, results)
    for line in lines:
        print(line)
    if any(v in ("timeout", "error") for r in results for v in r["properties"].values()) or bad_verify:
        code = 1
    if skipped:
        print(f"check-expected: nightly set not checked: {', '.join(skipped)}")
    print(f"check-expected: exit {code}; slowest cfg {worst}s")
    return code


if __name__ == "__main__":
    sys.exit(main())
