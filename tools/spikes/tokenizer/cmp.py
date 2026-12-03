import json
import sys

py = [json.loads(l) for l in open(sys.argv[1])]
go = [json.loads(l) for l in open(sys.argv[2])]
print("rows", len(py), len(go))
n = {"o200k": 0, "cl100k": 0, "trunc": 0}
shown = 0
for a, b in zip(py, go):
    for i, k in enumerate(["o200k", "cl100k", "trunc"]):
        if a[i] != b[i]:
            n[k] += 1
            if shown < 6:
                shown += 1
                print(k, "PY", repr(a[i])[:120], "GO", repr(b[i])[:120])
print("diffs", n)
