"""Runs every repro under one interpreter: python -I run_all.py OUT_DIR [name,name,...]"""

import json
import subprocess
import sys
import time
from pathlib import Path

HERE = Path(__file__).resolve().parent
REPROS = ["f2_cancel_frees_slot", "k4_two_jobs", "n1_cancel_retry_running", "n4_skipped_update_stamp",
          "f11_stranded_parent", "n2_bank_only", "r1_refresh_submits", "b1_mission_braces", "p1_parent_keeps_error",
          "e1_embedded_recovery_cap", "g1_bank_deleted_during_retain", "d1_fk_first_schema_only", "c1_checkpoint_gap"]

out = Path(sys.argv[1])
out.mkdir(parents=True, exist_ok=True)
only = sys.argv[2].split(",") if len(sys.argv) > 2 else REPROS
for mod in only:
    t0 = time.monotonic()
    p = subprocess.run([sys.executable, "-I", str(HERE / f"{mod}.py")], capture_output=True, text=True,
                       timeout=900, env={"PATH": "/usr/bin:/bin", "PYTHONHASHSEED": "0", "HOME": str(Path.home())})
    (out / f"{mod}.stdout.json").write_text(p.stdout)
    (out / f"{mod}.stderr.txt").write_text(p.stderr[-20000:])
    try:
        status = json.loads(p.stdout).get("status")
    except json.JSONDecodeError:
        status = f"error (exit {p.returncode})"
    print(f"{mod:<28} {status:<18} {time.monotonic() - t0:6.1f}s", flush=True)
