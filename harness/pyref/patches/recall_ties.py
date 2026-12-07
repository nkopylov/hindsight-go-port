"""Graph-arm tie order of the reference (RP-3c, P3-D4; plan phase 3 §1.3 item 2, P3.0).

The patch itself is harness/refpatch/03-rp3-graph-arm-ties.patch, applied to .venv-ref by
scripts/harness/apply-refpatches.sh (reference/ is never touched). This module is its harness-side view:

  graph_tie_key(...)        the content key the patch sorts seeds and merged candidates by
  content_label(result)     that key without the id: equal across databases with other UUIDs
  check_installed()         the venv's link_expansion.py is the patched file pinned in applied.lock
  pristine_link_expansion() the 1.3.0 module (from tag v1.3.0), the control without the patch
"""

import hashlib
import subprocess
import types
from pathlib import Path

ROOT = Path(__file__).resolve().parents[3]
REL = "hindsight_api/engine/memories/pg/link_expansion.py"
TAG = "v1.3.0"


def graph_tie_key(text, fact_type, occurred_start, mentioned_at, tags, unit_id) -> tuple:
    return (
        text,
        fact_type,
        occurred_start.isoformat() if occurred_start else "",
        mentioned_at.isoformat() if mentioned_at else "",
        tuple(sorted(tags or ())),
        str(unit_id),
    )


def content_label(r) -> list:
    key = graph_tie_key(r.text, r.fact_type, r.occurred_start, r.mentioned_at, r.tags, r.id)
    return [key[0], key[1], key[2], key[3], list(key[4])]


def _manifest(path: Path) -> dict[str, str]:
    out = {}
    for line in path.read_text().splitlines():
        if line and not line.startswith("#"):
            digest, name = line.split(None, 1)
            out[name] = digest
    return out


def check_installed() -> Path:
    import hindsight_api

    path = Path(hindsight_api.__file__).parent.parent / REL
    want = _manifest(ROOT / "harness" / "refpatch" / "applied.lock").get(REL)
    have = hashlib.sha256(path.read_bytes()).hexdigest()
    if want is None or have != want:
        raise SystemExit(f"{path}: not the RP-3c patched file of applied.lock (run scripts/harness/apply-refpatches.sh)")
    return path


def pristine_source() -> bytes:
    src = subprocess.run(["git", "-C", str(ROOT / "reference"), "show", f"{TAG}:hindsight-api-slim/{REL}"],
                         capture_output=True, check=True).stdout
    want = _manifest(ROOT / "harness" / "ref" / "hindsight_api.sha256")[REL]
    if hashlib.sha256(src).hexdigest() != want:
        raise SystemExit(f"{REL}: {TAG} content does not match harness/ref/hindsight_api.sha256")
    return src


def pristine_link_expansion() -> types.ModuleType:
    mod = types.ModuleType("hindsight_api.engine.memories.pg.link_expansion_v130")
    mod.__package__ = "hindsight_api.engine.memories.pg"
    mod.__file__ = f"<{TAG}>/{REL}"
    exec(compile(pristine_source(), mod.__file__, "exec"), mod.__dict__)  # noqa: S102
    return mod
