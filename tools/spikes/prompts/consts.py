import ast, sys, pathlib
root = pathlib.Path(sys.argv[1])
minlen = int(sys.argv[2]) if len(sys.argv) > 2 else 300
rows = []
for f in sorted(root.rglob("*.py")):
    if "/tests/" in str(f):
        continue
    try:
        tree = ast.parse(f.read_text())
    except Exception:
        continue
    for node in ast.walk(tree):
        if isinstance(node, (ast.Assign, ast.AnnAssign)):
            tgt = node.targets[0] if isinstance(node, ast.Assign) else node.target
            name = getattr(tgt, "id", getattr(tgt, "attr", "?"))
            v = node.value
            if v is None:
                continue
            kind = None
            size = 0
            try:
                s = ast.literal_eval(v)
                if isinstance(s, str):
                    kind = "lit"
                    size = len(s.encode())
            except Exception:
                if isinstance(v, ast.JoinedStr):
                    kind = "fstr"
                    size = len(ast.unparse(v).encode())
                elif isinstance(v, ast.Call) and isinstance(v.func, ast.Attribute) and v.func.attr == "format":
                    kind = ".format"
                    size = len(ast.unparse(v).encode())
                elif isinstance(v, ast.BinOp):
                    kind = "binop"
                    size = len(ast.unparse(v).encode())
            if kind and size >= minlen:
                rows.append((str(f.relative_to(root)), node.lineno, name, kind, size))
for r in rows:
    print("%s:%d\t%s\t%s\t%d" % r)
print("TOTAL", sum(r[4] for r in rows), len(rows))
