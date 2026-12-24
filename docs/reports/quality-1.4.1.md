# Retrieval quality: Hindsight 1.4.1 and the Go port

Run on 2026-12-24 with v0.13.2, on macOS. **The two servers score the same.**

| | Hindsight 1.4.1 | Port |
|---|---|---|
| SciFact, 50 queries: nDCG@10 | 0.5303 | 0.5303 |
| SciFact: nDCG@1 / MAP@10 | 0.44 / 0.484 | 0.44 / 0.484 |
| SciFact: Recall@10 / Hit@10 | 0.653 / 0.68 | 0.653 / 0.68 |
| Recall cases passed, of 19 | 11 | 11 |

- **The scoring records are equal:** for every query the score, the rank of the first hit and the number of results, and for every
  case the outcome with its reason.
- **What was run:** the suite `hindsight-system-evals` of tag v1.4.1, unchanged. Hindsight fills a bank, then both servers answer
  the same queries on it (`scripts/p6/seed-then-recall.py`).
- **No model was called.** The embeddings are recorded ones of `openai/text-embedding-3-small`, the reranker is off, chat is
  refused. So this compares the search and not how well a model extracts facts or answers.
- **One run.** Earlier runs with five differently ordered databases gave the same numbers each time
  ([1.3.0](phase-6/P6.15a.md)).
- **Answers with a real model** were last compared on Hindsight 1.3.3 ([LongMemEval](quality-1.3.3.md)); that run costs money and
  was not repeated.
