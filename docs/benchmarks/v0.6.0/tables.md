
2026-12-22T20:01:46Z; hindsight-api-slim 1.3.3 on Python 3.11.18; Go port at `22a5a1dfe655f2cae9ec2affb38dec273acdef8b`.
AMD EPYC 7763 64-Core Processor, Docker with 4 CPUs; PostgreSQL 18.7 (Debian 18.7-1.pgdg12+2); 5 rounds.
Bank: 1664 facts and 1133 observations. CPUs of the server: 0,1; of Postgres, the fake model and the client: 2,3. Other running containers: 0. Load average before each round: 1.41, 2.26, 2.74, 2.79, 2.01, 2.95, 2.88, 2.83, 2.92, 2.99, 1.82, 2.84, 2.72, 2.95, 3.18.

**Start to first answer on /health, seconds: median (min–max)**

| | python | go | python-2-workers |
|---|---|---|---|
| seeded database, 12 starts | 4.51 (4.45–4.77) | 2.06 (2.03–2.16) | – |
| empty database, 5 starts | 4.94 (4.89–5.01) | 2.18 (2.17–2.19) | – |

**Memory, MB (10^6 bytes): median of the rounds (min–max)**

| | python | go | python-2-workers |
|---|---|---|---|
| idle after start, RSS, all processes | 361 (360–361) | 142 (141–144) | 873 (872–874) |
| idle after start, RSS, main process | 303 (302–303) | 142 (141–144) | 140 (140–140) |
| idle after start, PSS, all processes | 344 (343–344) | 142 (141–144) | 763 (763–763) |
| after the first recall, RSS, all processes | 415 (414–415) | 144 (143–146) | 928 (927–929) |
| after the first recall, RSS, main process | 355 (355–355) | 144 (143–146) | 140 (140–140) |
| after the first recall, PSS, all processes | 398 (398–398) | 144 (143–146) | 817 (817–818) |
| at the end of the load, RSS, all processes | 454 (453–455) | 198 (196–200) | 1041 (1040–1042) |
| at the end of the load, RSS, main process | 394 (393–395) | 198 (196–200) | 140 (140–140) |
| at the end of the load, PSS, all processes | 438 (436–439) | 198 (196–200) | 922 (921–923) |
| idle after the load, RSS, all processes | 454 (453–455) | 198 (196–200) | 1041 (1040–1042) |
| idle after the load, RSS, main process | 394 (393–395) | 198 (196–200) | 140 (140–140) |
| idle after the load, PSS, all processes | 438 (436–439) | 198 (196–200) | 922 (921–923) |

**Latency, one request at a time, ms**

| | python | go | python-2-workers |
|---|---|---|---|
| recall, no date, p50 of 400 | 84.2 | 53.1 | 82.3 |
| recall, no date, p95 of 400 | 100.4 | 65.4 | 94.6 |
| recall, no date, max of 400 | 123.5 | 96.3 | 106.1 |
| recall, no date, p50 of each round (min–max) | 85.9 (79.2–87.7) | 53.1 (51.2–54.9) | 82.3 (80.7–85.3) |
| recall, with a date, p50 of 400 | 97.8 | 62.9 | 96.0 |
| recall, with a date, p95 of 400 | 119.7 | 82.3 | 116.8 |
| recall, with a date, max of 400 | 134.9 | 101.3 | 143.3 |
| recall, with a date, p50 of each round (min–max) | 99.5 (94.1–101.7) | 61.3 (61.0–66.0) | 95.9 (93.0–98.9) |
| reflect, p50 of 400 | 194.5 | 121.0 | 193.4 |
| reflect, p95 of 400 | 227.2 | 140.5 | 224.2 |
| reflect, max of 400 | 252.4 | 152.9 | 260.3 |
| reflect, p50 of each round (min–max) | 193.9 (190.2–199.6) | 120.5 (118.0–126.2) | 190.1 (187.3–203.1) |
| retain, p50 of 400 | 85.1 | 59.0 | 86.1 |
| retain, p95 of 400 | 100.7 | 72.7 | 105.9 |
| retain, max of 400 | 135.5 | 83.0 | 127.3 |
| retain, p50 of each round (min–max) | 85.0 (83.1–88.2) | 57.6 (56.9–63.2) | 85.2 (82.9–91.6) |
| first recall after a start | 267 (242–305) | 75 (70–79) | 248 (244–267) |

**Concurrency 8: requests per second, median of the rounds (min–max), and latency in ms**

| | python | go | python-2-workers |
|---|---|---|---|
| recall, no date, requests/s | 19 (19–21) | 26 (25–27) | 21 (20–21) |
| recall, no date, p50 | 403.1 | 294.7 | 368.2 |
| recall, no date, p95 | 569.8 | 395.6 | 543.1 |
| recall, with a date, requests/s | 18 (17–18) | 22 (21–22) | 19 (19–20) |
| recall, with a date, p50 | 436.2 | 350.9 | 408.7 |
| recall, with a date, p95 | 592.6 | 467.4 | 558.0 |
| reflect, requests/s | 8 (8–8) | 14 (14–15) | 10 (9–10) |
| reflect, p50 | 984.1 | 550.5 | 856.3 |
| reflect, p95 | 1166.0 | 690.5 | 1134.5 |
| retain, requests/s | 21 (21–22) | 25 (24–26) | 21 (21–22) |
| retain, p50 | 373.0 | 319.9 | 369.3 |
| retain, p95 | 461.7 | 384.5 | 488.6 |

**How busy the CPUs were at concurrency 8, %: median of the rounds (min–max)**

| | python | go | python-2-workers |
|---|---|---|---|
| recall, no date, the server's CPUs | 52 (51–54) | 32 (31–34) | 67 (61–72) |
| recall, no date, the CPUs of Postgres, the fake model and the client | 84 (81–87) | 100 (99–100) | 92 (91–93) |
| recall, no date, taken by other virtual machines, all CPUs | 0 (0–0) | 0 (0–0) | 0 (0–0) |
| recall, with a date, the server's CPUs | 52 (51–54) | 33 (32–34) | 64 (62–68) |
| recall, with a date, the CPUs of Postgres, the fake model and the client | 86 (84–89) | 100 (100–100) | 94 (92–95) |
| recall, with a date, taken by other virtual machines, all CPUs | 0 (0–0) | 0 (0–0) | 0 (0–0) |
| reflect, the server's CPUs | 57 (56–57) | 52 (51–52) | 83 (81–86) |
| reflect, the CPUs of Postgres, the fake model and the client | 57 (55–59) | 98 (97–98) | 69 (68–71) |
| reflect, taken by other virtual machines, all CPUs | 0 (0–0) | 0 (0–0) | 0 (0–0) |
| retain, the server's CPUs | 39 (38–40) | 17 (17–21) | 48 (46–51) |
| retain, the CPUs of Postgres, the fake model and the client | 93 (92–94) | 99 (99–99) | 97 (96–97) |
| retain, taken by other virtual machines, all CPUs | 0 (0–0) | 0 (0–0) | 0 (0–0) |

**CPU time per request, ms: median of the rounds (min–max)**

| | python | go | python-2-workers |
|---|---|---|---|
| recall, no date | 45.9 (41.5–47.2) | 22.2 (21.7–23.2) | 42.8 (42.3–46.2) |
| recall, no date: Postgres, for comparison | 55.2 (53.4–57.0) | 50.3 (49.1–52.8) | 54.9 (53.9–55.8) |
| recall, with a date | 51.5 (47.3–52.4) | 27.1 (26.7–29.9) | 49.3 (47.2–52.6) |
| recall, with a date: Postgres, for comparison | 64.6 (62.8–66.8) | 63.2 (62.8–67.6) | 63.4 (62.2–64.2) |
| reflect | 120.4 (114.2–123.6) | 63.0 (61.7–66.2) | 114.1 (111.1–128.5) |
| reflect: Postgres, for comparison | 67.0 (65.9–68.5) | 59.6 (58.5–62.1) | 67.1 (66.3–68.0) |
| retain | 34.6 (33.9–35.3) | 13.8 (13.6–14.9) | 34.9 (33.2–38.2) |
| retain: Postgres, for comparison | 52.2 (51.1–54.5) | 50.3 (46.5–51.0) | 52.4 (51.6–55.6) |
| recall, no date, concurrency 8 | 52.1 (48.2–54.7) | 23.4 (23.2–24.5) | 59.3 (56.9–63.0) |
| recall, no date, concurrency 8: Postgres, for comparison | 80.3 (78.1–83.0) | 70.6 (69.3–73.5) | 81.7 (80.5–82.4) |
| recall, with a date, concurrency 8 | 56.3 (55.5–60.5) | 28.9 (28.4–30.4) | 65.1 (61.1–70.1) |
| recall, with a date, concurrency 8: Postgres, for comparison | 91.2 (90.7–95.1) | 84.4 (83.9–89.4) | 93.0 (90.1–95.5) |
| reflect, concurrency 8 | 134.5 (129.8–143.0) | 68.8 (68.3–71.0) | 167.5 (159.5–182.9) |
| reflect, concurrency 8: Postgres, for comparison | 94.9 (93.0–97.9) | 89.3 (87.5–91.5) | 95.5 (92.9–98.7) |
| retain, concurrency 8 | 34.7 (33.2–35.7) | 13.8 (13.4–14.5) | 42.3 (40.2–46.4) |
| retain, concurrency 8: Postgres, for comparison | 81.5 (79.8–83.8) | 73.1 (70.6–76.7) | 84.0 (80.8–86.3) |
| idle, ms of CPU per second | 4.1 (4.0–4.3) | 3.3 (3.2–3.4) | 9.2 (8.4–9.3) |

**Same work: the answers compared request by request**

| | requests | identical answer | memories in both, of all (mean) | the same, worst request | the same, first 10 (mean) | memories in both with equal scores |
|---|---|---|---|---|---|---|
| python and go: recall, no date | 1200 | 0.2% | 81.5% | 54.5% | 75.2% | 100.0% |
| python and go: recall, with a date | 1200 | 0.0% | 84.7% | 49.8% | 80.6% | 100.0% |
| python and go: reflect | 1200 | 99.2% |  |  |  |  |
| python and python, two rounds: recall, no date | 960 | 0.1% | 82.7% | 51.9% | 86.1% | 100.0% |
| python and python, two rounds: recall, with a date | 960 | 0.0% | 87.8% | 63.2% | 87.4% | 100.0% |
| python and python, two rounds: reflect | 960 | 99.2% |  |  |  |  |
| python and python-2-workers: recall, no date | 1200 | 0.4% | 86.6% | 52.9% | 91.8% | 100.0% |
| python and python-2-workers: recall, with a date | 1200 | 0.0% | 90.9% | 62.8% | 93.2% | 100.0% |
| python and python-2-workers: reflect | 1200 | 99.2% |  |  |  |  |

**On disk**

| | MB (10^6 bytes) |
|---|---|
| go binary | 54.6 |
| go measured image files | 94.7 |
| go published image compressed | 29.8 |
| go published image files | 66.0 |
| python measured image files | 1355.6 |
| python published full image compressed | 1978.4 |
| python published slim image compressed | 526.3 |
| python published slim image files | 1308.9 |
| python venv | 1185.6 |

Failed requests: map[go:0 python:0 python-2-workers:0]. No sample is dropped except the warm-up requests and the first start of each server; all are in `raw.json`.
