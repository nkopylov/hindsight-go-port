"""Golden files of the in-process models (internal/localmodel), made by sentence-transformers.

    golden.py BGE_DIR HS_RERANK_DIR OUT_DIR

BGE_DIR and HS_RERANK_DIR hold the two default models. OUT_DIR (testdata/localmodels) gets
models.json, their token ids, vectors and scores, and tiny-bert/ and tiny-modernbert/ with
tiny.json: the same architectures with a few random weights and a cut vocabulary, so that the
tests need no download. Needs the package versions of upstream's uv.lock.
"""

import base64
import json
import os
import shutil
import sys

import torch
from safetensors.torch import save_file
from sentence_transformers import CrossEncoder, SentenceTransformer
from transformers import BertConfig, BertModel, ModernBertConfig, ModernBertForSequenceClassification

TEXTS = [
    "When did Anna move to Munich?",
    "[Date: March 04, 2026 (2026-03-04)] work: Anna moved to Munich and started a new job at the city library.",
    "Marcus prefers oat milk in coffee, avoids lactose; his café is \"Zur Mühle\" (open 7:30–18:00).",
    "Анна переехала в Мюнхен и попросила Маркуса забрать детей во вторник.",
    "Ольга купила 3 билета за 45,50 € на концерт.",
    "Priya vergleicht Angebote für eine neue Küche und fragt Anna um Rat. Größe: 12 m².",
    "Tomás planea un viaje a Kraków con Yuki para el próximo año.",
    "安娜三月搬到了慕尼黑,在图书馆工作。",
    "アンナは3月にミュンヘンへ引っ越しました。",
    "안나는 뮌헨으로 이사했습니다.",
    "انتقلت آنا إلى ميونخ في مارس.",
    "आना मार्च में म्यूनिख चली गई।",
    "แอนนาย้ายไปมิวนิก",
    "İstanbul, ẞtraße, ǅ, ﬁn, Ångström, e\u0301te\u0301",
    "😀 👨‍👩‍👧 party 🎉!!! ... #tag @name https://example.com/a?b=c&d=1",
    "a\u200bb\u00adc\ufeff\u0000\u0001z \x0b\x0c\x85 end",
    "tabs\t\tand\n\n\nlines  and   spaces ",
    "[CLS] hello [SEP] <bos>a <eos> b <mask> c [MASK]",
    "x▁▁y ▁z",
    "x" * 120 + " y",
    "snake_case camelCase kebab-case 1234567890 3.14159 0xDEADBEEF",
    "",
    " ",
    "\n",
]
QUERIES = [TEXTS[0], "Где сейчас живёт Анна?", "", "What does Marcus drink?"]


def b64(rows):
    return [base64.b64encode(torch.as_tensor(r, dtype=torch.float32).numpy().tobytes()).decode() for r in rows]


def results(embedder, reranker, long_text):
    texts = TEXTS + [long_text]
    pairs = [(q, t) for q in QUERIES for t in TEXTS] + [(QUERIES[0], long_text), (long_text, TEXTS[1]), (long_text, long_text)]

    def ids(tokenizer, text):
        return tokenizer(text, add_special_tokens=False, truncation=False, verbose=False)["input_ids"]

    return {
        "texts": texts,
        "embedder_ids": [ids(embedder.tokenizer, t) for t in texts],
        "reranker_ids": [ids(reranker.tokenizer, t) for t in texts],
        "vectors": b64(embedder.encode_document([t])[0] for t in texts),
        "pairs": pairs,
        "scores": [float(reranker.predict([p])[0]) for p in pairs],
    }


def load(embedder, reranker):
    return (SentenceTransformer(embedder, device="cpu"),
            CrossEncoder(reranker, device="cpu", activation_fn=torch.nn.Identity()))


def cut_wordpiece(tok, used):
    vocab = tok["model"]["vocab"]
    keep = {a["content"] for a in tok["added_tokens"]} | used | {c for c in vocab if len(c.removeprefix("##")) == 1 and c.isascii()}
    return sorted(keep, key=vocab.get), None


def cut_bpe(tok, used):
    vocab = tok["model"]["vocab"]
    made = {a + b: (a, b) for a, b in reversed(tok["model"]["merges"])}
    keep = {"<pad>", "<eos>", "<bos>", "<unk>", "<mask>"} | {f"<0x{i:02X}>" for i in range(256)} & vocab.keys()
    keep |= {chr(c) for c in range(33, 127)} & vocab.keys()
    todo = list(used)
    while todo:
        t = todo.pop()
        if t not in keep:
            keep.add(t)
            todo += made.get(t, ())
    merges = [m for m in tok["model"]["merges"] if m[0] in keep and m[1] in keep and m[0] + m[1] in keep]
    return sorted(keep, key=vocab.get), merges


def tiny_tokenizer(src, dst, used, cut):
    tok = json.load(open(os.path.join(src, "tokenizer.json")))
    kept, merges = cut(tok, used)
    ids = {t: i for i, t in enumerate(kept)}
    tok["model"]["vocab"] = ids
    if merges is not None:
        tok["model"]["merges"] = merges
    tok["added_tokens"] = [a | {"id": ids[a["content"]]} for a in tok["added_tokens"] if a["content"] in ids]
    for s in tok["post_processor"]["special_tokens"].values():
        s["ids"] = [ids[s["id"]]]
    with open(os.path.join(dst, "tokenizer.json"), "w") as f:
        json.dump(tok, f, ensure_ascii=False, separators=(",", ":"))
    shutil.copy(os.path.join(src, "tokenizer_config.json"), dst)
    return len(ids)


def tiny(src, dst, used, cut, config, build, dtype, max_seq):
    shutil.rmtree(dst, ignore_errors=True)
    os.makedirs(dst)
    n = tiny_tokenizer(src, dst, used, cut)
    c = json.load(open(os.path.join(src, "config.json"))) | config | {"vocab_size": n}
    model = build(c)
    for name, p in model.named_parameters():
        if p.dim() == 2:
            torch.nn.init.normal_(p, std=0.3 if "embed" not in name else 1.0)
    state = {k: v.to(dtype).contiguous() for k, v in model.state_dict().items() if not k.endswith("position_ids")}
    save_file(state, os.path.join(dst, "model.safetensors"), metadata={"format": "pt"})
    with open(os.path.join(dst, "config.json"), "w") as f:
        json.dump(c, f, indent=1)
    with open(os.path.join(dst, "sentence_bert_config.json"), "w") as f:
        json.dump({"max_seq_length": max_seq, "do_lower_case": False}, f)


def main(bge, hsr, out):
    torch.manual_seed(7)
    os.makedirs(out, exist_ok=True)
    long_text = " ".join(TEXTS[:14])
    e, c = load(bge, hsr)
    tokens = {"b": set(), "h": set()}
    for t in TEXTS[:21:2]:
        tokens["b"] |= set(e.tokenizer.tokenize(t))
        tokens["h"] |= set(c.tokenizer.tokenize(t))
    with open(os.path.join(out, "models.json"), "w") as f:
        json.dump(results(e, c, " ".join([long_text] * 24)), f, ensure_ascii=False, separators=(",", ":"))

    bert, modern = os.path.join(out, "tiny-bert"), os.path.join(out, "tiny-modernbert")
    small = {"hidden_size": 24, "num_attention_heads": 2, "intermediate_size": 40}
    tiny(bge, bert, tokens["b"], cut_wordpiece, small | {"num_hidden_layers": 2, "max_position_embeddings": 96},
         lambda c: BertModel(BertConfig(**c), add_pooling_layer=False), torch.float32, 96)
    shutil.copy(os.path.join(bge, "modules.json"), bert)
    shutil.copytree(os.path.join(bge, "1_Pooling"), os.path.join(bert, "1_Pooling"))
    tiny(hsr, modern, tokens["h"], cut_bpe,
         small | {"num_hidden_layers": 3, "max_position_embeddings": 160, "local_attention": 16,
                  "layer_types": ["full_attention", "sliding_attention", "full_attention"]},
         lambda c: ModernBertForSequenceClassification(ModernBertConfig(**c)), torch.float16, 160)
    with open(os.path.join(out, "tiny.json"), "w") as f:
        json.dump(results(*load(bert, modern), long_text), f, ensure_ascii=False, separators=(",", ":"))


if __name__ == "__main__":
    if len(sys.argv) != 4:
        sys.exit(__doc__)
    main(*sys.argv[1:])
