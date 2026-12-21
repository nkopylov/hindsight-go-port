"""Hindsight's local mode in Python: the reference numbers for the port's in-process models.

    ref.py bench OUT_DIR [ROUNDS]   writes OUT_DIR/workload.json, prints timings

Needs torch, sentence-transformers and transformers at the versions of upstream's uv.lock.
The calls are the ones LocalSTEmbeddings and LocalSTCrossEncoder make.
"""

import json
import os
import platform
import random
import sys
import time
import warnings

warnings.filterwarnings("ignore")
import torch  # noqa: E402
from sentence_transformers import CrossEncoder, SentenceTransformer  # noqa: E402

BGE = ("BAAI/bge-small-en-v1.5", "5c38ec7c405ec4b44b94cc5a9bb96e735b38267a")
HSR = ("hindsight-ai/hs-rerank-1", "6bc7caf42bfcd5873ed76309cd0785cb1f550f51")
PEOPLE = ["Anna", "Marcus", "Priya", "Tomás", "Yuki", "Olena", "Jamal", "Ingrid"]
ACTS = [
    "moved to {p} and started a new job at the city library",
    "booked a dentist appointment for the second week of the month",
    "prefers oat milk in coffee and avoids lactose",
    "painted a lake sunrise and gave the picture to a friend",
    "is training for the half marathon with {q}",
    "reported that the deployment failed because the disk was full",
    "suggested that {q} should review the budget before the meeting",
    "vergleicht Angebote für eine neue Küche und fragt {q} um Rat",
    "записалась к врачу на вторник и попросила {q} забрать детей",
    "planea un viaje a {p} con {q} para el próximo verano",
]
PLACES = ["Munich", "Lisbon", "Osaka", "Kraków", "Toronto"]
MONTHS = ["January", "March", "May", "August", "November"]


def workload(rnd):
    """Facts with the lengths of a real bank: median about 140 characters, a tenth above 500."""

    def fact():
        n = rnd.choices([1, 2, 3, 7], [35, 35, 18, 12])[0]
        parts = []
        for _ in range(n):
            p, q = rnd.sample(PEOPLE, 2)
            parts.append(f"{p} {rnd.choice(ACTS)}.".replace("{p}", rnd.choice(PLACES)).replace("{q}", q))
        return " ".join(parts)

    def document():
        m, d = rnd.randrange(5), rnd.randrange(1, 28)
        return f"[Date: {MONTHS[m]} {d:02d}, 2026 (2026-{(1, 3, 5, 8, 11)[m]:02d}-{d:02d})] " + fact()

    query = "When did Anna move to Munich and who helped her?"
    return {
        "query": query,
        "texts": [(fact() + " " + fact() + " " + fact())[:330] for _ in range(64)],
        "pairs": [(query, document()) for _ in range(300)],
        "long": [(query, " ".join(fact() for _ in range(40))) for _ in range(8)],
    }


def bench(out, rounds):
    print(f"python {platform.system()}/{platform.machine()} torch {torch.__version__} threads={torch.get_num_threads()} "
          f"{torch.backends.cpu.get_cpu_capability()}")
    t = time.perf_counter()
    e = SentenceTransformer(BGE[0], revision=BGE[1], device="cpu")
    print(f"{'load embeddings':24} {(time.perf_counter() - t) * 1e3:8.0f} ms")
    t = time.perf_counter()
    c = CrossEncoder(HSR[0], revision=HSR[1], device="cpu", activation_fn=torch.nn.Identity())
    print(f"{'load reranker':24} {(time.perf_counter() - t) * 1e3:8.0f} ms")
    w = workload(random.Random(7))

    def predict(pairs):
        scores = []
        for i in range(0, len(pairs), 32):
            scores += c.predict(pairs[i : i + 32], batch_size=32, show_progress_bar=False).tolist()
        return scores

    for name, n, f in [
        ("embed 1 query", 40, lambda: e.encode_query([w["query"]], show_progress_bar=False)),
        ("embed 8 texts", 20, lambda: e.encode_document(w["texts"][:8], show_progress_bar=False)),
        ("embed 64 texts", 5, lambda: e.encode_document(w["texts"], show_progress_bar=False)),
        ("rerank 32 pairs", 10, lambda: predict(w["pairs"][:32])),
        (f"rerank {len(w['pairs'])} pairs", 7, lambda: predict(w["pairs"])),
        (f"rerank {len(w['long'])} long pairs", 3, lambda: predict(w["long"])),
    ]:
        n = min(n, rounds)
        took, cpu = [], 0.0
        for i in range(n + 1):
            t, p = time.perf_counter(), time.process_time()
            f()
            if i:
                took.append((time.perf_counter() - t) * 1e3)
                cpu += (time.process_time() - p) * 1e3 / n
        took.sort()
        print(f"{name:24} {took[len(took) // 2]:8.1f} ms ({took[0]:.1f}–{took[-1]:.1f}, n={n}), CPU {cpu:.1f} ms", flush=True)
    if os.path.exists("/proc/self/status"):
        for line in open("/proc/self/status"):
            if line.startswith(("VmHWM", "VmRSS", "RssAnon")):
                print(line, end="")
    w["vectors"] = e.encode_document(w["texts"], show_progress_bar=False).tolist()
    w["scores"] = predict(w["pairs"])
    with open(os.path.join(out, "workload.json"), "w") as f:
        json.dump(w, f)


if __name__ == "__main__":
    if len(sys.argv) not in (3, 4) or sys.argv[1] != "bench":
        sys.exit(__doc__)
    bench(sys.argv[2], int(sys.argv[3]) if len(sys.argv) == 4 else 100)
