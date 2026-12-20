"""Phase-5 preflight (plan phase 5, P5.0 and §2). Run through scripts/p5/preflight.sh.

Each check names the phase-5 milestones it blocks. The exit code is 1 when a failed check blocks one of the
milestones asked for (--milestone, default all). Report: runs/p5/preflight.json.
Gate reports and Go hook declarations are read from HEAD, so uncommitted work never turns a check green.
"""

from __future__ import annotations

import argparse
import inspect
import json
import re
import subprocess
import sys
import time
from importlib.metadata import PackageNotFoundError, version
from pathlib import Path

REPO = Path(__file__).resolve().parents[2]
PY = REPO / ".venv-ref" / "bin" / "python"
ALL = ("5A", "5B", "5C")

results: list[dict] = []


def check(cid: str, milestones: tuple[str, ...], blocks: str, ok: bool, detail: str) -> None:
    results.append({"id": cid, "status": "ok" if ok else "fail", "milestones": list(milestones), "blocks": blocks,
                    "detail": detail})


def run(cmd: list[str], timeout: int = 1800) -> tuple[int, str]:
    p = subprocess.run(cmd, check=False, cwd=REPO, capture_output=True, text=True, timeout=timeout)
    return p.returncode, (p.stdout + p.stderr).strip()


def read(rel: str) -> str | None:
    """The file as committed at HEAD: other tasks' uncommitted work is not evidence."""
    p = subprocess.run(["git", "show", f"HEAD:{rel}"], check=False, cwd=REPO, capture_output=True)
    return p.stdout.decode("utf-8") if p.returncode == 0 else None


def committed_go(rel: str) -> list[str]:
    out = subprocess.run(["git", "ls-tree", "-r", "--name-only", "HEAD", "--", rel], check=False, cwd=REPO,
                         capture_output=True, text=True).stdout
    return [f for f in out.splitlines() if f.endswith(".go") and not f.endswith("_test.go")]


def reference() -> None:
    rc, out = run(["scripts/harness/doctor.sh"])
    try:
        failed = sorted(k for k, v in json.loads(out)["checks"].items() if not v)
    except (ValueError, KeyError):
        failed = ["no report"]
    check("ref-doctor", ALL, "all", rc == 0 and not failed,
          "python, prod freeze, refpatches, postgres, pgvector, libfaketime" if rc == 0 else "failed: " + ", ".join(failed))
    want = {"hindsight-api-slim": "1.3.0", "fastmcp": "4.2.6", "mcp": "2.3.0", "pydantic": "2.14.4"}
    have = {}
    for pkg in want:
        try:
            have[pkg] = version(pkg)
        except PackageNotFoundError:
            have[pkg] = None
    bad = [f"{p} {have[p]} (want {v})" for p, v in want.items() if have[p] != v]
    check("ref-versions", ALL, "all", not bad,
          ", ".join(f"{p} {v}" for p, v in have.items()) if not bad else "; ".join(bad))


def gates() -> None:
    p1 = read("docs/reports/phase-1/P1.34.md") or ""
    check("gate-G1", ALL, "all", "`make gate-p1-cloud` and `make gate-p1-mac` each exit 0" in p1,
          "docs/reports/phase-1/P1.34.md: make gate-p1-cloud and gate-p1-mac exit 0 twice")

    mock = re.findall(r"phase2-mock: (\d+)/(\d+) scenarios green, (\d+) failed", read("docs/reports/phase-2/P2.35.md") or "")
    replay = re.findall(r"phase2-replay: (\d+)/(\d+) scenarios green, (\d+) failed",
                        read("docs/reports/phase-2/P2.36.md") or "")
    ok = bool(mock) and bool(replay) and all(f == "0" for *_, f in mock + replay)
    check("gate-G2-prod", ALL, "all", ok,
          "phase2-mock " + ", ".join(f"{g}/{n} green {f} failed" for g, n, f in mock)
          + "; phase2-replay " + ", ".join(f"{g}/{n} green {f} failed" for g, n, f in replay)
          + " (docs/reports/phase-2/P2.35.md, P2.36.md)")

    try:
        s = json.loads(read("docs/reports/phase-3/P3.21-gate-public-summary.json") or "")
        bad = [g["gate"] for g in s["gates"] if g["status"] != "pass"]
        ok, detail = s.get("M3a") is True and not bad, f"M3a {s.get('M3a')}, {len(s['gates'])} gates, failing: {bad}"
    except (ValueError, KeyError) as e:
        ok, detail = False, f"docs/reports/phase-3/P3.21-gate-public-summary.json unreadable: {e}"
    check("gate-M3a", ALL, "all", ok, detail)

    rel = "docs/reports/phase-4/gate-summary.json"
    text = read(rel)
    try:
        g4 = json.loads(text)["gates"] if text is not None else {}
    except (ValueError, KeyError, TypeError) as e:
        g4, text = {}, f"unreadable: {e}"
    for gate, passes in (("G4-prod", 1), ("G4-full", 2)):
        g = g4.get(gate) or {}
        per_pass = g.get("per_pass") or []
        ok = g.get("status") == "green" and len(per_pass) >= passes and all(x == "green" for x in per_pass)
        check(f"gate-{gate}", ("5B", "5C"), "P5.19, P5.19b, phase gates P5.31-P5.35", ok,
              f"{rel}: gates.{gate}.status green, per_pass {passes}x green; have status {g.get('status')}, "
              f"per_pass {per_pass}" + (" (not written yet, P4.34)" if text is None else ""))


def goldens() -> None:
    for cid, script in (("prompts-extract", "tools/prompts/extract.py"),
                        ("prompts-render", "tools/prompts/render_goldens.py"),
                        ("schemas-dump", "tools/schemas/dump_schemas.py")):
        t = time.monotonic()
        rc, out = run([str(PY), "-I", script, "--check"])
        last = out.splitlines()[-1] if out else ""
        check(cid, ALL, "all", rc == 0, f"{script} --check: exit {rc}, {round(time.monotonic() - t)} s: {last[:300]}")


def tools_of(rel: str) -> list[dict]:
    return json.loads((REPO / rel).read_bytes()).get("result", {}).get("tools", [])


def mcp() -> None:
    base = "testdata/mcp/kb-off"
    want = {"": (39, 36), "/instructions": (39, 36), "/enabled-tools": (4, 3)}
    problems, seen = [], []
    for variant, counts in want.items():
        for ep, n in zip(("multi", "single"), counts):
            for method in ("initialize", "tools-list"):
                for ext in ("wire.json", "http.txt"):
                    if not (REPO / f"{base}{variant}/{ep}-{method}.{ext}").is_file():
                        problems.append(f"missing {base}{variant}/{ep}-{method}.{ext}")
            try:
                got = len(tools_of(f"{base}{variant}/{ep}-tools-list.wire.json"))
            except (OSError, ValueError) as e:
                problems.append(f"{base}{variant}/{ep}: {e}")
                continue
            seen.append(f"{variant or 'kb-off'}/{ep} {got}")
            if got != n:
                problems.append(f"{base}{variant}/{ep}: {got} tools, want {n}")
    for ep in ("multi", "single"):
        try:
            desc = {t["name"]: t.get("description", "") for t in tools_of(f"{base}/instructions/{ep}-tools-list.wire.json")}
        except (OSError, ValueError):
            continue
        for name in ("retain", "recall"):
            if "\n\nAdditional instructions: " not in desc.get(name, ""):
                problems.append(f"{base}/instructions/{ep}: {name} has no MCP_INSTRUCTIONS suffix")
    readme = read("testdata/mcp/README.md") or ""
    if "fastmcp 4.2.6, mcp 2.3.0" not in readme:
        problems.append("testdata/mcp/README.md does not name fastmcp 4.2.6 / mcp 2.3.0")
    check("mcp-kb-off", ("5C",), "P5.0b, P5.23-P5.29", not problems, "; ".join(problems) or ", ".join(seen))


def tooldefs() -> None:
    import yaml
    from hindsight_api.engine.reflect.tools_schema import get_reflect_tools

    params = list(inspect.signature(get_reflect_tools).parameters)
    manifest = yaml.safe_load(read("prompts/manifest.yaml") or "{}")
    flags = manifest.get("dumps", {}).get("reflect_tools", {}).get("flags", [])
    args = [f["arg"] for f in flags]
    files = sorted(p.name for p in (REPO / "prompts/reflect/tools").glob("*.json"))
    expect = 2 ** len(params)
    ok = sorted(args) == sorted(params) and len(files) == expect
    check("reflect-tooldefs", ("5A",), "P5.2, P5.10", ok,
          f"get_reflect_tools({', '.join(params)}); manifest flags {args}; "
          f"{len(files)} files in prompts/reflect/tools, want {expect}")


GO_TOKENS = re.compile(r'//[^\n]*|/\*.*?\*/|"(?:\\.|[^"\\\n])*"|`[^`]*`|\'(?:\\.|[^\'\\\n])+\'', re.DOTALL)


def go_code(src: str) -> str:
    """Go source with comments blanked (newlines kept); string literals stay."""
    return GO_TOKENS.sub(lambda m: re.sub(r"[^\n]", " ", m[0]) if m[0][:2] in ("//", "/*") else m[0], src)


def go_side() -> None:
    pkgs = ["./internal/pyfmt", "./internal/pyjson", "./internal/pyre", "./internal/pyiso", "./internal/tokenizer",
            "./internal/ids", "./internal/clock", "./internal/banks", "./internal/configresolver", "./internal/tags",
            "./internal/operations", "./internal/stats", "./internal/httpapi/...", "./internal/llm/...",
            "./internal/embeddings/...", "./internal/llmtrace", "./internal/difflib", "./internal/worker",
            "./internal/recall/...", "./cmd/hsrun", "./cmd/hsreplay", "./cmd/hsdump", "./cmd/hsfakellm",
            "./tools/httpdiff", "./tools/specdiff"]
    rc, out = run(["go", "build", *pkgs])
    check("go-build", ALL, "all", rc == 0, "phases 0-3 packages of §2 build" if rc == 0 else out[-1500:])

    def grep(rel: str, pattern: str) -> bool:
        return any(re.search(pattern, go_code(read(f) or ""), re.MULTILINE) for f in committed_go(rel))

    def grep_worktree(rel: str, pattern: str) -> bool:
        return any(re.search(pattern, go_code(p.read_text(encoding="utf-8")), re.MULTILINE)
                   for p in (REPO / rel).rglob("*.go") if not p.name.endswith("_test.go"))

    check("mockllm-call-with-tools", ("5A",), "P5.3", grep("internal/llm/mock", r"^func \(m \*LLM\) CallWithTools\("),
          "internal/llm/mock: (*LLM).CallWithTools")
    check("recall-reflect-options", ("5A",), "P5.10", grep("internal/recall/pipeline", r"^func ReflectOptions\("),
          "internal/recall/pipeline.ReflectOptions (one connection, quiet)")

    rc, out = run([str(PY), "-I", "scripts/p5/phase4_hooks_selftest.py"])
    check("phase4-hooks-regex", ("5B",), "P5.19, P5.19b", rc == 0, out.splitlines()[-1] if out else f"exit {rc}")
    for line in (read("scripts/p5/phase4-hooks.tsv") or "").splitlines():
        if not line or line.startswith("#"):
            continue
        cid, blocks, pkgs4, pattern, what = line.split("\t")
        hits = [d for d in pkgs4.split() if grep(d, pattern)]
        absent = [d for d in pkgs4.split() if not committed_go(d)]
        pending = [d for d in pkgs4.split() if (REPO / d).is_dir() and grep_worktree(d, pattern)]
        check(f"phase4-{cid}", ("5B",), blocks, bool(hits),
              f"{what}: " + (f"found in {', '.join(hits)} at HEAD" if hits else
                             f"/{pattern}/ not in {pkgs4} at HEAD"
                             + (f" (not committed: {', '.join(absent)})" if absent else "")
                             + (f" (uncommitted match in {', '.join(pending)})" if pending else "")))


def harness() -> None:
    s20 = REPO / "recordings/synthetic/S20-reflect"
    ok = (REPO / "corpus/synthetic/S20-reflect.yaml").is_file() and s20.is_dir() and any(s20.rglob("*"))
    check("scenario-S20", ("5A",), "P5.1, P5.15", ok, "corpus/synthetic/S20-reflect.yaml and recordings/synthetic/S20-reflect")

    rc, out = run([str(PY), "-I", "-c", ("import json,subprocess,sys\n"
                   "p=subprocess.run([sys.executable,'-I','tools/pyoracle/server.py'],input='{\"id\":1,\"fn\":\"_ctl.info\",\"args\":{}}\\n',"
                   "capture_output=True,text=True,timeout=300)\n"
                   "print(len(json.loads(p.stdout.splitlines()[0])['result']['functions']))")])
    check("pyoracle", ALL, "all", rc == 0, f"tools/pyoracle/server.py answers _ctl.info: {out.splitlines()[-1] if out else ''} functions")

    try:
        b = json.loads(read("baselines/python-1.3.3/systest.json") or "")
        n = len(b["tests"])
        ok = ((REPO / "harness/systest").is_dir() and (REPO / "baselines/python-1.3.3/systest-requests.jsonl.zst").is_file()
              and n > 0 and n == b.get("collected_expected"))
        detail = f"harness/systest, systest.json {n} tests (collected_expected {b.get('collected_expected')}), systest-requests.jsonl.zst"
    except (ValueError, KeyError) as e:
        ok, detail = False, f"baselines/python-1.3.3/systest.json unreadable: {e}"
    check("systest-baseline", ("5C",), "P5.31-P5.33", ok, detail)


def main() -> int:
    ap = argparse.ArgumentParser(description=__doc__)
    ap.add_argument("--milestone", choices=(*ALL, "all"), default="all")
    ap.add_argument("--out", default="runs/p5/preflight.json")
    args = ap.parse_args()
    scope = set(ALL) if args.milestone == "all" else {args.milestone}

    reference()
    gates()
    tooldefs()
    mcp()
    go_side()
    harness()
    goldens()

    fails = 0
    for r in results:
        blocking = r["status"] == "fail" and scope & set(r["milestones"])
        if r["status"] == "fail" and not blocking:
            r["status"] = "blocked-outside-scope"
        fails += bool(blocking)
        tag = {"ok": "ok   ", "fail": "FAIL ", "blocked-outside-scope": "block"}[r["status"]]
        print(f"{tag} {r['id']:<34} [{','.join(r['milestones'])}] {r['detail']}"
              + ("" if r["status"] == "ok" else f"  -> blocks {r['blocks']}"))
    report = {"milestone": args.milestone, "failures": fails,
              "blocked_outside_scope": [r["id"] for r in results if r["status"] == "blocked-outside-scope"],
              "checks": results}
    out = REPO / args.out
    out.parent.mkdir(parents=True, exist_ok=True)
    out.write_text(json.dumps(report, indent=2, ensure_ascii=False) + "\n", encoding="utf-8")
    print(f"preflight ({args.milestone}): {fails} failures, {len(report['blocked_outside_scope'])} outside scope; {args.out}")
    return 1 if fails else 0


if __name__ == "__main__":
    sys.exit(main())
