# text2date 0.1.3

MIT License, Vectorize AI, Inc. (`LICENSE` here, copied from the package's `dist-info`).
https://github.com/hindsightai/text2date, model https://huggingface.co/hindsight-ai/hs-date-1.

`internal/text2date` is a Go port of `text2date/runtime.py`, `text2date/resolve.py` and the data they read:

| File | Source | sha256 |
|---|---|---|
| `internal/text2date/weights/model.safetensors` | `text2date/weights/model.safetensors` | `bd61e6805f3e41a7a0b4800d847123d013b29b02f45852cdf07a2acf997c1147` |
| `internal/text2date/holidays.json` | `text2date/holidays.json` | `705f215b94f3f0397c3e91469cd9f1e827b6678f1f0c5670ac032f1cb25c1e18` |
| `internal/text2date/southern.json` | zone names `resolve._is_southern` calls southern (tzdata 2026.6 `zone1970.tab`, `zone.tab`) | generated |

`.venv-ref/bin/python -I tools/text2date/data.py --check` checks the three files against the installed package.
