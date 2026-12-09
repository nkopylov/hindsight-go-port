"""Run TLC on the queue/consolidation models and compare with tla/expected.json.

  tools/tla/run.sh --all [--check-expected tla/expected.json]
  tools/tla/run.sh --spec QueueTLA [--cfg Q1,Q2] [--workers auto|N] (env TLC_WORKERS) [--timeout-min 30]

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
    with open(jar, "rb") as f:
        digest = hashlib.sha256(f.read()).hexdigest()
    if digest != ver["sha256"]:
        sys.exit(f"tlcrun: {jar}: sha256 {digest} != {ver['sha256']} (tools/tla/VERSION)")
    return jar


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
    cmd = ["java", "-XX:+UseParallelGC", "-cp", jar, "tlc2.TLC", "-workers", str(workers),
           "-lncheck", lncheck, "-checkpoint", "0", "-deadlock", "-metadir", meta, "-config", "run.cfg", spec + ".tla"]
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


def check_cfg(jar, name, workers, timeout_s, out_dir):
    path = os.path.join(CFG_DIR, name + ".cfg")
    spec, body, invariants, properties = parse_cfg(path)
    d = directives(path)
    lncheck = d.get("lncheck", "default")
    if "timeout-min" in d:
        timeout_s = float(d["timeout-min"]) * 60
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
    ap.add_argument("--timeout-min", type=float, default=30)
    ap.add_argument("--out", default=os.path.join(ROOT, "out", "tla"))
    a = ap.parse_args()
    names = sorted(f[:-4] for f in os.listdir(CFG_DIR) if f.endswith(".cfg"))
    if a.cfg:
        names = [n for n in a.cfg.split(",") if n]
    if a.spec:
        names = [n for n in names if parse_cfg(os.path.join(CFG_DIR, n + ".cfg"))[0] == a.spec]
    if not (a.all or a.spec or a.cfg):
        ap.error("give --all, --spec or --cfg")
    os.makedirs(a.out, exist_ok=True)
    jar = ensure_jar()
    results = []
    worst = 0.0
    for n in names:
        r = check_cfg(jar, n, a.workers, a.timeout_min * 60, a.out)
        results.append(r)
        worst = max(worst, r["seconds"])
        summary = ", ".join(f"{k}={v}" for k, v in sorted(r["properties"].items()))
        print(f"{n} [{r['spec']}] {r['seconds']}s: {summary}", flush=True)
    if not a.check_expected:
        return 0
    with open(a.check_expected) as f:
        expected = json.load(f)
    code, lines = compare(expected, results)
    for line in lines:
        print(line)
    if any(v in ("timeout", "error") for r in results for v in r["properties"].values()):
        code = 1
    print(f"check-expected: exit {code}; slowest cfg {worst}s")
    return code


if __name__ == "__main__":
    sys.exit(main())
