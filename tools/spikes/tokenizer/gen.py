import json
import random

random.seed(7)
fixed = [
    "", "hello 🧠", "<|endoftext|> hi", "Привет, мир! Встреча 12 марта 2026 г.",
    "Größe: 3,5 m — naïve café 東京 مرحبا", "a  \n\n  b\t\tc   ", "👨‍👩‍👧‍👦 family", "x" * 5000,
    "1234567890123", "don't I'll we've", "é vs é",
]
pools = ["abc XYZ ", "Привет мир ", "Größe ß ", "東京 ", "🧠👍🏽 ", "  \n\t", "0123456789", ".,!?;:'\"()-", "<|endoftext|>", "́"]
out = fixed[:]
for _ in range(3000):
    out.append("".join(random.choice(pools)[: random.randint(1, 12)] for _ in range(random.randint(1, 40))))
for s in out:
    print(json.dumps(s))
