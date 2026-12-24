
2026-12-24T20:12:50Z; hindsight-api-slim 1.4.1 on Python 3.11.18; Go port at `4ebc7301f02ed6bc140874d6f822f79b4407003f`.
AMD EPYC 9V45 96-Core Processor, Docker with 4 CPUs; PostgreSQL 18.7 (Debian 18.7-1.pgdg12+2); 5 rounds.
Bank: 1664 facts and 1118 observations. CPUs of the server: 0,1; of Postgres, the fake model and the client: 2,3. Other running containers: 0. Load average before each round: 1.61, 2.08, 2.84, 2.69, 2.49, 3.25, 3.24, 1.88, 4.48, 3.20, 2.63, 2.62, 2.26, 3.22, 2.66.

**Start to first answer on /health, seconds: median (min–max)**

| | python | go | python-2-workers |
|---|---|---|---|
| seeded database, 12 starts | 4.01 (3.78–4.30) | 0.15 (0.15–0.17) | – |
| empty database, 5 starts | 4.41 (4.33–4.54) | 0.25 (0.24–0.25) | – |

**Memory, MB (10^6 bytes): median of the rounds (min–max)**

| | python | go | python-2-workers |
|---|---|---|---|
| idle after start, RSS, all processes | 361 (361–361) | 94 (93–96) | 876 (875–876) |
| idle after start, RSS, main process | 303 (303–303) | 94 (93–96) | 141 (141–141) |
| idle after start, PSS, all processes | 344 (344–345) | 94 (93–96) | 764 (763–764) |
| after the first recall, RSS, all processes | 416 (415–416) | 97 (96–98) | 930 (930–931) |
| after the first recall, RSS, main process | 356 (356–356) | 97 (96–98) | 141 (141–141) |
| after the first recall, PSS, all processes | 399 (399–399) | 97 (96–98) | 819 (818–819) |
| at the end of the load, RSS, all processes | 459 (458–459) | 143 (139–143) | 1048 (1047–1049) |
| at the end of the load, RSS, main process | 398 (397–399) | 143 (139–143) | 141 (141–141) |
| at the end of the load, PSS, all processes | 442 (441–443) | 143 (139–143) | 928 (927–929) |
| idle after the load, RSS, all processes | 459 (458–459) | 143 (139–143) | 1048 (1047–1049) |
| idle after the load, RSS, main process | 398 (397–399) | 143 (139–143) | 141 (141–141) |
| idle after the load, PSS, all processes | 442 (441–443) | 143 (139–143) | 928 (927–929) |

**Latency, one request at a time, ms**

| | python | go | python-2-workers |
|---|---|---|---|
| recall, no date, p50 of 400 | 63.5 | 35.3 | 62.7 |
| recall, no date, p95 of 400 | 72.4 | 43.7 | 71.8 |
| recall, no date, max of 400 | 83.3 | 52.3 | 80.2 |
| recall, no date, p50 of each round (min–max) | 63.9 (59.9–67.0) | 34.8 (34.1–37.6) | 61.7 (59.9–66.4) |
| recall, with a date, p50 of 400 | 71.6 | 41.2 | 71.2 |
| recall, with a date, p95 of 400 | 86.3 | 52.8 | 87.4 |
| recall, with a date, max of 400 | 100.4 | 58.8 | 108.4 |
| recall, with a date, p50 of each round (min–max) | 70.9 (69.9–75.0) | 41.4 (40.4–42.0) | 71.7 (68.2–74.3) |
| reflect, p50 of 400 | 144.0 | 78.9 | 143.6 |
| reflect, p95 of 400 | 181.3 | 92.8 | 171.4 |
| reflect, max of 400 | 199.7 | 102.5 | 199.1 |
| reflect, p50 of each round (min–max) | 144.1 (136.6–150.2) | 79.0 (77.4–81.0) | 144.1 (137.2–152.4) |
| retain, p50 of 400 | 63.6 | 41.8 | 64.3 |
| retain, p95 of 400 | 78.5 | 49.3 | 80.2 |
| retain, max of 400 | 168.9 | 143.4 | 192.9 |
| retain, p50 of each round (min–max) | 63.6 (61.0–66.0) | 42.0 (41.0–43.2) | 62.7 (61.3–68.0) |
| first recall after a start | 234 (200–241) | 54 (52–57) | 213 (205–213) |

**Concurrency 8: requests per second, median of the rounds (min–max), and latency in ms**

| | python | go | python-2-workers |
|---|---|---|---|
| recall, no date, requests/s | 26 (24–28) | 40 (39–40) | 28 (27–29) |
| recall, no date, p50 | 298.6 | 193.8 | 272.0 |
| recall, no date, p95 | 423.5 | 270.7 | 407.6 |
| recall, with a date, requests/s | 25 (22–25) | 34 (33–35) | 26 (25–28) |
| recall, with a date, p50 | 318.1 | 225.3 | 296.0 |
| recall, with a date, p95 | 428.9 | 311.3 | 422.7 |
| reflect, requests/s | 11 (10–11) | 23 (22–23) | 13 (12–14) |
| reflect, p50 | 740.7 | 353.9 | 620.6 |
| reflect, p95 | 900.5 | 447.0 | 878.9 |
| retain, requests/s | 28 (26–28) | 34 (33–34) | 28 (26–30) |
| retain, p50 | 292.6 | 236.5 | 280.0 |
| retain, p95 | 377.6 | 292.9 | 383.1 |

**How busy the CPUs were at concurrency 8, %: median of the rounds (min–max)**

| | python | go | python-2-workers |
|---|---|---|---|
| recall, no date, the server's CPUs | 51 (49–52) | 28 (28–29) | 66 (64–67) |
| recall, no date, the CPUs of Postgres, the fake model and the client | 78 (74–83) | 100 (100–100) | 86 (85–88) |
| recall, no date, taken by other virtual machines, all CPUs | 0 (0–0) | 0 (0–0) | 0 (0–0) |
| recall, with a date, the server's CPUs | 54 (53–55) | 31 (30–32) | 70 (66–71) |
| recall, with a date, the CPUs of Postgres, the fake model and the client | 83 (77–85) | 100 (99–100) | 90 (86–90) |
| recall, with a date, taken by other virtual machines, all CPUs | 0 (0–0) | 0 (0–0) | 0 (0–0) |
| reflect, the server's CPUs | 54 (54–54) | 50 (49–50) | 86 (81–88) |
| reflect, the CPUs of Postgres, the fake model and the client | 52 (46–54) | 98 (98–98) | 65 (60–67) |
| reflect, taken by other virtual machines, all CPUs | 0 (0–0) | 0 (0–0) | 0 (0–0) |
| retain, the server's CPUs | 39 (37–40) | 15 (14–16) | 51 (47–51) |
| retain, the CPUs of Postgres, the fake model and the client | 91 (89–92) | 99 (99–99) | 96 (95–96) |
| retain, taken by other virtual machines, all CPUs | 0 (0–0) | 0 (0–0) | 0 (0–0) |

**CPU time per request, ms: median of the rounds (min–max)**

| | python | go | python-2-workers |
|---|---|---|---|
| recall, no date | 32.0 (30.2–34.0) | 12.6 (12.2–12.9) | 31.4 (30.6–34.1) |
| recall, no date: Postgres, for comparison | 42.3 (40.2–45.2) | 32.3 (31.7–35.3) | 41.8 (40.2–43.3) |
| recall, with a date | 34.9 (34.2–38.7) | 15.8 (15.4–16.0) | 36.3 (33.8–37.9) |
| recall, with a date: Postgres, for comparison | 47.4 (46.8–49.6) | 42.0 (40.5–43.0) | 47.5 (45.8–49.9) |
| reflect | 87.5 (82.4–97.5) | 38.0 (37.5–38.0) | 87.5 (84.3–93.2) |
| reflect: Postgres, for comparison | 53.3 (50.6–53.9) | 42.7 (41.4–43.7) | 52.4 (50.7–55.1) |
| retain | 25.2 (24.4–26.8) | 9.1 (8.9–9.4) | 25.3 (24.8–28.1) |
| retain: Postgres, for comparison | 39.4 (37.7–40.7) | 34.7 (33.8–35.5) | 40.4 (38.5–41.9) |
| recall, no date, concurrency 8 | 36.8 (35.9–41.8) | 14.0 (13.5–14.2) | 45.1 (43.8–49.1) |
| recall, no date, concurrency 8: Postgres, for comparison | 55.7 (54.2–57.8) | 46.2 (45.4–47.4) | 55.6 (55.0–59.7) |
| recall, with a date, concurrency 8 | 42.1 (41.4–47.8) | 17.5 (17.1–18.4) | 50.2 (47.5–55.6) |
| recall, with a date, concurrency 8: Postgres, for comparison | 63.5 (61.6–65.3) | 54.3 (53.6–56.9) | 63.4 (61.1–67.8) |
| reflect, concurrency 8 | 96.8 (93.7–110.8) | 42.6 (41.7–43.4) | 128.8 (121.3–138.4) |
| reflect, concurrency 8: Postgres, for comparison | 69.2 (66.8–70.1) | 58.1 (57.6–59.8) | 69.3 (67.5–73.0) |
| retain, concurrency 8 | 26.7 (26.5–28.9) | 9.2 (9.0–9.3) | 34.6 (32.1–37.2) |
| retain, concurrency 8: Postgres, for comparison | 62.2 (60.6–66.0) | 54.9 (54.0–55.7) | 64.4 (60.4–68.1) |
| idle, ms of CPU per second | 3.7 (3.5–4.1) | 2.7 (2.6–2.7) | 7.6 (7.0–8.0) |

**Same work: the answers compared request by request**

| | requests | identical answer | memories in both, of all (mean) | the same, worst request | the same, first 10 (mean) | memories in both with equal scores |
|---|---|---|---|---|---|---|
| python and go: recall, no date | 1200 | 0.1% | 80.0% | 53.2% | 74.6% | 100.0% |
| python and go: recall, with a date | 1200 | 0.0% | 84.0% | 51.4% | 79.2% | 100.0% |
| python and go: reflect | 1200 | 99.2% |  |  |  |  |
| python and python, two rounds: recall, no date | 960 | 0.2% | 84.6% | 54.6% | 89.5% | 100.0% |
| python and python, two rounds: recall, with a date | 960 | 0.0% | 89.6% | 62.3% | 90.0% | 100.0% |
| python and python, two rounds: reflect | 960 | 99.2% |  |  |  |  |
| python and python-2-workers: recall, no date | 1200 | 0.3% | 85.3% | 54.1% | 90.8% | 100.0% |
| python and python-2-workers: recall, with a date | 1200 | 0.0% | 90.2% | 61.4% | 91.1% | 100.0% |
| python and python-2-workers: reflect | 1200 | 99.2% |  |  |  |  |

**On disk**

| | MB (10^6 bytes) |
|---|---|
| go binary | 68.1 |
| go measured image files | 139.2 |
| go published image compressed | 64.4 |
| go published image files | 139.2 |
| python measured image files | 1355.7 |
| python published full image compressed | 1967.6 |
| python published slim image compressed | 515.4 |
| python published slim image files | 1309.0 |
| python venv | 1185.7 |

Failed requests: map[go:0 python:0 python-2-workers:0]. No sample is dropped except the warm-up requests and the first start of each server; all are in `raw.json`.
