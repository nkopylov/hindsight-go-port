"""Check the upstream-test port plan of phase 4 (plan phase 4, P4.10a/P4.10b; gate G4.3).

Run: python -I tools/port/check_upstream_tsv.py --plan [TSV]   # triage: every function has a plan and a batch
     python -I tools/port/check_upstream_tsv.py [TSV]          # after the port: no row left in `port`

TSV (default docs/port/upstream-tests-phase4.tsv), tab-separated, '#' lines are comments:

    file  test  plan  batch  db  go_target  note

- file: a file under reference/hindsight-api-slim/tests; test: `func` or `Class::func`, one row per
  test function (parametrize cases count once).
- plan: `port` | `ported:<ref>` | `covered-by:<ref>` | `skip:<reason>` | `deferred:<task id>`; <ref> is
  `<package dir>.<TestName>[/<subtest>]` and TestName must be a `func TestName(` in that package;
  `deferred` is a port a later plan task owns (allowed after the port, like `port` it keeps its batch).
- batch: the port batch (1, 2, ...) for `port`/`ported` rows, `-` otherwise; at most 40 rows per batch.
- db: `yes` if the test has an effect in the database, else `no`; batches with database tests come first,
  among the test_consolidation*.py rows and among the others.

Every function of every file in the TSV and in REQUIRED_FILES must have exactly one row. Skip shares:
test_worker.py at most 25%, test_consolidation*.py together at most 15%.
"""

import argparse
import ast
import fnmatch
import pathlib
import re
import sys

ROOT = pathlib.Path(__file__).resolve().parents[2]
REF_TESTS = ROOT / "reference" / "hindsight-api-slim" / "tests"
DEFAULT_TSV = ROOT / "docs" / "port" / "upstream-tests-phase4.tsv"
HEADER = ["file", "test", "plan", "batch", "db", "go_target", "note"]
REQUIRED_FILES = [
    "test_worker.py",
    "test_worker_retry_knobs.py",
    "test_fk_violation_is_retryable.py",
    "test_graph_maintenance_submit_dedup.py",
    "test_graph_maintenance_queue_race.py",
    "test_graph_maintenance_deadlock.py",
    "test_bank_lifecycle_deadlock_retry.py",
    "test_webhook_url_guard.py",
    "test_webhooks.py",
]
SKIP_LIMITS = [("test_worker.py", 0.25), ("test_consolidation*.py", 0.15)]
MAX_BATCH = 40
# The consolidation ports (P4.22b), the webhook ports (P4.15) and the observation-tree ports (P4.24) order their
# database and pure batches apart from the worker ports.
ORDER_FAMILIES = ["test_consolidation*.py", "test_webhooks.py", "test_observation_tree*.py"]
REF_RE = re.compile(r"^(internal|cmd|tools|harness)/[A-Za-z0-9_./-]+\.Test[A-Za-z0-9_]+(/\S+)?$")


def test_functions(path):
    tree = ast.parse(path.read_text(encoding="utf-8"), filename=str(path))
    out = []
    funcs = (ast.FunctionDef, ast.AsyncFunctionDef)
    for node in tree.body:
        if isinstance(node, funcs) and node.name.startswith("test_"):
            out.append(node.name)
        elif isinstance(node, ast.ClassDef) and node.name.startswith("Test"):
            for m in node.body:
                if isinstance(m, funcs) and m.name.startswith("test_"):
                    out.append(f"{node.name}::{m.name}")
    return out


def go_test_exists(ref, cache):
    pkg, _, rest = ref.partition(".Test")
    name = "Test" + rest.split("/", 1)[0]
    d = ROOT / pkg
    if d not in cache:
        cache[d] = "".join(p.read_text(encoding="utf-8") for p in sorted(d.glob("*_test.go"))) if d.is_dir() else ""
    return re.search(r"^func " + re.escape(name) + r"\(", cache[d], re.M) is not None


def load(tsv, errors):
    rows = []
    header_seen = False
    for n, line in enumerate(tsv.read_text(encoding="utf-8").splitlines(), 1):
        if not line.strip() or line.startswith("#"):
            continue
        cols = line.split("\t")
        if not header_seen:
            if cols != HEADER:
                errors.append(f"{tsv}:{n}: header must be {HEADER}, got {cols}")
                return rows
            header_seen = True
            continue
        if len(cols) != len(HEADER):
            errors.append(f"{tsv}:{n}: {len(cols)} columns, want {len(HEADER)}")
            continue
        rows.append((n, dict(zip(HEADER, cols))))
    if not header_seen:
        errors.append(f"{tsv}: no header")
    return rows


def check(tsv, plan_mode):
    errors = []
    rows = load(tsv, errors)
    go_cache = {}
    seen = {}
    batches = {}
    families = {}
    for n, r in rows:
        where = f"{tsv.name}:{n} {r['file']}::{r['test']}"
        key = (r["file"], r["test"])
        if key in seen:
            errors.append(f"{where}: duplicate of line {seen[key]}")
        seen[key] = n
        plan = r["plan"]
        kind, _, arg = plan.partition(":")
        if kind == "port" and not arg:
            if not plan_mode:
                errors.append(f"{where}: still `port`")
        elif kind in ("ported", "covered-by"):
            if not REF_RE.match(arg):
                errors.append(f"{where}: bad Go test reference {arg!r}")
            elif not go_test_exists(arg, go_cache):
                errors.append(f"{where}: Go test {arg} not found")
        elif kind == "deferred":
            if not re.match(r"^P\d+\.\d+[a-z]?$", arg):
                errors.append(f"{where}: deferred needs a plan task id, got {arg!r}")
        elif kind == "skip":
            if len(arg.strip()) < 10:
                errors.append(f"{where}: skip needs a reason")
        else:
            errors.append(f"{where}: unknown plan {plan!r}")
        if r["db"] not in ("yes", "no"):
            errors.append(f"{where}: db must be yes or no")
        if kind in ("port", "ported", "deferred"):
            if not r["batch"].isdigit() or int(r["batch"]) < 1:
                errors.append(f"{where}: batch must be a positive integer")
            else:
                batches.setdefault(int(r["batch"]), []).append(r["db"])
                family = next((f for f in ORDER_FAMILIES if fnmatch.fnmatch(r["file"], f)), "other")
                families.setdefault(family, {}).setdefault(int(r["batch"]), []).append(r["db"])
            if not r["go_target"] or r["go_target"] == "-":
                errors.append(f"{where}: go_target required")
        elif r["batch"] != "-":
            errors.append(f"{where}: batch must be '-' for {kind}")

    for b, dbs in sorted(batches.items()):
        if len(dbs) > MAX_BATCH:
            errors.append(f"batch {b}: {len(dbs)} functions, at most {MAX_BATCH}")
    for family, fam in sorted(families.items()):
        db_batches = [b for b, dbs in fam.items() if "yes" in dbs]
        pure_batches = [b for b, dbs in fam.items() if "no" in dbs]
        if db_batches and pure_batches and max(db_batches) > min(pure_batches):
            errors.append(f"batch order ({family}): database batch {max(db_batches)} after pure batch {min(pure_batches)}")

    files = sorted({f for f, _ in seen} | set(REQUIRED_FILES))
    summary = []
    for f in files:
        path = REF_TESTS / f
        if not path.is_file():
            errors.append(f"{f}: not found under {REF_TESTS}")
            continue
        funcs = test_functions(path)
        if len(set(funcs)) != len(funcs):
            errors.append(f"{f}: duplicate test function names in the reference")
        missing = [t for t in funcs if (f, t) not in seen]
        extra = [t for ff, t in seen if ff == f and t not in funcs]
        for t in missing:
            errors.append(f"{f}::{t}: no row")
        for t in extra:
            errors.append(f"{f}::{t}: row for a function the reference does not have")
        counts = {}
        for n, r in rows:
            if r["file"] == f:
                k = r["plan"].partition(":")[0]
                counts[k] = counts.get(k, 0) + 1
        summary.append((f, len(funcs), counts))

    for pattern, limit in SKIP_LIMITS:
        total = sum(n for f, n, _ in summary if fnmatch.fnmatch(f, pattern))
        skips = sum(c.get("skip", 0) for f, _, c in summary if fnmatch.fnmatch(f, pattern))
        if total and skips / total > limit:
            errors.append(f"{pattern}: skip share {skips}/{total} = {skips / total:.1%} > {limit:.0%}")

    for f, n, c in summary:
        parts = " ".join(f"{k}={c[k]}" for k in ("port", "ported", "covered-by", "skip", "deferred") if c.get(k))
        share = c.get("skip", 0) / n if n else 0
        print(f"{f}: {n} functions; {parts}; skip {share:.1%}")
    for b, dbs in sorted(batches.items()):
        print(f"batch {b}: {len(dbs)} functions, db={dbs.count('yes')}")
    for e in errors:
        print("ERROR " + e, file=sys.stderr)
    print(f"{'FAIL' if errors else 'OK'}: {len(rows)} rows, {len(errors)} errors")
    return 1 if errors else 0


def main():
    ap = argparse.ArgumentParser(description=__doc__.splitlines()[0])
    ap.add_argument("tsv", nargs="?", default=str(DEFAULT_TSV))
    ap.add_argument("--plan", action="store_true", help="triage mode: `port` rows are allowed")
    a = ap.parse_args()
    return check(pathlib.Path(a.tsv), a.plan)


if __name__ == "__main__":
    sys.exit(main())
