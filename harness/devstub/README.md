# devstub: keyless embeddings upstream

`devstub.py` answers `POST /v1/embeddings` deterministically, so the harness can be debugged in the
cloud before any real recording. It is the upstream of `hsreplay` in the `exact-mock` profile (MockLLM for
chat, embeddings through the proxy).

**This is not the system-tests stub** (`hindsight_system_tests/lexical.py`). That stub tokenizes with
`[a-z0-9]+`, so Cyrillic and umlaut words vanish and ru/de texts collapse onto one fallback axis (research
note 13 §1.3). devstub keeps its slot scheme (blake2b per token: +1.0 and +0.5) but:

* tokens are `\w+` over `text.casefold()` (Unicode-aware, per code point);
* four more slots (+0.25 each) come from a blake2b hash of the whole text, so texts with the same tokens
  still get different vectors and the empty text gets a unit vector;
* width 1536 (the production dimension), or the request's `dimensions`;
* vectors are float32; `encoding_format: "base64"` (what the OpenAI SDK sends) returns little-endian
  float32 base64, otherwise a decimal list.

Standard library only; any Python 3.10+ works.

```
python3 -I harness/devstub/devstub.py --port 0      # prints: devstub listening on http://127.0.0.1:<port>/v1
go run ./cmd/hsreplay --corpus synthetic --mode record --upstream http://127.0.0.1:<port>/v1 --chat deny
python3 -I harness/devstub/test_devstub.py          # ru/de texts differ, repeats are byte-identical
```
