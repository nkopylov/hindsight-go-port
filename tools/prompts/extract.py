"""Extract the prompt texts of hindsight-api-slim 1.3.0 as evaluated values.

Run with the reference interpreter from the repository root:

    .venv-ref/bin/python -I tools/prompts/extract.py            # (re)write prompts/**
    .venv-ref/bin/python -I tools/prompts/extract.py --check    # verify, write nothing
    .venv-ref/bin/python -I tools/prompts/extract.py --survey   # print uncovered literals as ignore stubs

Inputs: prompts/manifest.yaml (hand-written). Outputs: prompts/<id>.txt (raw UTF-8, no newline added),
prompts/reflect/tools/<variant>.json, prompts/mcp/tool-descriptions/<mode>.json, prompts/manifest.lock.json.
"""

from __future__ import annotations

import argparse
import ast
import copy
import hashlib
import importlib
import itertools
import json
import os
import string
import sys
from pathlib import Path

REPO = Path(__file__).resolve().parents[2]
PROMPTS = REPO / "prompts"
MANIFEST = PROMPTS / "manifest.yaml"
LOCK = PROMPTS / "manifest.lock.json"
KINDS = ("literal", "pyformat-template", "fragment")


def _prepare_env() -> None:
    # Module constants do not read config, but import-time config and the MCP server do: pin both.
    for key in list(os.environ):
        if key.startswith("HINDSIGHT_"):
            del os.environ[key]
    os.environ["HINDSIGHT_API_EMBEDDINGS_PROVIDER"] = "openai"
    os.environ["HINDSIGHT_API_RERANKER_PROVIDER"] = "flashrank"
    os.environ["TZ"] = "UTC"


def sha256(data: bytes) -> str:
    return hashlib.sha256(data).hexdigest()


class Fail(Exception):
    pass


# ---------------------------------------------------------------- AST model of a module


class ModuleAST:
    """String nodes of one module: plain str constants and f-strings, with their scope."""

    def __init__(self, path: Path, rel: str):
        self.rel = rel
        self.tree = ast.parse(path.read_text(encoding="utf-8"))
        self.defs: dict[str, ast.AST] = {}
        self.assigns: dict[str, ast.stmt] = {}
        self.nodes: list[tuple[ast.AST, str]] = []  # (node, scope)
        docstrings = set()
        for node in ast.walk(self.tree):
            if isinstance(node, (ast.Module, ast.ClassDef, ast.FunctionDef, ast.AsyncFunctionDef)):
                body = node.body
                if body and isinstance(body[0], ast.Expr) and isinstance(body[0].value, ast.Constant):
                    if isinstance(body[0].value.value, str):
                        docstrings.add(id(body[0].value))
        self._docstrings = docstrings
        for stmt in self.tree.body:
            if isinstance(stmt, (ast.Assign, ast.AnnAssign)):
                target = stmt.targets[0] if isinstance(stmt, ast.Assign) else stmt.target
                if isinstance(target, ast.Name):
                    self.assigns[target.id] = stmt
                    self._collect(stmt.value, f"<module>.{target.id}")
            elif isinstance(stmt, (ast.FunctionDef, ast.AsyncFunctionDef, ast.ClassDef)):
                self._visit_def(stmt, "")
            else:
                self._collect(stmt, "<module>")

    def _visit_def(self, node, prefix: str) -> None:
        qual = prefix + node.name
        self.defs[qual] = node
        for child in ast.iter_child_nodes(node):
            self._walk(child, qual)

    def _walk(self, node, scope: str) -> None:
        if isinstance(node, (ast.FunctionDef, ast.AsyncFunctionDef, ast.ClassDef)):
            self._visit_def(node, scope + ".")
            return
        if self._is_string(node):
            self.nodes.append((node, scope))
            return
        for child in ast.iter_child_nodes(node):
            self._walk(child, scope)

    def _collect(self, node, scope: str) -> None:
        if node is None:
            return
        self._walk(node, scope)

    def _is_string(self, node) -> bool:
        if isinstance(node, ast.JoinedStr):
            return True
        return isinstance(node, ast.Constant) and isinstance(node.value, str) and id(node) not in self._docstrings


def literal_bytes(node) -> int:
    if isinstance(node, ast.Constant):
        return len(node.value.encode())
    return sum(len(v.value.encode()) for v in node.values if isinstance(v, ast.Constant))


def _escape_braces(text: str) -> str:
    return text.replace("{", "{{").replace("}", "}}")


def fstring_template(node: ast.JoinedStr, slot_names: list[str] | None) -> tuple[str, list[str]]:
    """An f-string as the equivalent str.format template: literal braces doubled, each field a named slot."""
    out: list[str] = []
    slots: list[str] = []
    fields = [v for v in node.values if isinstance(v, ast.FormattedValue)]
    if slot_names is not None and len(slot_names) != len(fields):
        raise Fail(f"f-string has {len(fields)} fields {[ast.unparse(f.value) for f in fields]}, manifest names {len(slot_names)}")
    i = 0
    for v in node.values:
        if isinstance(v, ast.Constant):
            out.append(_escape_braces(v.value))
            continue
        expr = v.value
        if slot_names is not None:
            name = slot_names[i]
        elif isinstance(expr, (ast.Name, ast.Attribute)):
            name = ast.unparse(expr)
        else:
            raise Fail(f"f-string field {ast.unparse(expr)!r} needs a slot name; fields: {[ast.unparse(f.value) for f in fields]}")
        i += 1
        field = name
        if v.conversion != -1:
            field += "!" + chr(v.conversion)
        if v.format_spec is not None:
            spec = v.format_spec
            if not all(isinstance(p, ast.Constant) for p in spec.values):
                raise Fail(f"nested field in format spec of {ast.unparse(expr)!r}")
            field += ":" + "".join(p.value for p in spec.values)
        out.append("{" + field + "}")
        if name not in slots:
            slots.append(name)
    return "".join(out), slots


def literal_text(node) -> str:
    if isinstance(node, ast.Constant):
        return node.value
    return "".join(v.value for v in node.values if isinstance(v, ast.Constant))


def node_text(node) -> str:
    """Text a string node stands for: its value, or for an f-string the template with positional slots."""
    if isinstance(node, ast.Constant):
        return node.value
    return fstring_template(node, [f"_{i}" for i in range(sum(isinstance(v, ast.FormattedValue) for v in node.values))])[0]


def format_slots(template: str) -> list[str]:
    seen: list[str] = []
    for _, field, _, _ in string.Formatter().parse(template):
        if field is not None and field not in seen:
            seen.append(field)
    return seen


# ---------------------------------------------------------------- manifest entries


def _load_yaml(path: Path):
    import yaml

    with path.open(encoding="utf-8") as fh:
        return yaml.safe_load(fh)


def resolve_python(dotted: str):
    """Split a dotted path into (module, attribute path); import the longest importable prefix."""
    parts = dotted.split(".")
    for cut in range(len(parts), 0, -1):
        name = ".".join(parts[:cut])
        try:
            return importlib.import_module(name), parts[cut:]
        except ModuleNotFoundError as exc:
            if not exc.name or not (name == exc.name or name.startswith(exc.name + ".")):
                raise
    raise Fail(f"cannot import any prefix of {dotted}")


class Extractor:
    def __init__(self, manifest: dict):
        self.m = manifest
        import hindsight_api

        self.pkg_root = Path(hindsight_api.__file__).resolve().parent
        self.pkg_version = getattr(hindsight_api, "__version__", None)
        self._asts: dict[str, ModuleAST] = {}
        self.covered: set[int] = set()
        self.covered_assigns: set[tuple[str, str]] = set()
        self.outputs: dict[str, bytes] = {}
        self.lock: dict[str, dict] = {}
        self.errors: list[str] = []

    def module_ast(self, rel: str) -> ModuleAST:
        if rel not in self._asts:
            self._asts[rel] = ModuleAST(self.pkg_root / rel, rel)
        return self._asts[rel]

    def rel_of(self, mod) -> str:
        return Path(mod.__file__).resolve().relative_to(self.pkg_root).as_posix()

    def entry_value(self, e: dict) -> tuple[str, list[str], str, str]:
        """(value, slots, source, form) for one manifest entry."""
        mod, attrs = resolve_python(e["python"])
        rel = self.rel_of(mod)
        mast = self.module_ast(rel)
        if "contains" in e:
            qual = ".".join(attrs)
            if qual not in mast.defs:
                raise Fail(f"{e['id']}: no def {qual} in {rel}")
            matches = [
                n
                for n, scope in mast.nodes
                if (scope == qual or scope.startswith(qual + ".")) and e["contains"] in literal_text(n)
            ]
            if len(matches) != 1:
                raise Fail(f"{e['id']}: `contains` matches {len(matches)} string nodes in {rel}:{qual}")
            node = matches[0]
            self.covered.add(id(node))
            source = f"{rel}:{node.lineno}-{node.end_lineno}"
            if isinstance(node, ast.Constant):
                return node.value, format_slots(node.value) if e["kind"] == "pyformat-template" else [], source, "constant"
            try:
                template, slots = fstring_template(node, e.get("slots"))
            except Fail as exc:
                raise Fail(f"{e['id']}: {exc}") from None
            return template, slots, source, "fstring"
        if len(attrs) != 1 or attrs[0] not in mast.assigns:
            raise Fail(f"{e['id']}: {e['python']} is not a module-level assignment in {rel}")
        stmt = mast.assigns[attrs[0]]
        self.covered_assigns.add((rel, attrs[0]))
        for n, scope in mast.nodes:
            if scope == f"<module>.{attrs[0]}":
                self.covered.add(id(n))
        value = getattr(mod, attrs[0])
        if not isinstance(value, str):
            raise Fail(f"{e['id']}: value is {type(value).__name__}, not str")
        slots = format_slots(value) if e["kind"] == "pyformat-template" else []
        return value, slots, f"{rel}:{stmt.lineno}-{stmt.end_lineno}", "value"

    def run_entries(self) -> None:
        ids = set()
        for e in self.m["entries"]:
            eid = e["id"]
            try:
                if eid in ids:
                    raise Fail(f"duplicate id {eid}")
                ids.add(eid)
                if e.get("kind") not in KINDS:
                    raise Fail(f"{eid}: kind must be one of {KINDS}")
                value, slots, source, form = self.entry_value(e)
                if form == "fstring":
                    if e["kind"] == "literal":
                        raise Fail(f"{eid}: an f-string is a fragment, not a literal")
                    if format_slots(value) != slots:
                        raise Fail(f"{eid}: template does not round-trip through str.format parsing")
                elif e["kind"] == "pyformat-template":
                    # Python fills it with str.format: it must parse, and the declared slots must match.
                    if slots != list(e.get("slots") or []):
                        raise Fail(f"{eid}: slots {slots} != manifest {e.get('slots')}")
                elif e.get("slots"):
                    raise Fail(f"{eid}: kind {e['kind']} takes no slots")
                if e.get("source") != source:
                    raise Fail(f"{eid}: source is {source}, manifest says {e.get('source')}")
                path = f"prompts/{eid}.txt"
                data = value.encode("utf-8")
                self.outputs[path] = data
                self.lock[path] = {
                    "id": eid,
                    "kind": e["kind"],
                    "form": form,
                    "source": source,
                    "bytes": len(data),
                    "sha256": sha256(data),
                    "slots": slots,
                }
            except Fail as exc:
                self.errors.append(str(exc))

    # ------------------------------------------------------------ generated dumps

    def run_dumps(self) -> None:
        self._reflect_tools(self.m["dumps"]["reflect_tools"])
        self._mcp_descriptions(self.m["dumps"]["mcp_descriptions"])

    def _put_json(self, path: str, obj, kind: str, source: str) -> None:
        data = json.dumps(obj, ensure_ascii=False, indent=1).encode("utf-8")
        self.outputs[path] = data
        self.lock[path] = {"id": path[len("prompts/") : -len(".json")], "kind": kind, "source": source,
                           "bytes": len(data), "sha256": sha256(data)}

    def _reflect_tools(self, spec: dict) -> None:
        from hindsight_api.engine.reflect.tools_schema import get_reflect_tools

        flags = spec["flags"]  # ordered: argument name -> [off value, on value] and file-name key
        for combo in itertools.product((0, 1), repeat=len(flags)):
            kwargs = {}
            name = []
            for bit, f in zip(combo, flags):
                kwargs[f["arg"]] = copy.deepcopy(f["values"][bit])
                name.append(f"{f['key']}{bit}")
            tools = get_reflect_tools(**kwargs)
            self._put_json(f"prompts/reflect/tools/{'-'.join(name)}.json", tools, "reflect-tools",
                           "engine/reflect/tools_schema.py:get_reflect_tools")

    def _mcp_descriptions(self, spec: dict) -> None:
        import asyncio
        from unittest.mock import MagicMock

        from hindsight_api.api.mcp import create_mcp_server

        async def listing(multi: bool):
            server = create_mcp_server(MagicMock(), multi_bank=multi)
            return [{"name": t.name, "description": t.description} for t in await server.list_tools()]

        for mode in spec["modes"]:
            tools = asyncio.run(listing(mode == "multi"))
            self._put_json(f"prompts/mcp/tool-descriptions/{mode}.json", tools, "mcp-descriptions",
                           f"api/mcp.py:create_mcp_server(multi_bank={mode == 'multi'})")

    # ------------------------------------------------------------ completeness

    def uncovered(self) -> list[dict]:
        """String nodes and module-level str values >= min_bytes in the checked modules, neither extracted nor ignored."""
        minb = self.m["min_bytes"]
        ignore: dict[tuple[str, str], set[str]] = {}
        for ig in self.m.get("ignore") or []:
            key = (ig["module"], ig["scope"])
            if not ig.get("reason"):
                self.errors.append(f"ignore {key} has no reason")
            if key in ignore:
                self.errors.append(f"ignore {key} listed twice")
            ignore[key] = set(ig.get("sha256") or [])
        used: set[tuple[str, str, str]] = set()
        out: dict[tuple[str, str, str], dict] = {}

        def visit(rel: str, scope: str, line: int, text: str, size: int) -> None:
            h = sha256(text.encode())[:12]
            if h in ignore.get((rel, scope), ()):
                used.add((rel, scope, h))
            else:
                out.setdefault((rel, scope, h), {"module": rel, "scope": scope, "line": line, "sha256": h,
                                                 "bytes": size, "head": text[:70]})

        for rel in self.m["check_modules"]:
            mast = self.module_ast(rel)
            for node, scope in mast.nodes:
                if literal_bytes(node) >= minb and id(node) not in self.covered:
                    visit(rel, scope, node.lineno, node_text(node), literal_bytes(node))
            mod = importlib.import_module("hindsight_api." + rel[:-3].replace("/", "."))
            for name, stmt in mast.assigns.items():
                value = getattr(mod, name, None)
                if isinstance(value, str) and len(value.encode()) >= minb and (rel, name) not in self.covered_assigns:
                    # A value built by a call at import may hold the clock (FINAL_SYSTEM_PROMPT): pin its source.
                    calls = any(isinstance(n, ast.Call) for n in ast.walk(stmt.value))
                    text = ast.unparse(stmt.value) if calls else value
                    visit(rel, f"<module>.{name}", stmt.lineno, text, len(value.encode()))
        for (rel, scope), hashes in ignore.items():
            for h in sorted(hashes):
                if (rel, scope, h) not in used:
                    self.errors.append(f"stale ignore {rel}:{scope} sha256 {h} matches nothing")
        return list(out.values())

    def anchors(self) -> None:
        corpus = [v for k, v in self.outputs.items()]
        for step, phrase in self.m["anchors"].items():
            if not any(phrase.encode() in data for data in corpus):
                self.errors.append(f"anchor {step!r} ({phrase!r}) is in no extracted file")


def build_lock(ex: Extractor, manifest_bytes: bytes) -> bytes:
    lock = {
        "package": ex.m["package"],
        "hindsight_api_version": ex.pkg_version,
        "manifest_sha256": sha256(manifest_bytes),
        "files": {k: ex.lock[k] for k in sorted(ex.lock)},
    }
    return (json.dumps(lock, ensure_ascii=False, indent=1, sort_keys=True) + "\n").encode("utf-8")


def on_disk() -> set[str]:
    keep = {MANIFEST, LOCK}
    return {
        p.relative_to(REPO).as_posix()
        for p in PROMPTS.rglob("*")
        if p.is_file() and p not in keep and p.suffix != ".go"
    }


def main() -> int:
    ap = argparse.ArgumentParser(description=__doc__, formatter_class=argparse.RawDescriptionHelpFormatter)
    ap.add_argument("--check", action="store_true", help="verify prompts/** and the lock; write nothing")
    ap.add_argument("--survey", action="store_true", help="print uncovered literals as ignore stubs and exit")
    ap.add_argument("--steps", type=Path, help="system-tests steps.py: its STEP_ANCHORS must equal the manifest's")
    args = ap.parse_args()

    _prepare_env()
    manifest_bytes = MANIFEST.read_bytes()
    manifest = _load_yaml(MANIFEST)
    ex = Extractor(manifest)
    if ex.pkg_version != manifest["package"]["version"]:
        print(f"hindsight_api {ex.pkg_version} != manifest {manifest['package']['version']}", file=sys.stderr)
        return 1
    ex.run_entries()
    ex.run_dumps()
    missing = ex.uncovered()
    if args.survey:
        for u in missing:
            print(f"- {{module: {u['module']}, scope: '{u['scope']}', sha256: [{u['sha256']}], reason: TODO}}"
                  f"  # line {u['line']}, {u['bytes']} B: {u['head']!r}")
        for err in ex.errors:
            print("error:", err, file=sys.stderr)
        return 0
    for u in missing:
        ex.errors.append(f"uncovered literal {u['module']}:{u['line']} scope {u['scope']} "
                         f"sha256 {u['sha256']} ({u['bytes']} B): {u['head']!r}")
    ex.anchors()
    if args.steps:
        tree = ast.parse(args.steps.read_text(encoding="utf-8"))
        found = None
        for stmt in tree.body:
            if isinstance(stmt, ast.AnnAssign) and getattr(stmt.target, "id", "") == "STEP_ANCHORS":
                found = ast.literal_eval(stmt.value)
        if found != manifest["anchors"]:
            ex.errors.append(f"anchors in {args.steps} differ from the manifest: {found}")
    lock_bytes = build_lock(ex, manifest_bytes)

    if args.check:
        expected = set(ex.outputs)
        present = on_disk()
        for path in sorted(present - expected):
            ex.errors.append(f"stray file {path}")
        for path in sorted(expected):
            f = REPO / path
            if not f.is_file():
                ex.errors.append(f"missing {path}")
            elif f.read_bytes() != ex.outputs[path]:
                ex.errors.append(f"differs from the reference: {path}")
        if not LOCK.is_file() or LOCK.read_bytes() != lock_bytes:
            ex.errors.append(f"stale {LOCK.relative_to(REPO)}")
    elif not ex.errors:
        for path in sorted(on_disk() - set(ex.outputs)):
            (REPO / path).unlink()
        for path, data in ex.outputs.items():
            f = REPO / path
            f.parent.mkdir(parents=True, exist_ok=True)
            if not f.is_file() or f.read_bytes() != data:
                f.write_bytes(data)
        if not LOCK.is_file() or LOCK.read_bytes() != lock_bytes:
            LOCK.write_bytes(lock_bytes)

    for err in ex.errors:
        print("error:", err, file=sys.stderr)
    n_txt = sum(1 for p in ex.outputs if p.endswith(".txt"))
    n_json = len(ex.outputs) - n_txt
    status = "FAIL" if ex.errors else "ok"
    print(f"{status}: {n_txt} prompt files, {n_json} generated JSON, {len(missing)} uncovered literals, "
          f"{len(manifest['anchors'])} anchors, {len(ex.errors)} errors")
    return 1 if ex.errors else 0


if __name__ == "__main__":
    sys.exit(main())
