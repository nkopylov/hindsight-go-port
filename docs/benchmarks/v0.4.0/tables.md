
2026-12-21T19:51:00Z; hindsight-api-slim 1.3.3 on Python 3.11.18; Go port at `b77f7646c697efbc55c93e348854e39b062f0a88`.
AMD EPYC 9V45 96-Core Processor, Docker with 4 CPUs; PostgreSQL 18.7 (Debian 18.7-1.pgdg12+2); 5 rounds.
Bank: 1664 facts and 1115 observations. CPUs of the server: 0,1; of Postgres, the fake model and the client: 2,3. Other running containers: 0. Load average before each round: 1.42, 1.85, 2.90, 2.31, 2.34, 2.26, 1.83, 1.91, 2.74, 2.37, 2.08, 2.70, 2.58, 2.16, 2.83.

**Start to first answer on /health, seconds: median (min–max)**

| | python | go | python-2-workers |
|---|---|---|---|
| seeded database, 12 starts | 3.10 (2.97–3.36) | 1.12 (1.09–1.17) | – |
| empty database, 5 starts | 3.48 (3.39–3.62) | 1.23 (1.17–1.26) | – |

**Memory, MB (10^6 bytes): median of the rounds (min–max)**

| | python | go | python-2-workers |
|---|---|---|---|
| idle after start, RSS, all processes | 361 (361–362) | 138 (134–141) | 874 (874–875) |
| idle after start, RSS, main process | 303 (303–304) | 138 (134–141) | 140 (140–140) |
| idle after start, PSS, all processes | 344 (344–345) | 138 (134–141) | 763 (763–764) |
| after the first recall, RSS, all processes | 415 (415–416) | 140 (136–142) | 929 (929–929) |
| after the first recall, RSS, main process | 355 (355–356) | 140 (136–142) | 140 (140–140) |
| after the first recall, PSS, all processes | 399 (398–399) | 140 (136–142) | 818 (817–818) |
| at the end of the load, RSS, all processes | 458 (456–460) | 190 (189–190) | 1045 (1044–1047) |
| at the end of the load, RSS, main process | 398 (395–399) | 190 (189–190) | 140 (140–140) |
| at the end of the load, PSS, all processes | 441 (439–443) | 189 (189–190) | 925 (923–927) |
| idle after the load, RSS, all processes | 458 (456–460) | 190 (189–190) | 1045 (1044–1047) |
| idle after the load, RSS, main process | 398 (395–399) | 190 (189–190) | 140 (140–140) |
| idle after the load, PSS, all processes | 441 (439–443) | 189 (189–190) | 925 (923–927) |

**Latency, one request at a time, ms**

| | python | go | python-2-workers |
|---|---|---|---|
| recall, no date, p50 of 400 | 52.0 | 40.3 | 50.9 |
| recall, no date, p95 of 400 | 60.6 | 47.5 | 59.0 |
| recall, no date, max of 400 | 83.2 | 60.4 | 69.2 |
| recall, no date, p50 of each round (min–max) | 52.8 (49.0–54.6) | 39.3 (38.7–42.2) | 50.9 (50.4–52.1) |
| recall, with a date, p50 of 400 | 60.0 | 47.1 | 58.2 |
| recall, with a date, p95 of 400 | 73.7 | 58.1 | 71.4 |
| recall, with a date, max of 400 | 81.9 | 89.5 | 88.4 |
| recall, with a date, p50 of each round (min–max) | 61.2 (57.8–62.6) | 48.0 (45.6–48.4) | 58.0 (57.0–59.5) |
| reflect, p50 of 400 | 118.0 | 84.0 | 117.7 |
| reflect, p95 of 400 | 150.1 | 97.5 | 139.1 |
| reflect, max of 400 | 172.8 | 121.9 | 185.5 |
| reflect, p50 of each round (min–max) | 116.3 (113.6–127.6) | 83.3 (81.8–85.0) | 117.6 (116.3–120.3) |
| retain, p50 of 400 | 53.7 | 36.5 | 53.8 |
| retain, p95 of 400 | 69.0 | 42.8 | 68.3 |
| retain, max of 400 | 138.2 | 57.9 | 95.0 |
| retain, p50 of each round (min–max) | 52.1 (51.7–56.5) | 36.4 (35.7–36.9) | 54.0 (50.1–56.2) |
| first recall after a start | 174 (168–181) | 55 (52–56) | 166 (165–185) |

**Concurrency 8: requests per second, median of the rounds (min–max), and latency in ms**

| | python | go | python-2-workers |
|---|---|---|---|
| recall, no date, requests/s | 30 (27–32) | 38 (36–39) | 35 (34–36) |
| recall, no date, p50 | 261.1 | 207.9 | 220.6 |
| recall, no date, p95 | 360.4 | 271.8 | 324.9 |
| recall, with a date, requests/s | 29 (26–32) | 34 (33–34) | 32 (31–33) |
| recall, with a date, p50 | 267.4 | 232.1 | 241.8 |
| recall, with a date, p95 | 366.2 | 310.0 | 345.0 |
| reflect, requests/s | 13 (12–14) | 22 (21–22) | 16 (15–16) |
| reflect, p50 | 600.8 | 370.6 | 508.4 |
| reflect, p95 | 713.7 | 451.8 | 697.8 |
| retain, requests/s | 33 (30–35) | 39 (38–40) | 33 (32–35) |
| retain, p50 | 238.6 | 204.7 | 235.9 |
| retain, p95 | 328.7 | 255.6 | 321.6 |

**How busy the CPUs were at concurrency 8, %: median of the rounds (min–max)**

| | python | go | python-2-workers |
|---|---|---|---|
| recall, no date, the server's CPUs | 50 (47–51) | 31 (30–31) | 66 (64–69) |
| recall, no date, the CPUs of Postgres, the fake model and the client | 77 (74–81) | 99 (99–99) | 89 (86–91) |
| recall, no date, taken by other virtual machines, all CPUs | 0 (0–0) | 0 (0–0) | 0 (0–0) |
| recall, with a date, the server's CPUs | 54 (52–55) | 33 (33–34) | 68 (66–69) |
| recall, with a date, the CPUs of Postgres, the fake model and the client | 81 (77–86) | 99 (99–99) | 90 (88–91) |
| recall, with a date, taken by other virtual machines, all CPUs | 0 (0–0) | 0 (0–0) | 0 (0–0) |
| reflect, the server's CPUs | 53 (53–54) | 52 (50–52) | 84 (82–86) |
| reflect, the CPUs of Postgres, the fake model and the client | 56 (52–56) | 96 (95–96) | 68 (66–69) |
| reflect, taken by other virtual machines, all CPUs | 0 (0–0) | 0 (0–0) | 0 (0–0) |
| retain, the server's CPUs | 38 (37–39) | 16 (15–16) | 49 (46–50) |
| retain, the CPUs of Postgres, the fake model and the client | 90 (85–91) | 99 (99–99) | 96 (96–97) |
| retain, taken by other virtual machines, all CPUs | 0 (0–0) | 0 (0–0) | 0 (0–0) |

**CPU time per request, ms: median of the rounds (min–max)**

| | python | go | python-2-workers |
|---|---|---|---|
| recall, no date | 26.5 (24.6–27.5) | 14.6 (14.4–15.7) | 25.6 (25.2–26.4) |
| recall, no date: Postgres, for comparison | 35.4 (33.3–36.4) | 36.1 (35.3–39.0) | 34.4 (34.1–35.0) |
| recall, with a date | 30.6 (28.4–31.5) | 18.0 (17.1–18.2) | 29.0 (28.4–30.5) |
| recall, with a date: Postgres, for comparison | 40.8 (38.8–41.3) | 42.7 (40.4–43.3) | 39.1 (38.1–40.3) |
| reflect | 69.1 (67.4–79.1) | 41.3 (40.6–42.2) | 69.1 (68.5–72.9) |
| reflect: Postgres, for comparison | 43.4 (42.1–45.8) | 44.4 (43.8–45.1) | 43.6 (43.4–45.2) |
| retain | 21.0 (20.5–23.0) | 8.2 (8.0–8.3) | 22.6 (20.0–23.1) |
| retain: Postgres, for comparison | 33.7 (32.0–37.3) | 30.0 (29.6–30.3) | 34.7 (31.8–35.6) |
| recall, no date, concurrency 8 | 31.3 (28.7–36.8) | 16.5 (15.8–17.0) | 37.1 (35.9–38.3) |
| recall, no date, concurrency 8: Postgres, for comparison | 46.8 (44.7–51.2) | 49.0 (47.5–51.2) | 46.5 (46.0–48.6) |
| recall, with a date, concurrency 8 | 36.9 (33.5–40.2) | 19.5 (19.2–20.0) | 41.0 (40.0–42.6) |
| recall, with a date, concurrency 8: Postgres, for comparison | 52.6 (50.6–56.3) | 55.7 (55.3–57.2) | 52.2 (51.6–53.1) |
| reflect, concurrency 8 | 78.7 (74.2–84.0) | 46.9 (45.6–47.3) | 106.2 (97.6–111.5) |
| reflect, concurrency 8: Postgres, for comparison | 57.4 (55.2–58.7) | 61.5 (60.6–61.9) | 58.5 (56.8–59.7) |
| retain, concurrency 8 | 22.1 (20.9–23.2) | 8.4 (8.0–8.6) | 28.2 (25.4–29.2) |
| retain, concurrency 8: Postgres, for comparison | 51.5 (47.5–51.7) | 47.4 (45.6–48.3) | 54.7 (51.6–56.0) |
| idle, ms of CPU per second | 3.3 (2.4–3.4) | 2.5 (2.4–2.6) | 6.0 (5.7–7.4) |

**Same work: the answers compared request by request**

| | requests | identical answer | memories in both, of all (mean) | the same, worst request | the same, first 10 (mean) | memories in both with equal scores |
|---|---|---|---|---|---|---|
| python and go: recall, no date | 1200 | 0.2% | 81.8% | 50.8% | 75.6% | 100.0% |
| python and go: recall, with a date | 1200 | 0.0% | 84.5% | 47.8% | 81.7% | 100.0% |
| python and go: reflect | 1200 | 99.2% |  |  |  |  |
| python and python, two rounds: recall, no date | 960 | 0.1% | 83.4% | 56.2% | 86.1% | 100.0% |
| python and python, two rounds: recall, with a date | 960 | 0.0% | 87.6% | 64.7% | 89.0% | 100.0% |
| python and python, two rounds: reflect | 960 | 99.2% |  |  |  |  |
| python and python-2-workers: recall, no date | 1200 | 0.2% | 85.4% | 56.9% | 88.5% | 100.0% |
| python and python-2-workers: recall, with a date | 1200 | 0.0% | 88.7% | 63.1% | 90.4% | 100.0% |
| python and python-2-workers: reflect | 1200 | 99.2% |  |  |  |  |

**On disk**

| | MB (10^6 bytes) |
|---|---|
| go binary | 50.2 |
| go measured image files | 66.4 |
| go published image compressed | 29.8 |
| go published image files | 66.0 |
| python measured image files | 1355.6 |
| python published full image compressed | 1978.4 |
| python published slim image compressed | 526.3 |
| python published slim image files | 1308.9 |
| python venv | 1185.6 |

Failed requests: map[go:0 python:0 python-2-workers:0]. No sample is dropped except the warm-up requests and the first start of each server; all are in `raw.json`.
