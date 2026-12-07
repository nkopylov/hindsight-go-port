"""Call-graph walk from the phase-1 route handlers (plan P1.1).

Run through `go run ./tools/funcscan`; usage: scan.py <hindsight_api dir> <roots.tsv>.
Prints `location \t symbol \t first route` for every function reached, sorted by file then line.

Scope: api/http.py, engine/memory_engine.py, engine/memories/postgres.py (the PostgresMemories
bridge from `get_memories()` to the pg modules) and engine/memories/pg/*.py. Edges are name
references, resolved statically:
  - a bare name: nested defs of the enclosing functions, then module defs, then imports;
    a name bound to `f(...)` of an in-scope function resolves to f;
  - self.x / cls.x: the enclosing class's method;
  - <engine>.x (app.state.memory, memory, engine, ...): MemoryEngine.x;
  - get_memories().x, or a name bound to it: PostgresMemories.x;
  - <module alias>.x and <class>.x.
A reached function also reaches its own nested defs. A `STOP \t file \t symbol` line in the
roots file lists that function but does not walk into it.
"""

import ast
import sys
from collections import deque
from pathlib import Path

PKG = "hindsight_api"
ENGINE_CLASS = ("engine/memory_engine.py", "MemoryEngine")
STORE_CLASS = ("engine/memories/postgres.py", "PostgresMemories")
GET_MEMORIES = f"{PKG}.engine.memories.get_memories"
ENGINE_RECEIVERS = {
    "app.state.memory",
    "memory",
    "engine",
    "memory_engine",
    "self.memory",
    "self._memory",
    "self.engine",
    "self._engine",
}
DEFS = (ast.FunctionDef, ast.AsyncFunctionDef)


class Func:
    def __init__(self, mod, node, qual, parent, cls):
        self.mod, self.node, self.qual, self.parent, self.cls = mod, node, qual, parent, cls
        self.nested = {}
        self.imports = {}
        self.bindings = {}


class Module:
    def __init__(self, rel, tree):
        self.rel = rel
        self.dotted = PKG + "." + rel[: -len(".py")].replace("/", ".")
        if self.dotted.endswith(".__init__"):
            self.dotted = self.dotted[: -len(".__init__")]
        self.tree = tree
        self.defs = {}
        self.classes = {}
        self.imports = {}
        self.funcs = []


def import_targets(mod, node):
    if isinstance(node, ast.Import):
        for a in node.names:
            yield (a.asname or a.name.split(".")[0]), (a.name if a.asname else a.name.split(".")[0])
        return
    base = mod.dotted.split(".")
    if not mod.rel.endswith("__init__.py"):
        base = base[:-1]
    if node.level:
        base = base[: len(base) - (node.level - 1)]
    else:
        base = []
    if node.module:
        base = base + node.module.split(".")
    for a in node.names:
        yield (a.asname or a.name), ".".join(base + [a.name])


def index(mod):
    def visit(node, parent, cls, prefix):
        for child in ast.iter_child_nodes(node):
            if isinstance(child, DEFS):
                f = Func(mod, child, prefix + child.name, parent, cls)
                mod.funcs.append(f)
                if parent is not None:
                    parent.nested.setdefault(child.name, f)
                elif cls is not None:
                    mod.classes[cls].setdefault(child.name, f)
                else:
                    mod.defs.setdefault(child.name, f)
                visit(child, f, None, f.qual + ".")
            elif isinstance(child, ast.ClassDef):
                if parent is None and cls is None:
                    mod.classes.setdefault(child.name, {})
                    visit(child, None, child.name, child.name + ".")
            elif isinstance(child, (ast.Import, ast.ImportFrom)):
                target = parent.imports if parent is not None else mod.imports
                for name, full in import_targets(mod, child):
                    target.setdefault(name, full)
            else:
                visit(child, parent, cls, prefix)

    visit(mod.tree, None, None, "")


def own_nodes(fn):
    """Nodes evaluated by fn itself: signature, decorators and body, minus nested def bodies."""
    n = fn.node
    stack = list(n.decorator_list) + list(n.args.defaults) + [d for d in n.args.kw_defaults if d]
    stack += list(reversed(n.body))
    out = []
    while stack:
        node = stack.pop()
        out.append(node)
        if isinstance(node, DEFS):
            kids = list(node.decorator_list) + list(node.args.defaults)
            kids += [d for d in node.args.kw_defaults if d]
        elif isinstance(node, ast.ClassDef):
            kids = list(node.decorator_list) + list(node.bases)
        else:
            kids = list(ast.iter_child_nodes(node))
        stack.extend(reversed(kids))
    return out


class Graph:
    def __init__(self, root, rels):
        self.mods = {}
        for rel in rels:
            tree = ast.parse((root / rel).read_text(encoding="utf-8"), filename=rel)
            m = Module(rel, tree)
            index(m)
            self.mods[rel] = m
        self.by_dotted = {m.dotted: m for m in self.mods.values()}
        for m in self.mods.values():
            for fn in m.funcs:
                for node in own_nodes(fn):
                    if isinstance(node, ast.Assign) and isinstance(node.value, ast.Call):
                        for t in node.targets:
                            if isinstance(t, ast.Name):
                                fn.bindings.setdefault(t.id, node.value.func)

    def method(self, key, name):
        rel, cls = key
        return self.mods[rel].classes.get(cls, {}).get(name)

    def lookup_import(self, fn, name):
        f = fn
        while f is not None:
            if name in f.imports:
                return f.imports[name]
            f = f.parent
        return fn.mod.imports.get(name)

    def resolve_dotted(self, full):
        if full in self.by_dotted:
            return ("module", self.by_dotted[full])
        mod, _, name = full.rpartition(".")
        m = self.by_dotted.get(mod)
        if m is not None:
            if name in m.defs:
                return ("func", m.defs[name])
            if name in m.classes:
                return ("class", (m.rel, name))
        if full == GET_MEMORIES:
            return ("store", None)
        return None

    def resolve_name(self, fn, name, seen=()):
        f = fn
        while f is not None:
            if name in f.nested:
                return ("func", f.nested[name])
            if name in f.bindings and (f, name) not in seen:
                r = self.resolve_expr(f, f.bindings[name], seen + ((f, name),))
                if r is not None and r[0] == "func":
                    return r
                if r is not None and r[0] == "store":
                    return ("store_obj", None)
            f = f.parent
        if name in fn.mod.defs:
            return ("func", fn.mod.defs[name])
        if name in fn.mod.classes:
            return ("class", (fn.mod.rel, name))
        full = self.lookup_import(fn, name)
        return self.resolve_dotted(full) if full else None

    def resolve_expr(self, fn, expr, seen=()):
        if isinstance(expr, ast.Name):
            return self.resolve_name(fn, expr.id, seen)
        if isinstance(expr, ast.Call):
            r = self.resolve_expr(fn, expr.func, seen)
            if r is not None and r[0] == "store":
                return ("store_obj", None)
            return r
        if not isinstance(expr, ast.Attribute):
            return None
        recv, attr = expr.value, expr.attr
        if ast.unparse(recv) in ENGINE_RECEIVERS:
            m = self.method(ENGINE_CLASS, attr)
            if m is not None:
                return ("func", m)
        if isinstance(recv, ast.Name) and recv.id in ("self", "cls"):
            cls = self.enclosing_class(fn)
            if cls is not None:
                m = self.method((fn.mod.rel, cls), attr)
                return ("func", m) if m is not None else None
        base = self.resolve_expr(fn, recv, seen)
        if base is None:
            return None
        kind, val = base
        if kind == "store_obj":
            m = self.method(STORE_CLASS, attr)
        elif kind == "module":
            if attr in val.defs:
                m = val.defs[attr]
            else:
                return self.resolve_dotted(val.dotted + "." + attr)
        elif kind == "class":
            m = self.method(val, attr)
        else:
            return None
        return ("func", m) if m is not None else None

    @staticmethod
    def enclosing_class(fn):
        while fn.parent is not None:
            fn = fn.parent
        return fn.cls

    def edges(self, fn):
        out = []
        for node in own_nodes(fn):
            if isinstance(node, (ast.Name, ast.Attribute)) and isinstance(node.ctx, ast.Load):
                r = self.resolve_expr(fn, node)
                if r is not None and r[0] == "func":
                    out.append(r[1])
        out.extend(fn.nested.values())
        return out

    def roots(self, http_rel, routes):
        found = {}
        for fn in self.mods[http_rel].funcs:
            for d in fn.node.decorator_list:
                if (
                    isinstance(d, ast.Call)
                    and isinstance(d.func, ast.Attribute)
                    and ast.unparse(d.func.value) == "app"
                    and d.args
                    and isinstance(d.args[0], ast.Constant)
                ):
                    found[(d.func.attr.upper(), d.args[0].value)] = fn
        missing = [r for r in routes if r not in found]
        if missing:
            sys.exit("funcscan: no handler for " + ", ".join(" ".join(r) for r in missing))
        return [(r, found[r]) for r in routes]


def read_roots(path):
    routes, stops = [], set()
    for line in Path(path).read_text(encoding="utf-8").splitlines():
        if not line or line.startswith("#"):
            continue
        a, b, *rest = line.split("\t")
        if a == "STOP":
            stops.add((b, rest[0]))
        else:
            routes.append((a, b))
    return routes, stops


def main():
    root, roots_path = Path(sys.argv[1]), sys.argv[2]
    rels = ["api/http.py", "engine/memory_engine.py", "engine/memories/postgres.py"]
    rels += sorted("engine/memories/pg/" + p.name for p in (root / "engine/memories/pg").glob("*.py"))
    g = Graph(root, rels)
    routes, stops = read_roots(roots_path)
    known = {(f.mod.rel, f.qual) for m in g.mods.values() for f in m.funcs}
    unknown = sorted(stops - known)
    if unknown:
        sys.exit("funcscan: unknown STOP " + ", ".join(":".join(s) for s in unknown))
    first = {}
    queue = deque()
    for route, fn in g.roots("api/http.py", routes):
        if fn not in first:
            first[fn] = " ".join(route)
            queue.append(fn)
    while queue:
        fn = queue.popleft()
        if (fn.mod.rel, fn.qual) in stops:
            continue
        for callee in g.edges(fn):
            if callee not in first:
                first[callee] = first[fn]
                queue.append(callee)
    order = {rel: i for i, rel in enumerate(rels)}
    rows = sorted(first, key=lambda f: (order[f.mod.rel], f.node.lineno, f.qual))
    out = sys.stdout
    out.write("# generated by `go run ./tools/funcscan`; do not edit. location\tsymbol\tfirst route\n")
    for f in rows:
        out.write(f"{f.mod.rel}:{f.node.lineno}\t{f.qual}\t{first[f]}\n")


if __name__ == "__main__":
    main()
