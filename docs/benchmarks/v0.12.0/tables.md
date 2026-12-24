
2026-12-24T14:29:21Z; hindsight-api-slim 1.3.3 on Python 3.11.18; Go port at `a1f217276a0d8b83f11040226c86ecd4e2306c4e`.
AMD EPYC 7763 64-Core Processor, Docker with 4 CPUs; PostgreSQL 18.7 (Debian 18.7-1.pgdg12+2); 5 rounds.
Bank: 1664 facts and 1117 observations. CPUs of the server: 0,1; of Postgres, the fake model and the client: 2,3. Other running containers: 0. Load average before each round: 1.94, 1.88, 2.77, 2.93, 2.38, 3.00, 2.73, 2.52, 2.49, 2.90, 2.50, 2.54, 2.67, 2.32, 2.83.

**Start to first answer on /health, seconds: median (min–max)**

| | python | go | python-2-workers |
|---|---|---|---|
| seeded database, 12 starts | 4.39 (4.33–4.47) | 0.18 (0.18–0.20) | – |
| empty database, 5 starts | 4.83 (4.81–4.98) | 0.32 (0.31–0.33) | – |

**Memory, MB (10^6 bytes): median of the rounds (min–max)**

| | python | go | python-2-workers |
|---|---|---|---|
| idle after start, RSS, all processes | 360 (360–360) | 94 (92–95) | 873 (873–874) |
| idle after start, RSS, main process | 303 (302–303) | 94 (92–95) | 140 (139–140) |
| idle after start, PSS, all processes | 344 (344–344) | 94 (92–95) | 763 (762–763) |
| after the first recall, RSS, all processes | 414 (414–414) | 96 (96–97) | 927 (927–928) |
| after the first recall, RSS, main process | 355 (355–355) | 96 (96–97) | 140 (139–140) |
| after the first recall, PSS, all processes | 398 (398–398) | 96 (96–97) | 817 (817–817) |
| at the end of the load, RSS, all processes | 454 (454–456) | 139 (138–141) | 1041 (1040–1042) |
| at the end of the load, RSS, main process | 394 (394–395) | 139 (138–141) | 140 (139–140) |
| at the end of the load, PSS, all processes | 438 (438–439) | 139 (138–141) | 922 (921–923) |
| idle after the load, RSS, all processes | 454 (454–456) | 139 (138–141) | 1041 (1040–1042) |
| idle after the load, RSS, main process | 394 (394–395) | 139 (138–141) | 140 (139–140) |
| idle after the load, PSS, all processes | 438 (438–439) | 139 (138–141) | 922 (921–923) |

**Latency, one request at a time, ms**

| | python | go | python-2-workers |
|---|---|---|---|
| recall, no date, p50 of 400 | 80.2 | 45.1 | 80.0 |
| recall, no date, p95 of 400 | 90.8 | 55.2 | 93.2 |
| recall, no date, max of 400 | 102.2 | 69.6 | 101.7 |
| recall, no date, p50 of each round (min–max) | 79.6 (78.7–82.8) | 45.0 (43.6–47.0) | 81.3 (77.9–82.1) |
| recall, with a date, p50 of 400 | 92.1 | 54.4 | 93.9 |
| recall, with a date, p95 of 400 | 112.2 | 70.8 | 113.0 |
| recall, with a date, max of 400 | 132.8 | 77.0 | 147.7 |
| recall, with a date, p50 of each round (min–max) | 92.1 (90.7–94.8) | 54.7 (54.0–55.6) | 93.9 (92.6–95.8) |
| reflect, p50 of 400 | 182.1 | 101.8 | 183.4 |
| reflect, p95 of 400 | 209.1 | 119.1 | 209.2 |
| reflect, max of 400 | 245.6 | 143.9 | 260.3 |
| reflect, p50 of each round (min–max) | 179.7 (179.3–186.5) | 101.6 (100.2–103.6) | 183.4 (180.7–186.3) |
| retain, p50 of 400 | 81.9 | 54.0 | 79.9 |
| retain, p95 of 400 | 100.8 | 65.0 | 96.1 |
| retain, max of 400 | 117.0 | 86.2 | 114.1 |
| retain, p50 of each round (min–max) | 82.4 (78.5–85.0) | 54.2 (52.3–55.7) | 78.9 (78.5–82.0) |
| first recall after a start | 239 (235–253) | 67 (66–69) | 247 (237–259) |

**Concurrency 8: requests per second, median of the rounds (min–max), and latency in ms**

| | python | go | python-2-workers |
|---|---|---|---|
| recall, no date, requests/s | 20 (19–21) | 29 (28–29) | 22 (21–22) |
| recall, no date, p50 | 384.1 | 264.3 | 354.9 |
| recall, no date, p95 | 552.9 | 362.7 | 501.8 |
| recall, with a date, requests/s | 19 (18–19) | 25 (24–25) | 20 (19–20) |
| recall, with a date, p50 | 416.5 | 315.2 | 394.9 |
| recall, with a date, p95 | 569.4 | 431.4 | 526.2 |
| reflect, requests/s | 9 (8–9) | 17 (16–17) | 10 (10–10) |
| reflect, p50 | 904.3 | 483.4 | 765.5 |
| reflect, p95 | 1073.8 | 604.4 | 1008.7 |
| retain, requests/s | 22 (22–23) | 26 (26–28) | 22 (22–23) |
| retain, p50 | 349.5 | 297.2 | 349.5 |
| retain, p95 | 449.9 | 370.6 | 468.9 |

**How busy the CPUs were at concurrency 8, %: median of the rounds (min–max)**

| | python | go | python-2-workers |
|---|---|---|---|
| recall, no date, the server's CPUs | 55 (50–56) | 28 (28–39) | 64 (63–72) |
| recall, no date, the CPUs of Postgres, the fake model and the client | 85 (82–91) | 100 (100–100) | 92 (91–93) |
| recall, no date, taken by other virtual machines, all CPUs | 0 (0–0) | 0 (0–0) | 0 (0–0) |
| recall, with a date, the server's CPUs | 53 (51–54) | 32 (30–41) | 65 (63–66) |
| recall, with a date, the CPUs of Postgres, the fake model and the client | 89 (88–89) | 100 (100–100) | 95 (93–96) |
| recall, with a date, taken by other virtual machines, all CPUs | 0 (0–0) | 0 (0–0) | 0 (0–0) |
| reflect, the server's CPUs | 56 (55–57) | 46 (46–47) | 85 (85–86) |
| reflect, the CPUs of Postgres, the fake model and the client | 58 (56–60) | 99 (99–99) | 70 (69–72) |
| reflect, taken by other virtual machines, all CPUs | 0 (0–0) | 0 (0–0) | 0 (0–0) |
| retain, the server's CPUs | 38 (37–38) | 17 (16–26) | 49 (48–52) |
| retain, the CPUs of Postgres, the fake model and the client | 93 (92–94) | 99 (99–99) | 96 (96–97) |
| retain, taken by other virtual machines, all CPUs | 0 (0–0) | 0 (0–0) | 0 (0–0) |

**CPU time per request, ms: median of the rounds (min–max)**

| | python | go | python-2-workers |
|---|---|---|---|
| recall, no date | 40.7 (40.1–42.7) | 16.9 (16.9–17.5) | 41.7 (39.9–43.2) |
| recall, no date: Postgres, for comparison | 53.4 (53.2–55.0) | 42.2 (41.0–43.9) | 54.4 (53.1–54.9) |
| recall, with a date | 45.8 (44.9–47.3) | 22.1 (21.8–22.5) | 47.3 (46.5–48.4) |
| recall, with a date: Postgres, for comparison | 61.9 (60.3–63.1) | 55.5 (55.1–56.1) | 62.8 (62.3–63.9) |
| reflect | 107.7 (106.8–112.4) | 48.7 (47.8–49.9) | 110.5 (109.5–112.7) |
| reflect: Postgres, for comparison | 65.8 (64.2–66.8) | 52.2 (51.8–52.4) | 66.1 (65.1–68.3) |
| retain | 32.7 (31.1–34.9) | 12.9 (12.4–13.1) | 31.7 (30.7–33.8) |
| retain: Postgres, for comparison | 51.3 (48.8–52.8) | 44.3 (42.6–46.4) | 49.4 (49.3–51.8) |
| recall, no date, concurrency 8 | 49.4 (47.8–50.5) | 18.5 (18.4–19.2) | 58.0 (57.2–61.6) |
| recall, no date, concurrency 8: Postgres, for comparison | 78.0 (76.7–80.2) | 63.3 (62.8–64.8) | 79.7 (78.2–81.1) |
| recall, with a date, concurrency 8 | 54.8 (53.6–57.8) | 24.2 (23.9–24.6) | 64.0 (62.8–65.3) |
| recall, with a date, concurrency 8: Postgres, for comparison | 90.0 (88.6–92.1) | 75.7 (75.2–77.3) | 91.7 (89.5–91.9) |
| reflect, concurrency 8 | 122.6 (119.3–131.7) | 54.6 (54.0–55.7) | 165.1 (163.0–168.3) |
| reflect, concurrency 8: Postgres, for comparison | 92.8 (92.1–95.0) | 77.9 (76.5–80.1) | 95.5 (94.7–96.3) |
| retain, concurrency 8 | 32.0 (30.0–33.4) | 13.0 (12.6–13.1) | 42.0 (39.9–43.1) |
| retain, concurrency 8: Postgres, for comparison | 77.2 (75.0–80.0) | 70.0 (66.6–71.3) | 80.8 (77.0–81.9) |
| idle, ms of CPU per second | 3.9 (3.2–4.0) | 3.2 (3.1–3.2) | 7.5 (7.2–8.8) |

**Same work: the answers compared request by request**

| | requests | identical answer | memories in both, of all (mean) | the same, worst request | the same, first 10 (mean) | memories in both with equal scores |
|---|---|---|---|---|---|---|
| python and go: recall, no date | 1200 | 0.2% | 81.4% | 52.1% | 72.7% | 100.0% |
| python and go: recall, with a date | 1200 | 0.0% | 84.3% | 51.1% | 78.1% | 100.0% |
| python and go: reflect | 1200 | 99.2% |  |  |  |  |
| python and python, two rounds: recall, no date | 960 | 0.1% | 82.6% | 52.9% | 85.4% | 100.0% |
| python and python, two rounds: recall, with a date | 960 | 0.0% | 87.5% | 63.7% | 88.4% | 100.0% |
| python and python, two rounds: reflect | 960 | 99.2% |  |  |  |  |
| python and python-2-workers: recall, no date | 1200 | 0.2% | 86.0% | 54.6% | 88.2% | 100.0% |
| python and python-2-workers: recall, with a date | 1200 | 0.0% | 89.5% | 62.0% | 90.6% | 100.0% |
| python and python-2-workers: reflect | 1200 | 99.2% |  |  |  |  |

**On disk**

| | MB (10^6 bytes) |
|---|---|
| go binary | 66.2 |
| go measured image files | 124.1 |
| go published image compressed | 56.9 |
| go published image files | 123.4 |
| python measured image files | 1355.6 |
| python published full image compressed | 1978.4 |
| python published slim image compressed | 526.3 |
| python published slim image files | 1308.9 |
| python venv | 1185.6 |

Failed requests: map[go:0 python:0 python-2-workers:0]. No sample is dropped except the warm-up requests and the first start of each server; all are in `raw.json`.
