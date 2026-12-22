"""Records what the reference's markitdown parser makes of every file of a directory.

    <reference>/.venv/bin/python -I tools/markitdown/record.py internal/markitdown/testdata/corpus

writes <file>.md, or <file>.err with the message when the parser fails. Images are read by a stand-in model.
"""

import re
import sys
import warnings
from pathlib import Path
from types import SimpleNamespace

from hindsight_api.engine.parsers.markitdown import MarkitdownParser

CAPTION = "A picture of *something*\nin two lines.\n"


class Client:
    def __init__(self):
        self.chat = SimpleNamespace(completions=self)

    def create(self, model, messages):
        head = messages[0]["content"][1]["image_url"]["url"].split(";")[0]
        return SimpleNamespace(choices=[SimpleNamespace(message=SimpleNamespace(content=f"{head} {CAPTION}"))])


def main() -> None:
    warnings.simplefilter("ignore")
    parser = MarkitdownParser(ocr_enabled=True, ocr_api_key="k", ocr_base_url="http://127.0.0.1:1", ocr_model="m")
    parser._build_ocr_options = lambda **_: SimpleNamespace(llm_client=Client(), llm_model="m", llm_prompt="p")
    root = Path(sys.argv[1])
    for path in sorted(root.iterdir()):
        if path.suffix in (".md", ".err") and path.with_suffix("").exists():
            continue
        md, err = Path(f"{path}.md"), Path(f"{path}.err")
        md.unlink(missing_ok=True)
        err.unlink(missing_ok=True)
        try:
            text = parser._convert_sync(path.read_bytes(), path.name)
        except Exception as e:
            err.write_text(re.sub(r"/\S*/tmp\w+", "TMP", str(e)), encoding="utf-8")
            continue
        text = re.sub(r"zip file `[^`]*`", f"zip file `{path.name}`", text, count=1)
        md.write_bytes(text.encode("utf-8", "surrogatepass"))


main()
