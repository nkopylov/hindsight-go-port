"""sha256 manifest of hindsight_api/** in the running interpreter's site-packages.

Same format as scripts/harness/refenv.py manifest (harness/ref/hindsight_api.sha256). Runs on familyclaw
under the prod venv with -I and PYTHONDONTWRITEBYTECODE=1; it only reads files.
"""

import hashlib
import os
import sysconfig
from pathlib import Path

base = Path(sysconfig.get_paths()["purelib"])
rels = []
for dirpath, dirnames, filenames in os.walk(base / "hindsight_api"):
    dirnames[:] = [d for d in dirnames if d != "__pycache__"]
    rels.extend((Path(dirpath) / f).relative_to(base).as_posix() for f in filenames)
for rel in sorted(rels):
    print(f"{hashlib.sha256((base / rel).read_bytes()).hexdigest()}  {rel}")
