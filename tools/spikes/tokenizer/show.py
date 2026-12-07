import json

c = [json.loads(l) for l in open("tools/spikes/tokenizer/corpus.jsonl")]
py = [json.loads(l) for l in open("tools/spikes/tokenizer/py.out")]
go = [json.loads(l) for l in open("tools/spikes/tokenizer/go.out")]
k = 0
for s, a, b in zip(c, py, go):
    if a[0] != b[0]:
        k += 1
        if k <= 5:
            print(repr(s)[:200], a[0], b[0])
