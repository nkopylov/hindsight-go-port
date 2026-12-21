# LongMemEval: Python 1.3.3 and the Go port

**Result: no measurable difference.** On the same 50 LongMemEval questions, Python 1.3.3 answers 42 correctly and
the Go port answers 43. The verdicts agree on 49 questions. The one difference is the wording of an answer, not
what the server found.

This replaces the comparison made on Python 1.3.0 with 20 questions (Python 15, Go 13).

| | Correct | Accuracy | 95% CI |
|---|---|---|---|
| Python 1.3.3 | 42/50 | 0.84 | [0.74, 0.94] |
| Go port (`b62213d9`) | 43/50 | 0.86 | [0.76, 0.94] |

- **Paired:** 0 questions only Python got right, 1 only Go got right. McNemar exact p = 1.0.
- **On the 20 questions of the earlier comparison:** 14 and 14.
- **Limits of the sample:** 50 questions of one category cannot show a difference of a few points in either
  direction.

These are the first full runs. Nothing was tuned, and neither run was repeated to get a better score. The repeats
below are extra measurements and do not change the table.

## How it was measured

- **Benchmark:** [agent-memory-benchmark](https://github.com/vectorize-io/agent-memory-benchmark) at `8e44b881`,
  LongMemEval split `s`, category `single-session-user`, the first 50 questions. Each question has its own bank;
  together they hold 2,436 conversations.
- **Models:** `openai/gpt-6-luna` extracts the facts, `openai/text-embedding-3-small` makes the embeddings, and
  `google/gemini-2.5-flash-lite` both answers and judges.
- **Servers:** Python is the v1.3.3 reference. Go is the port with the 1.3.3 catch-up and the SIMD date model. Both
  use the production settings and a fresh database, and each runs its own worker.
- **Order:** Python ran first (2026-12-21, 13:26 to 14:17 UTC) and its fact extraction and embedding calls were
  recorded. Go ran next (14:18 to 14:38 UTC) on those recordings. Answer and judge calls were live for both.

**Both servers worked with the same facts:**

| Go's requests | Found in the Python recordings |
|---|---|
| Fact extraction | 12,851 of 12,851 (100%) |
| Embedded texts | 15,071 of 15,078 (99.95%) |

- The two databases hold the same 15,028 facts, with the same text, type and dates.
- The 7 other texts are facts with a date before the year 1000. Python on macOS writes such a year with a leading
  zero ("0476"). Go writes "476", as Python on Linux does. Their embeddings were bought live for $0.00001. All
  other embeddings are equal.

## The one difference

**`b86304ba`: "How much is the painting of a sunset worth in terms of the amount I paid for it?"** The right answer
is "triple". Python was marked wrong, Go right.

- Both servers returned the fact that decides it, in third place: "User realized that their flea market find is
  worth triple what they paid for it". Neither context contains the word "sunset".
- On the Python side, the answer model said it could not be sure that the flea market find is the painting. On the
  Go side it said "worth triple what you paid for it".
- Asked again with the same Python context, the model answered "triple" and was marked right. So this is chance in
  the answer model.
- The two contexts do differ, in about 14 of 212 facts, all ranked below the one that matters.

## Questions both got wrong

| Question | What happened (the same on both sides) |
|---|---|
| `51a45a95` | The coupon and the shop are in the context, but the answer model did not connect them. |
| `726462e0` | The extraction model left the needed fact out, so neither server had it. |
| `5d3d2817`, `8550ddae` | The right fact is in the context, but the model picked another one. |
| `3b6f954b` | The answer was "University of Melbourne". The judge wanted "in Australia" too. |
| `66f24dbb`, `dccbc061` | The answer contains the right answer plus a detail, and the judge rejected it for the detail. |

`66f24dbb` and `dccbc061` are the two questions Go lost to Python in the earlier 20-question comparison. Here both
sides lose them for the same reason, which supports the earlier finding that it was the judge.

## Noise

**Answers and verdicts.** For each side, the first answers were judged a second time, and new answers were generated
from the same contexts and judged.

| | First run | First answers judged again | New answers, same contexts |
|---|---|---|---|
| Python 1.3.3 | 42 | 41 (1 verdict flips) | 44 (2 flip) |
| Go port | 43 | 44 (1 flips) | 42 (3 flip) |

- Within one side, 1 to 3 verdicts of 50 flip with nothing changed in the server. That is as much as the
  difference between the sides or more.
- With the new answers alone, Python is ahead by 2 (`75499fd8`, `3f1e9474`; McNemar p = 0.5). The context of both
  questions is identical on the two sides.

**Retrieval.** Reading is equal: when both servers answer the 50 recall requests on one and the same database, the
JSON responses are equal on 50 of 50. This holds on the database that Python wrote and on the one that Go
wrote.

In the benchmark each server fills its own database, and there the contexts are not always identical. Python differs
from itself just as much. To see this, both servers were run again on the same recordings, with a local stub in
place of the answer model (no cost):

| Compared | Identical contexts | Mean overlap of the returned facts |
|---|---|---|
| Python and Go | 35 of 50 | 98.3% |
| Python and Python again | 36 of 50 | 98.4% |
| Go and Go again | 35 of 50 | 98.4% |

The cause is in writing: conversations are stored concurrently, and the links between neighbouring facts depend on
the order in which they arrive. Python made 240,938 time links in one run and 240,311 in the other, Go 241,256.

## Cost

$5.53 in all, through OpenRouter. The project's total is now $18.47.

| Step | Cost |
|---|---|
| Trial with 2 questions on each side | $0.19 |
| Python run | $4.07 |
| Go run | $0.55 |
| Repeated answers and verdicts, both sides | $0.72 |

The trial cost $0.086 per question on Python, which gave an estimate of $5.9 for 50 questions with the repeats. The
Python run reused the fact extraction of the trial's 2 questions. The Go trial (2 of 2 correct, as on Python) checked
only that the recordings match.

## Not checked

- Other LongMemEval categories, LoCoMo, and a stronger answer or judge model. With `gemini-2.5-flash-lite` the
  scores are not comparable with published ones.
- Observations (consolidation): the benchmark switches them off.
- Latency: other work was running on the machine.
- Fact extraction by Go with its own live answers. It sends the same requests, so it was given the same answers.

## Commands

The reference checkout, `.venv-ref`, libfaketime (`scripts/harness/build-faketime.sh`) and the evals
(`scripts/harness/setup-evals.sh`) must be in place. The budget is a limit on the ledger's total.

```sh
set -a; . ~/.config/hindsight-go-port/openrouter.env; set +a
R=recordings/private/amb/amb-longmemeval
run() { # server session questions mode stop-usd
  scripts/harness/amb-run.sh --dataset longmemeval --split s --session "$2" --out "runs/lme133/$2" --mode "$4" \
    --server "$1" --budget-usd 19.40 --stop-usd "$5" -- --category single-session-user --query-limit "$3"
}
run python lme133-py-pilot 2 record 0.50
cp -R $R/lme133-py-pilot $R/lme133-go-pilot; run go lme133-go-pilot 2 replay-or-record 0.10
cp -R $R/lme133-py-pilot $R/lme133-py;       run python lme133-py 50 replay-or-record 5.00
cp -R $R/lme133-py $R/lme133-go;             run go lme133-go 50 replay-or-record 1.20
```

Repeated answers and verdicts, for `s` in `py` and `go`:

```sh
runs/bin/hsreplay --listen 127.0.0.1:8899 --root recordings/private/amb --corpus amb-qa-longmemeval --mode record \
  --run-dir runs/lme133/repeat-$s --budget-usd 19.40 --budget-run hsreplay/amb-qa/longmemeval/lme133-$s-repeat &
curl -fsS -X POST http://127.0.0.1:8899/_ctl/session -d "{\"scenario\":\"lme133-$s-repeat\"}"
env -u OPENROUTER_API_KEY OPENAI_BASE_URL=http://127.0.0.1:8899/v1 OPENAI_API_KEY=dummy \
  runs/p026/amb/.venv/bin/python tools/evals/amb_repeat.py --run runs/lme133/lme133-$s --split s \
  --recorded recordings/private/amb/amb-qa-longmemeval/lme133-$s --out runs/lme133/lme133-$s-repeat.json
```

Retrieval again: `hsrun serve --mode replay` with the same arguments as in `amb-run.sh`, on a copy of
`$R/lme133-py` or `$R/lme133-go`, and `OPENAI_BASE_URL` pointing at a stub that returns a fixed JSON answer.

Both servers on one database, for `s` in `py` and `go`. The client sends each question's recall request, as the
benchmark does, to `$HSRUN_API_URL` and `$HSRUN_GO_API_URL` and compares the JSON:

```sh
runs/bin/hsrun pg-dump --pgdata runs/lme133/lme133-$s/server/pgdata --out runs/lme133/$s.dump
cp -R $R/lme133-py $R/lme133-cross
runs/bin/hsrun serve --profile prod --corpus amb-longmemeval --session lme133-cross --mode replay \
  --go-bin runs/bin/hindsight-api --recordings "$PWD/recordings/private/amb" --restore runs/lme133/$s.dump \
  --out runs/lme133/cross-$s --set HINDSIGHT_API_EMBEDDINGS_OPENAI_BATCH_SIZE=16 -- <client>
```

Baselines and the gate:

```sh
python3 -I tools/evals/amb_summary.py --dataset longmemeval --split s --task quality-1.3.3 --scope "..." \
  --server "..." --estimate baselines/python-1.3.0/amb-cost-estimate.json \
  --out baselines/python-1.3.3/amb-longmemeval.json runs/lme133/lme133-py   # and go-1.3.3 from lme133-go
python3 scripts/p6/quality_gate.py --parts amb-longmemeval --go-dir baselines/go-1.3.3 --py-dir baselines/python-1.3.3
```

The gate passes: Go's 0.86 is above the lower bound of Python's interval (0.74), and both runs are inside its
48-hour window. Per-question verdicts are in
[`baselines/python-1.3.3/amb-longmemeval.json`](../../baselines/python-1.3.3/amb-longmemeval.json) and
[`baselines/go-1.3.3/amb-longmemeval.json`](../../baselines/go-1.3.3/amb-longmemeval.json).
