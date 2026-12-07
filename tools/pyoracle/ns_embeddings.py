"""embeddings.* oracle functions for internal/embeddings (plan phase 2, P2.11).

embeddings.truncate_inputs runs the input-token cap of generate_embeddings_batch
(retain/embedding_utils._truncate_inputs) on a real OpenAIEmbeddings backend, under a config
whose HINDSIGHT_API_TOKENIZER_ENCODING is the given encoding.
"""

import dataclasses

from oracle_fns import OracleArgError, _arg, _hs, _tok_out, _tok_text, fn


@fn("embeddings.truncate_inputs")
def _truncate_inputs(a):
    texts, hexed = _tok_text(a, "texts")
    if not isinstance(texts, list):
        raise OracleArgError("texts must be a list")
    input_type = _arg(a, "input_type", str, "document")
    if input_type not in ("document", "query"):
        raise OracleArgError("input_type must be document or query")
    cfg_mod = _hs("config")
    te = _hs("engine.token_encoding")
    emb = _hs("engine.embeddings").OpenAIEmbeddings(
        api_key="k",
        model=_arg(a, "model", str),
        query_prefix=_arg(a, "query_prefix", str, ""),
        passage_prefix=_arg(a, "passage_prefix", str, ""),
    )
    saved = cfg_mod._config_cache
    cfg = cfg_mod._get_raw_config() if saved is None else saved
    cfg_mod._config_cache = dataclasses.replace(cfg, tokenizer_encoding=_arg(a, "tokenizer_encoding", str, "o200k_base"))
    te._load_encoding.cache_clear()
    try:
        out = _hs("engine.retain.embedding_utils")._truncate_inputs(texts, _arg(a, "max_input_tokens", int), emb, input_type)
    finally:
        cfg_mod._config_cache = saved
        te._load_encoding.cache_clear()
    return {"encoding": emb.tokenizer_encoding, "texts": [_tok_out(t, hexed) for t in out]}


def seeds():
    out = []

    def add(name, args, expect="ok"):
        out.append((name, args, expect))

    long = "Мама 👨‍👩‍👧 сказала: ужин в 19:00, приходи вовремя. " * 900
    add("embeddings.truncate_inputs", {"texts": [long, "short"], "max_input_tokens": 8192, "model": "openai/text-embedding-3-small"})
    add("embeddings.truncate_inputs", {"texts": [long], "max_input_tokens": 8192, "model": "text-embedding-3-small"})
    add("embeddings.truncate_inputs", {"texts": ["one two three four five six"], "max_input_tokens": 5, "model": "m",
                                       "query_prefix": "query: ", "input_type": "query"})
    add("embeddings.truncate_inputs", {"texts": ["x y"], "max_input_tokens": 1, "model": "m", "passage_prefix": "a long passage prefix"})
    add("embeddings.truncate_inputs", {"texts": ["x"], "max_input_tokens": 3, "model": "m", "input_type": "bogus"}, "OracleArgError")
    return out
