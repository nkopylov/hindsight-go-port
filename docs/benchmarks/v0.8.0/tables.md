
2026-12-23T14:45:15Z; hindsight-api-slim 1.3.3 on Python 3.11.18; Go port at `0e1db88752ec77ec5735ea0332ae4af8d512d24a`.
AMD EPYC 7763 64-Core Processor, Docker with 4 CPUs; PostgreSQL 18.7 (Debian 18.7-1.pgdg12+2); 5 rounds.
Bank: 1664 facts and 1117 observations. CPUs of the server: 0,1; of Postgres, the fake model and the client: 2,3. Other running containers: 0. Load average before each round: 1.53, 2.75, 3.17, 2.44, 2.58, 2.94, 2.94, 2.20, 2.68, 2.75, 2.83, 3.24, 2.40, 2.96, 2.68.

**Start to first answer on /health, seconds: median (min–max)**

| | python | go | python-2-workers |
|---|---|---|---|
| seeded database, 12 starts | 4.40 (4.38–4.46) | 0.18 (0.18–0.18) | – |
| empty database, 5 starts | 4.85 (4.84–4.88) | 0.32 (0.31–0.32) | – |

**Memory, MB (10^6 bytes): median of the rounds (min–max)**

| | python | go | python-2-workers |
|---|---|---|---|
| idle after start, RSS, all processes | 360 (360–360) | 93 (93–94) | 873 (873–874) |
| idle after start, RSS, main process | 303 (303–303) | 93 (93–94) | 140 (140–140) |
| idle after start, PSS, all processes | 344 (344–344) | 93 (93–94) | 763 (762–764) |
| after the first recall, RSS, all processes | 414 (414–414) | 95 (95–97) | 928 (927–928) |
| after the first recall, RSS, main process | 355 (355–355) | 95 (95–97) | 140 (140–140) |
| after the first recall, PSS, all processes | 398 (398–398) | 95 (95–97) | 817 (817–818) |
| at the end of the load, RSS, all processes | 454 (453–455) | 140 (137–141) | 1041 (1040–1042) |
| at the end of the load, RSS, main process | 394 (393–396) | 140 (137–141) | 140 (140–140) |
| at the end of the load, PSS, all processes | 438 (437–439) | 140 (137–141) | 922 (921–923) |
| idle after the load, RSS, all processes | 454 (453–455) | 140 (137–141) | 1041 (1040–1042) |
| idle after the load, RSS, main process | 394 (393–396) | 140 (137–141) | 140 (140–140) |
| idle after the load, PSS, all processes | 438 (437–439) | 140 (137–141) | 922 (921–923) |

**Latency, one request at a time, ms**

| | python | go | python-2-workers |
|---|---|---|---|
| recall, no date, p50 of 400 | 79.8 | 45.5 | 79.8 |
| recall, no date, p95 of 400 | 91.0 | 56.1 | 90.1 |
| recall, no date, max of 400 | 106.8 | 65.5 | 98.5 |
| recall, no date, p50 of each round (min–max) | 79.7 (78.7–80.7) | 45.6 (44.8–46.4) | 80.2 (78.6–80.6) |
| recall, with a date, p50 of 400 | 93.1 | 54.4 | 93.8 |
| recall, with a date, p95 of 400 | 115.9 | 70.6 | 116.9 |
| recall, with a date, max of 400 | 140.9 | 75.7 | 149.7 |
| recall, with a date, p50 of each round (min–max) | 93.5 (91.7–95.3) | 54.3 (54.0–55.1) | 93.7 (92.9–95.7) |
| reflect, p50 of 400 | 181.4 | 101.8 | 182.4 |
| reflect, p95 of 400 | 213.4 | 119.7 | 210.0 |
| reflect, max of 400 | 262.3 | 135.7 | 245.1 |
| reflect, p50 of each round (min–max) | 181.3 (180.1–184.2) | 102.2 (100.2–103.0) | 182.3 (180.1–184.4) |
| retain, p50 of 400 | 80.0 | 53.1 | 80.1 |
| retain, p95 of 400 | 95.3 | 63.9 | 93.0 |
| retain, max of 400 | 107.2 | 75.4 | 108.9 |
| retain, p50 of each round (min–max) | 79.9 (79.5–80.7) | 53.1 (52.7–54.2) | 80.1 (79.2–80.6) |
| first recall after a start | 242 (239–246) | 69 (66–70) | 242 (239–248) |

**Concurrency 8: requests per second, median of the rounds (min–max), and latency in ms**

| | python | go | python-2-workers |
|---|---|---|---|
| recall, no date, requests/s | 21 (20–21) | 29 (28–29) | 22 (21–22) |
| recall, no date, p50 | 378.0 | 267.4 | 347.5 |
| recall, no date, p95 | 525.3 | 368.3 | 490.8 |
| recall, with a date, requests/s | 19 (19–19) | 25 (24–25) | 20 (20–20) |
| recall, with a date, p50 | 412.6 | 310.2 | 388.7 |
| recall, with a date, p95 | 554.1 | 433.8 | 536.0 |
| reflect, requests/s | 9 (9–9) | 17 (17–17) | 10 (10–10) |
| reflect, p50 | 880.0 | 480.9 | 752.6 |
| reflect, p95 | 1022.5 | 617.9 | 985.0 |
| retain, requests/s | 23 (23–23) | 26 (26–27) | 23 (22–23) |
| retain, p50 | 341.2 | 296.9 | 345.6 |
| retain, p95 | 436.0 | 375.2 | 447.1 |

**How busy the CPUs were at concurrency 8, %: median of the rounds (min–max)**

| | python | go | python-2-workers |
|---|---|---|---|
| recall, no date, the server's CPUs | 51 (48–51) | 28 (27–29) | 64 (62–65) |
| recall, no date, the CPUs of Postgres, the fake model and the client | 87 (83–89) | 100 (99–100) | 93 (93–95) |
| recall, no date, taken by other virtual machines, all CPUs | 0 (0–0) | 0 (0–0) | 0 (0–0) |
| recall, with a date, the server's CPUs | 53 (52–53) | 31 (30–42) | 64 (63–65) |
| recall, with a date, the CPUs of Postgres, the fake model and the client | 89 (88–91) | 100 (100–100) | 95 (95–96) |
| recall, with a date, taken by other virtual machines, all CPUs | 0 (0–0) | 0 (0–0) | 0 (0–0) |
| reflect, the server's CPUs | 55 (55–56) | 47 (46–47) | 86 (84–86) |
| reflect, the CPUs of Postgres, the fake model and the client | 59 (59–61) | 99 (98–99) | 71 (70–71) |
| reflect, taken by other virtual machines, all CPUs | 0 (0–0) | 0 (0–0) | 0 (0–0) |
| retain, the server's CPUs | 37 (37–38) | 27 (16–28) | 57 (48–58) |
| retain, the CPUs of Postgres, the fake model and the client | 94 (93–94) | 99 (99–100) | 97 (96–97) |
| retain, taken by other virtual machines, all CPUs | 0 (0–0) | 0 (0–0) | 0 (0–0) |

**CPU time per request, ms: median of the rounds (min–max)**

| | python | go | python-2-workers |
|---|---|---|---|
| recall, no date | 41.0 (39.8–41.2) | 17.6 (17.5–18.1) | 41.5 (40.9–41.7) |
| recall, no date: Postgres, for comparison | 53.8 (53.8–54.6) | 42.9 (41.4–43.8) | 54.0 (52.8–54.4) |
| recall, with a date | 46.2 (45.1–48.0) | 22.4 (22.3–22.7) | 47.4 (46.2–48.4) |
| recall, with a date: Postgres, for comparison | 61.7 (61.7–64.5) | 55.6 (54.7–55.9) | 63.0 (61.7–64.6) |
| reflect | 108.4 (105.8–110.0) | 49.2 (48.8–49.8) | 109.3 (107.7–111.1) |
| reflect: Postgres, for comparison | 65.9 (65.4–66.3) | 51.6 (50.7–52.0) | 66.3 (65.6–66.6) |
| retain | 31.4 (31.3–31.5) | 12.9 (12.7–13.1) | 31.9 (31.7–32.0) |
| retain: Postgres, for comparison | 49.8 (49.6–50.5) | 42.9 (42.5–47.7) | 49.9 (49.4–50.6) |
| recall, no date, concurrency 8 | 47.4 (46.7–48.3) | 19.0 (18.7–19.3) | 56.5 (56.4–56.9) |
| recall, no date, concurrency 8: Postgres, for comparison | 78.0 (77.5–78.6) | 63.6 (63.1–64.7) | 80.3 (78.9–80.7) |
| recall, with a date, concurrency 8 | 54.1 (52.7–54.4) | 24.4 (24.3–24.6) | 63.4 (63.1–63.6) |
| recall, with a date, concurrency 8: Postgres, for comparison | 89.2 (88.8–89.6) | 75.0 (74.0–77.4) | 90.7 (90.3–91.4) |
| reflect, concurrency 8 | 119.3 (118.7–121.9) | 54.5 (54.1–54.9) | 161.7 (160.4–162.9) |
| reflect, concurrency 8: Postgres, for comparison | 93.4 (93.0–93.8) | 77.9 (77.2–78.2) | 94.5 (94.4–94.6) |
| retain, concurrency 8 | 30.8 (30.6–31.3) | 13.3 (13.3–13.4) | 41.0 (40.1–41.9) |
| retain, concurrency 8: Postgres, for comparison | 76.9 (75.6–77.3) | 69.4 (68.0–70.8) | 79.1 (78.5–80.1) |
| idle, ms of CPU per second | 3.4 (3.3–3.5) | 3.2 (3.2–3.3) | 7.7 (7.4–8.1) |

**Same work: the answers compared request by request**

| | requests | identical answer | memories in both, of all (mean) | the same, worst request | the same, first 10 (mean) | memories in both with equal scores |
|---|---|---|---|---|---|---|
| python and go: recall, no date | 1200 | 0.2% | 81.3% | 49.7% | 70.5% | 100.0% |
| python and go: recall, with a date | 1200 | 0.0% | 84.9% | 51.3% | 80.4% | 100.0% |
| python and go: reflect | 1200 | 99.2% |  |  |  |  |
| python and python, two rounds: recall, no date | 960 | 0.2% | 84.3% | 53.5% | 87.1% | 100.0% |
| python and python, two rounds: recall, with a date | 960 | 0.0% | 89.4% | 60.3% | 91.1% | 100.0% |
| python and python, two rounds: reflect | 960 | 99.2% |  |  |  |  |
| python and python-2-workers: recall, no date | 1200 | 0.2% | 85.5% | 52.8% | 86.9% | 100.0% |
| python and python-2-workers: recall, with a date | 1200 | 0.0% | 89.0% | 62.2% | 89.5% | 100.0% |
| python and python-2-workers: reflect | 1200 | 99.2% |  |  |  |  |

**On disk**

| | MB (10^6 bytes) |
|---|---|
| go binary | 64.8 |
| go measured image files | 120.0 |
| go published image compressed | 29.8 |
| go published image files | 66.0 |
| python measured image files | 1355.6 |
| python published full image compressed | 1978.4 |
| python published slim image compressed | 526.3 |
| python published slim image files | 1308.9 |
| python venv | 1185.6 |

Failed requests: map[go:0 python:0 python-2-workers:0]. No sample is dropped except the warm-up requests and the first start of each server; all are in `raw.json`.
