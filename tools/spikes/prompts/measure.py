"""Sum evaluated bytes of prompt-text string literals in given file line ranges.

Skips docstrings and strings that are arguments of logger.* / raise calls. f-string literal parts count;
placeholders do not. Usage: python3 -I measure.py <hindsight_api dir>
"""

import ast
import sys
from pathlib import Path

root = Path(sys.argv[1])
RANGES = {
    "retain": [("engine/retain/fact_extraction.py", 177, 571), ("engine/retain/fact_extraction.py", 1060, 2127)],
    "consolidation": [
        ("engine/consolidation/prompts.py", 1, 257),
        ("engine/consolidation/consolidator.py", 173, 224),
        ("engine/consolidation/consolidator.py", 3940, 3955),
        ("engine/consolidation/consolidator.py", 4004, 4060),
    ],
    "reflect": [
        ("engine/reflect/prompts.py", 31, 1214),
        ("engine/reflect/agent.py", 170, 210),
        ("engine/reflect/agent.py", 340, 410),
        ("engine/reflect/agent.py", 486, 495),
        ("engine/reflect/agent.py", 860, 990),
        ("engine/reflect/agent.py", 1955, 1965),
        ("engine/reflect/agent.py", 2255, 2340),
        ("engine/reflect/agent.py", 2378, 2386),
        ("engine/reflect/tools_schema.py", 1, 420),
        ("engine/search/think_utils.py", 15, 50),
        ("engine/providers/tools_via_schema.py", 136, 228),
    ],
    "mental_model_delta": [
        ("engine/reflect/prompts.py", 1217, 1830),
        ("engine/reflect/delta_ops.py", 418, 500),
    ],
    "dead(DELTA_SYSTEM_PROMPT)": [("engine/reflect/prompts.py", 1830, 1851)],
}


def docstring_ids(tree):
    ids = set()
    for node in ast.walk(tree):
        if isinstance(node, (ast.FunctionDef, ast.AsyncFunctionDef, ast.ClassDef, ast.Module)):
            body = getattr(node, "body", [])
            if body and isinstance(body[0], ast.Expr) and isinstance(body[0].value, ast.Constant):
                ids.add(id(body[0].value))
    return ids


def excluded_ids(tree):
    ids = set()
    for node in ast.walk(tree):
        if isinstance(node, ast.Call):
            f = node.func
            name = ast.unparse(f)
            if name.startswith(("logger.", "logging.", "log(")) or name in ("log",) or name.endswith("Error"):
                for sub in ast.walk(node):
                    ids.add(id(sub))
        if isinstance(node, ast.Raise):
            for sub in ast.walk(node):
                ids.add(id(sub))
    return ids


totals = {}
for area, ranges in RANGES.items():
    total = 0
    for rel, lo, hi in ranges:
        tree = ast.parse((root / rel).read_text())
        skip = docstring_ids(tree) | excluded_ids(tree)
        for node in ast.walk(tree):
            if isinstance(node, ast.Constant) and isinstance(node.value, str) and id(node) not in skip:
                if lo <= node.lineno <= hi and len(node.value) >= 20:
                    total += len(node.value.encode())
    totals[area] = total
    print(f"{area}\t{total}")
print("TOTAL", sum(v for k, v in totals.items() if not k.startswith("dead")))
