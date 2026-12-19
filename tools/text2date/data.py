"""Data files of internal/text2date, taken from the installed text2date 0.1.3 package.

Run: .venv-ref/bin/python -I tools/text2date/data.py [--check]

Writes internal/text2date/weights/model.safetensors and internal/text2date/holidays.json (copies of the
package's files) and internal/text2date/southern.json: the zone names text2date.resolve._is_southern calls
southern, from the tzdata package's zone1970.tab and zone.tab (first table that lists a name decides).
--check regenerates into memory and fails if a file on disk differs or the version is not 0.1.3.
"""

import hashlib
import json
import os
import sys
from importlib import metadata, resources

ROOT = os.path.dirname(os.path.dirname(os.path.dirname(os.path.abspath(__file__))))
OUT = os.path.join(ROOT, "internal", "text2date")
VERSION = "0.1.3"
WEIGHTS_SHA256 = "bd61e6805f3e41a7a0b4800d847123d013b29b02f45852cdf07a2acf997c1147"


def southern():
    from text2date.resolve import _is_southern

    names = set()
    for table in ("zone1970.tab", "zone.tab"):
        text = resources.files("tzdata").joinpath("zoneinfo", table).read_text()
        for line in text.splitlines():
            cols = line.split("\t")
            if len(cols) >= 3 and not line.startswith("#"):
                names.add(cols[2])
    return sorted(n for n in names if _is_southern(n))


def files():
    pkg = resources.files("text2date")
    weights = pkg.joinpath("weights", "model.safetensors").read_bytes()
    if hashlib.sha256(weights).hexdigest() != WEIGHTS_SHA256:
        sys.exit("text2date weights differ from the 0.1.3 release")
    zones = json.dumps(southern(), indent=0, separators=(",", ":")) + "\n"
    return {
        os.path.join(OUT, "weights", "model.safetensors"): weights,
        os.path.join(OUT, "holidays.json"): pkg.joinpath("holidays.json").read_bytes(),
        os.path.join(OUT, "southern.json"): zones.encode(),
    }


def main():
    if metadata.version("text2date") != VERSION:
        sys.exit(f"text2date {metadata.version('text2date')} installed, want {VERSION}")
    check = "--check" in sys.argv[1:]
    stale = []
    for path, data in files().items():
        rel = os.path.relpath(path, ROOT)
        if check:
            try:
                with open(path, "rb") as f:
                    if f.read() != data:
                        stale.append(rel)
            except FileNotFoundError:
                stale.append(rel)
            continue
        os.makedirs(os.path.dirname(path), exist_ok=True)
        with open(path, "wb") as f:
            f.write(data)
        print(f"wrote {rel}")
    if stale:
        sys.exit("stale: " + ", ".join(stale) + "; regenerate with tools/text2date/data.py")
    if check:
        print("text2date data: up to date")


if __name__ == "__main__":
    main()
