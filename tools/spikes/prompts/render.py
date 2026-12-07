"""Prototype: render prompts from the reference tree without importing the package __init__ chain.

Run: python3 -I render.py <path to hindsight_api>
"""

import importlib
import sys
import types
from datetime import timezone
from pathlib import Path

root = Path(sys.argv[1]).resolve()


def stub_pkg(name: str, path: Path) -> None:
    m = types.ModuleType(name)
    m.__path__ = [str(path)]
    sys.modules[name] = m


stub_pkg("hindsight_api", root)
stub_pkg("hindsight_api.engine", root / "engine")
stub_pkg("hindsight_api.engine.consolidation", root / "engine" / "consolidation")
stub_pkg("hindsight_api.engine.reflect", root / "engine" / "reflect")
stub_pkg("hindsight_api.engine.search", root / "engine" / "search")

cp = importlib.import_module("hindsight_api.engine.consolidation.prompts")
out = {}
out["C.SYS(lang=None)"] = cp.build_consolidation_system_prompt(None)
out["C.SYS(lang=German)"] = cp.build_consolidation_system_prompt("German")
out["C.USER(min)"] = cp.build_consolidation_input("[F1] x", "[]", None, None, None)

# reflect prompts need response_models/think_utils/tokenization; stub the heavy ones.
rm = types.ModuleType("hindsight_api.engine.response_models")


class DispositionTraits:
    def __init__(self, skepticism=3, literalism=3, empathy=3):
        self.skepticism, self.literalism, self.empathy = skepticism, literalism, empathy


rm.DispositionTraits = DispositionTraits
rm.MemoryFact = object
sys.modules["hindsight_api.engine.response_models"] = rm
cfg = types.ModuleType("hindsight_api.config")
cfg.get_config = lambda: None
pu_stub = None
sys.modules["hindsight_api.config"] = cfg
tok = types.ModuleType("hindsight_api.engine.reflect.tokenization")
tok.count_prompt_tokens = lambda s: len(s) // 4
sys.modules["hindsight_api.engine.reflect.tokenization"] = tok
rp = importlib.import_module("hindsight_api.engine.reflect.prompts")
rp.datetime = type("FrozenDT", (), {"now": staticmethod(lambda tz=None: __import__("datetime").datetime(2026, 1, 2, 3, 4, tzinfo=timezone.utc).astimezone(tz))})
prof = {"name": "family", "mission": "", "disposition": {"skepticism": 3, "literalism": 3, "empathy": 3}}
out["F.TOOLS(full,mid)"] = rp.build_system_prompt_for_tools(prof, None, None, True, True, "mid")
out["F.TOOLS(obs-only,no budget)"] = rp.build_system_prompt_for_tools(prof, None, None, False, True, None)
out["F.FINAL_SYS"] = rp.build_final_system_prompt(None, None, None)
out["F.FINAL_SYS(mission braces)"] = rp.build_final_system_prompt("Use {x} and {{y}}", None, None)
out["F.DONE_REQ"] = rp.build_done_request_prompt("Q?", None, None)
out["F.STRUCT_DELTA_SYS"] = rp.STRUCTURED_DELTA_SYSTEM_PROMPT
out["F.STRUCT_RETRACT_SYS"] = rp.STRUCTURED_RETRACTION_SYSTEM_PROMPT
out["F.CLAIMS_SYS"] = rp.CLAIMS_SYSTEM_PROMPT
out["F.ROUND_QUERY_SYS"] = rp.ROUND_SEARCH_QUERY_SYSTEM_PROMPT
out["F.MM_CONTEXT(full)"] = rp.build_mental_model_refresh_context("Team", delta=False)
out["F.MM_CONTEXT(delta)"] = rp.build_mental_model_refresh_context("Team", delta=True)

total = 0
for k, v in out.items():
    b = len(v.encode())
    total += b
    print(f"{k}\t{b}")
print("rendered-total", total)
print("---- final sys with braces mission (role line):")
print([line for line in out["F.FINAL_SYS(mission braces)"].splitlines() if "Use" in line])
print("---- C.SYS has double braces left?", "{{" in out["C.SYS(lang=None)"])
print("---- C.SYS trailing ws lines:", sum(1 for l in out["C.SYS(lang=None)"].splitlines() if l != l.rstrip()))
print("---- TOOLS current dt line:", [l for l in out["F.TOOLS(full,mid)"].splitlines() if "current date" in l])

import json as _json

try:
    ts = importlib.import_module("hindsight_api.engine.reflect.tools_schema")
    tools = ts.get_reflect_tools(include_mental_models=True, include_observations=True)
    funcs = [{k: v for k, v in t["function"].items() if k in ("name", "description", "parameters")} for t in tools]
    decl = "## Functions\n\nYou act by calling these functions:\n\n" + _json.dumps(funcs, ensure_ascii=False, indent=1)
    print("F.TOOL_DECLARATIONS(default tools)", len(decl.encode()), [t["function"]["name"] for t in tools])
except Exception as e:
    print("tools_schema import failed:", type(e).__name__, e)
