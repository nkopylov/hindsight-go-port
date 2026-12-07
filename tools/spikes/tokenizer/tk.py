import json

import tiktoken
import toktok

o = tiktoken.get_encoding("o200k_base")
c = tiktoken.get_encoding("cl100k_base")
to = toktok._encoding("o200k_base")
tc = toktok._encoding("cl100k_base")
bad = 0
n = 0
for line in open("tools/spikes/tokenizer/corpus.jsonl"):
    s = json.loads(line)
    n += 1
    a = (len(o.encode_ordinary(s)), len(c.encode_ordinary(s)))
    b = (to.count(s), tc.count(s))
    if a != b:
        bad += 1
print("tiktoken vs toktok rows", n, "diffs", bad)
s = "  \n  \n\t  \n\t"
print("tiktoken", o.encode_ordinary(s), "toktok", to.count(s))
