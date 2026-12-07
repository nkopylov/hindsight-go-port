import json
import sys

import toktok

o = toktok._encoding("o200k_base")
c = toktok._encoding("cl100k_base")
for line in sys.stdin:
    s = json.loads(line)
    t, _ = toktok.truncate(s, 5, "o200k_base")
    print(json.dumps([o.count(s), c.count(s), t], separators=(",", ":"), ensure_ascii=False))
