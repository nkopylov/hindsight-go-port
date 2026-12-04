"""Reference-environment checks for P0.2 (setup-ref.sh, doctor.sh).

  refenv.py manifest <dir>            sha256 manifest of <dir>/hindsight_api/** (no __pycache__)
  refenv.py doctor [--expected FILE]  JSON report of the reference env; exit 1 if a check fails

Run with the reference interpreter (`.venv-ref/bin/python -I`): doctor inspects its own environment.
"""

import hashlib
import importlib.metadata as md
import json
import os
import platform
import re
import shutil
import subprocess
import sys
from pathlib import Path

ROOT = Path(__file__).resolve().parents[2]
REF = ROOT / "harness" / "ref"
PG_VERSION_DIR = "18.7.0"


def manifest_lines(base: Path) -> list[str]:
    pkg = base / "hindsight_api"
    rels = []
    for dirpath, dirnames, filenames in os.walk(pkg):
        dirnames[:] = [d for d in dirnames if d != "__pycache__"]
        for f in filenames:
            rels.append((Path(dirpath) / f).relative_to(base).as_posix())
    out = []
    for rel in sorted(rels):
        out.append(f"{hashlib.sha256((base / rel).read_bytes()).hexdigest()}  {rel}")
    return out


def parse_manifest(lines) -> dict[str, str]:
    out = {}
    for line in lines:
        if line.strip():
            digest, rel = line.rstrip("\n").split("  ", 1)
            out[rel] = digest
    return out


def manifest_diff(expected: dict[str, str], actual: dict[str, str]) -> dict[str, list[str]]:
    return {
        "missing": sorted(set(expected) - set(actual)),
        "extra": sorted(set(actual) - set(expected)),
        "changed": sorted(k for k in set(expected) & set(actual) if expected[k] != actual[k]),
    }


def norm(name: str) -> str:
    return re.sub(r"[-_.]+", "-", name).lower()


def parse_pins(lines) -> dict[str, tuple[str, str]]:
    out = {}
    for line in lines:
        line = line.strip()
        if line and not line.startswith("#"):
            name, version = line.split("==", 1)
            out[norm(name)] = (name, version)
    return out


def run(cmd: list[str]) -> tuple[int, str]:
    try:
        p = subprocess.run(cmd, capture_output=True, text=True)
    except OSError as e:
        return 127, str(e)
    return p.returncode, (p.stdout + p.stderr).strip()


def version_of(cmd: list[str], pattern: str) -> str | None:
    if not shutil.which(cmd[0]):
        return None
    _, out = run(cmd)
    m = re.search(pattern, out)
    return m.group(1) if m else None


def at_least(version: str | None, minimum: str) -> bool:
    if version is None:
        return False
    nums = lambda v: [int(x) for x in re.findall(r"\d+", v)[:3]]
    return nums(version) >= nums(minimum)


def pg_bin_dir() -> tuple[str, Path]:
    if os.environ.get("HSREF_PG_BIN"):
        return "env", Path(os.environ["HSREF_PG_BIN"])
    pg0 = Path.home() / ".pg0" / "installation" / PG_VERSION_DIR / "bin"
    if (pg0 / "postgres").exists():
        return "pg0", pg0
    return "pgdg", Path("/usr/lib/postgresql/18/bin")


def vector_version(bindir: Path) -> str | None:
    code, sharedir = run([str(bindir / "pg_config"), "--sharedir"])
    candidates = [Path(sharedir) / "extension"] if code == 0 else []
    candidates.append(bindir.parent / "share" / "extension")
    for d in candidates:
        ctl = d / "vector.control"
        if ctl.exists():
            m = re.search(r"default_version\s*=\s*'([^']+)'", ctl.read_text())
            return m.group(1) if m else None
    return None


def libfaketime() -> dict:
    if sys.platform == "darwin":
        prefix = run(["brew", "--prefix"])[1] if shutil.which("brew") else "/opt/homebrew"
        paths = [Path(prefix) / "lib" / "faketime" / "libfaketime.1.dylib"]
    else:
        paths = [Path(p) for p in (
            "/usr/lib/x86_64-linux-gnu/faketime/libfaketime.so.1",
            "/usr/lib/aarch64-linux-gnu/faketime/libfaketime.so.1",
            "/usr/lib/faketime/libfaketime.so.1",
            "/usr/local/lib/faketime/libfaketime.so.1",
        )]
    path = next((p for p in paths if p.exists()), None)
    version = version_of(["faketime", "--version"], r"Version\s+(\S+)")
    if version is None and shutil.which("dpkg-query"):
        code, out = run(["dpkg-query", "-W", "-f", "${Version}", "libfaketime"])
        version = out if code == 0 else None
    return {"path": str(path) if path else None, "version": version}


def doctor(expected_path: Path) -> int:
    exp = json.loads(expected_path.read_text())
    checks: dict[str, bool] = {}
    report: dict = {"platform": {"system": platform.system(), "machine": platform.machine()}}

    report["python"] = {"version": platform.python_version(), "executable": sys.executable}
    checks["python_version"] = platform.python_version() == exp["python"]

    import hindsight_api  # noqa: PLC0415 - cheap import (lazy package), version comes from it

    dist = md.distribution("hindsight-api-slim")
    direct_url = dist.read_text("direct_url.json")
    pkg_dir = Path(hindsight_api.__file__).parent
    site = pkg_dir.parent
    lock = parse_manifest((REF / "hindsight_api.sha256").read_text().splitlines())
    files_diff = manifest_diff(lock, parse_manifest(manifest_lines(site)))
    report["hindsight_api"] = {
        "version": hindsight_api.__version__,
        "dist_version": dist.version,
        "installer": (dist.read_text("INSTALLER") or "").strip(),
        "direct_url": json.loads(direct_url) if direct_url else None,
        "in_venv_site_packages": site == Path(sys.prefix, "lib", f"python{sys.version_info[0]}.{sys.version_info[1]}", "site-packages"),
        "sha256_diff": files_diff,
    }
    checks["hindsight_api_version"] = hindsight_api.__version__ == dist.version == exp["hindsight_api_slim"]
    checks["hindsight_api_from_index"] = direct_url is None and report["hindsight_api"]["in_venv_site_packages"]
    checks["hindsight_api_sha256"] = not any(files_diff.values())

    want = parse_pins((REF / "requirements-prod.txt").read_text().splitlines())
    want[norm("hindsight-api-slim")] = ("hindsight-api-slim", exp["hindsight_api_slim"])
    code, freeze = run([sys.executable, "-I", "-m", "pip", "freeze"])
    have = parse_pins(freeze.splitlines()) if code == 0 else {}
    allowed = {norm(e["package"]): e["reason"] for e in exp.get("freeze_exceptions", [])}
    diff = []
    for key in sorted(set(want) | set(have)):
        w, h = want.get(key), have.get(key)
        if (w and w[1]) != (h and h[1]):
            diff.append({"package": (w or h)[0], "expected": w and w[1], "installed": h and h[1],
                         "allowed_reason": allowed.get(key)})
    report["freeze_diff"] = [d for d in diff if not d["allowed_reason"]]
    report["freeze_diff_allowed"] = [d for d in diff if d["allowed_reason"]]
    checks["freeze"] = code == 0 and not report["freeze_diff"]

    pip_version = md.version("pip")
    report["pip"] = pip_version
    checks["pip_version"] = pip_version == exp["pip"]
    code, out = run([sys.executable, "-I", "-m", "pip", "check"])
    report["pip_check"] = out
    checks["pip_check"] = code == 0

    source, bindir = pg_bin_dir()
    pgv = version_of([str(bindir / "postgres"), "--version"], r"\(PostgreSQL\)\s+(\S+)") if (bindir / "postgres").exists() else None
    report["postgres"] = {"source": source, "bin_dir": str(bindir), "version": pgv}
    report["vector"] = {"version": vector_version(bindir)}
    checks["postgres_version"] = pgv == exp["postgres"]
    checks["vector_version"] = report["vector"]["version"] == exp["vector"]

    report["libfaketime"] = libfaketime()
    checks["libfaketime"] = report["libfaketime"]["path"] is not None

    tools = {
        "go": (["go", "env", "GOVERSION"], r"go(\S+)"),
        "uv": (["uv", "--version"], r"uv (\S+)"),
        "node": (["node", "--version"], r"v(\S+)"),
        "npm": (["npm", "--version"], r"(\S+)"),
        "rustc": (["rustc", "--version"], r"rustc (\S+)"),
        "cargo": (["cargo", "--version"], r"cargo (\S+)"),
        "java": (["java", "-version"], r'version "([^"]+)"'),
    }
    report["toolchains"] = {}
    for name, (cmd, pat) in tools.items():
        v = version_of(cmd, pat)
        minimum = exp["toolchains_min"].get(name)
        report["toolchains"][name] = {"version": v, "min": minimum,
                                      "ok": v is not None and (minimum is None or at_least(v, minimum))}

    report["checks"] = checks
    report["ok"] = all(checks.values())
    json.dump(report, sys.stdout, indent=2, sort_keys=True)
    sys.stdout.write("\n")
    return 0 if report["ok"] else 1


def main() -> int:
    args = sys.argv[1:]
    if len(args) == 2 and args[0] == "manifest":
        sys.stdout.write("".join(line + "\n" for line in manifest_lines(Path(args[1]))))
        return 0
    if args and args[0] == "doctor":
        expected = Path(args[2]) if len(args) == 3 and args[1] == "--expected" else REF / "doctor.expected.json"
        return doctor(expected)
    sys.stderr.write(__doc__)
    return 2


if __name__ == "__main__":
    sys.exit(main())
