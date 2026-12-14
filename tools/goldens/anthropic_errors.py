"""internal/llm/anthropic/error_classes.tsv: the Anthropic SDK's exception class per (status, error_code).

Run: python -I tools/goldens/anthropic_errors.py [--check]
"""

import os
import pathlib
import sys

ROOT = pathlib.Path(__file__).resolve().parents[2]
VENV_PY = ROOT / ".venv-ref" / "bin" / "python"
OUT = ROOT / "internal" / "llm" / "anthropic" / "error_classes.tsv"

try:
    from anthropic._error_classes import ERROR_CLASSES
except ImportError:
    if VENV_PY.exists() and pathlib.Path(sys.executable).resolve() != VENV_PY.resolve():
        os.execv(str(VENV_PY), [str(VENV_PY), "-I", __file__, *sys.argv[1:]])
    sys.exit("anthropic_errors: the anthropic SDK is not importable; create .venv-ref first")


def main() -> None:
    rows = sorted((status, code or "", cls.__name__) for (status, code), cls in ERROR_CLASSES.items())
    text = "".join(f"{s}\t{c}\t{n}\n" for s, c, n in rows)
    if "--check" in sys.argv[1:]:
        if not OUT.exists() or OUT.read_text() != text:
            sys.exit(f"stale: {OUT.relative_to(ROOT)}")
        print(f"ok: {len(rows)} classes")
        return
    OUT.write_text(text)
    print(f"wrote {len(rows)} classes to {OUT.relative_to(ROOT)}")


if __name__ == "__main__":
    main()
