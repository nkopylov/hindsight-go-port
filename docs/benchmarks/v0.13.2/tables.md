
2026-12-24T22:07:24Z; hindsight-api-slim 1.4.1 on Python 3.11.18; Go port at `3ee8b222a0a856c00acba4d95af8daf7c0a561bb`.
AMD EPYC 9V74 80-Core Processor, Docker with 4 CPUs; PostgreSQL 18.7 (Debian 18.7-1.pgdg12+2); 5 rounds.
Bank: 1664 facts and 1114 observations. CPUs of the server: 0,1; of Postgres, the fake model and the client: 2,3. Other running containers: 0. Load average before each round: 1.37, 2.17, 2.96, 2.01, 2.72, 2.74, 2.19, 3.91, 3.22, 2.57, 2.52, 2.28, 2.70, 1.87, 2.94.

**Start to first answer on /health, seconds: median (min–max)**

| | python | go | python-2-workers |
|---|---|---|---|
| seeded database, 12 starts | 3.73 (3.65–3.78) | 0.14 (0.14–0.20) | – |
| empty database, 5 starts | 4.17 (4.00–4.19) | 0.25 (0.24–0.26) | – |

**Memory, MB (10^6 bytes): median of the rounds (min–max)**

| | python | go | python-2-workers |
|---|---|---|---|
| idle after start, RSS, all processes | 361 (361–362) | 84 (83–84) | 876 (875–876) |
| idle after start, RSS, main process | 303 (303–304) | 84 (83–84) | 141 (140–141) |
| idle after start, PSS, all processes | 345 (344–345) | 84 (83–84) | 764 (763–764) |
| after the first recall, RSS, all processes | 416 (415–416) | 90 (89–90) | 930 (930–931) |
| after the first recall, RSS, main process | 356 (355–356) | 90 (89–90) | 141 (140–141) |
| after the first recall, PSS, all processes | 399 (399–399) | 90 (89–90) | 818 (818–819) |
| at the end of the load, RSS, all processes | 457 (455–457) | 136 (134–137) | 1046 (1045–1047) |
| at the end of the load, RSS, main process | 396 (395–397) | 136 (134–137) | 141 (140–141) |
| at the end of the load, PSS, all processes | 440 (439–441) | 136 (134–137) | 925 (925–926) |
| idle after the load, RSS, all processes | 457 (455–457) | 136 (134–137) | 1046 (1045–1047) |
| idle after the load, RSS, main process | 396 (395–397) | 136 (134–137) | 141 (140–141) |
| idle after the load, PSS, all processes | 440 (439–441) | 136 (134–137) | 925 (925–926) |

**Latency, one request at a time, ms**

| | python | go | python-2-workers |
|---|---|---|---|
| recall, no date, p50 of 400 | 66.2 | 35.7 | 65.5 |
| recall, no date, p95 of 400 | 75.1 | 43.9 | 74.3 |
| recall, no date, max of 400 | 81.1 | 52.0 | 83.2 |
| recall, no date, p50 of each round (min–max) | 66.4 (65.2–67.5) | 35.8 (35.1–36.2) | 65.3 (63.4–68.1) |
| recall, with a date, p50 of 400 | 75.2 | 41.9 | 74.6 |
| recall, with a date, p95 of 400 | 90.9 | 54.0 | 90.0 |
| recall, with a date, max of 400 | 116.7 | 66.3 | 105.6 |
| recall, with a date, p50 of each round (min–max) | 75.1 (73.8–75.8) | 42.3 (41.2–42.9) | 74.7 (73.1–77.0) |
| reflect, p50 of 400 | 149.3 | 79.1 | 147.8 |
| reflect, p95 of 400 | 170.4 | 95.6 | 170.8 |
| reflect, max of 400 | 207.3 | 105.4 | 202.1 |
| reflect, p50 of each round (min–max) | 149.2 (147.9–150.8) | 79.2 (77.4–81.5) | 147.6 (143.3–154.2) |
| retain, p50 of 400 | 65.4 | 44.1 | 67.3 |
| retain, p95 of 400 | 117.0 | 106.1 | 189.6 |
| retain, max of 400 | 220.5 | 306.2 | 420.2 |
| retain, p50 of each round (min–max) | 65.3 (64.5–66.1) | 44.3 (42.9–45.6) | 64.9 (63.0–71.3) |
| first recall after a start | 208 (206–214) | 57 (56–58) | 212 (202–222) |

**Concurrency 8: requests per second, median of the rounds (min–max), and latency in ms**

| | python | go | python-2-workers |
|---|---|---|---|
| recall, no date, requests/s | 26 (25–27) | 38 (38–39) | 28 (26–29) |
| recall, no date, p50 | 294.6 | 203.1 | 270.1 |
| recall, no date, p95 | 418.7 | 286.7 | 410.8 |
| recall, with a date, requests/s | 24 (24–25) | 33 (32–33) | 26 (25–26) |
| recall, with a date, p50 | 316.2 | 233.1 | 296.8 |
| recall, with a date, p95 | 430.0 | 326.7 | 422.7 |
| reflect, requests/s | 11 (10–11) | 22 (21–22) | 13 (13–14) |
| reflect, p50 | 734.6 | 367.0 | 635.1 |
| reflect, p95 | 863.6 | 464.9 | 846.1 |
| retain, requests/s | 27 (23–28) | 28 (25–32) | 26 (23–29) |
| retain, p50 | 287.8 | 259.9 | 287.9 |
| retain, p95 | 433.5 | 462.5 | 458.3 |

**How busy the CPUs were at concurrency 8, %: median of the rounds (min–max)**

| | python | go | python-2-workers |
|---|---|---|---|
| recall, no date, the server's CPUs | 53 (51–56) | 23 (23–24) | 67 (65–69) |
| recall, no date, the CPUs of Postgres, the fake model and the client | 81 (79–83) | 100 (99–100) | 90 (86–93) |
| recall, no date, taken by other virtual machines, all CPUs | 0 (0–0) | 0 (0–0) | 0 (0–0) |
| recall, with a date, the server's CPUs | 56 (55–57) | 24 (24–26) | 68 (67–69) |
| recall, with a date, the CPUs of Postgres, the fake model and the client | 84 (83–85) | 100 (100–100) | 91 (89–94) |
| recall, with a date, taken by other virtual machines, all CPUs | 0 (0–0) | 0 (0–0) | 0 (0–0) |
| reflect, the server's CPUs | 56 (56–56) | 43 (42–44) | 85 (83–86) |
| reflect, the CPUs of Postgres, the fake model and the client | 54 (52–56) | 99 (98–99) | 67 (65–68) |
| reflect, taken by other virtual machines, all CPUs | 0 (0–0) | 0 (0–0) | 0 (0–0) |
| retain, the server's CPUs | 35 (31–38) | 12 (12–14) | 44 (38–49) |
| retain, the CPUs of Postgres, the fake model and the client | 89 (75–92) | 82 (75–95) | 92 (75–95) |
| retain, taken by other virtual machines, all CPUs | 0 (0–0) | 0 (0–0) | 0 (0–0) |

**CPU time per request, ms: median of the rounds (min–max)**

| | python | go | python-2-workers |
|---|---|---|---|
| recall, no date | 34.0 (33.1–34.4) | 10.8 (10.6–10.8) | 33.4 (32.5–35.6) |
| recall, no date: Postgres, for comparison | 43.6 (42.9–43.9) | 34.3 (33.8–34.8) | 43.0 (42.1–44.2) |
| recall, with a date | 38.0 (37.4–39.0) | 13.1 (12.9–13.2) | 38.5 (37.2–39.9) |
| recall, with a date: Postgres, for comparison | 49.7 (48.8–49.7) | 43.5 (42.2–43.8) | 48.7 (47.7–50.4) |
| reflect | 90.2 (88.8–93.6) | 34.2 (33.4–35.6) | 89.1 (86.8–94.5) |
| reflect: Postgres, for comparison | 53.3 (52.4–53.8) | 43.4 (42.3–44.8) | 52.3 (51.5–53.8) |
| retain | 25.2 (25.1–26.0) | 9.4 (9.2–9.6) | 25.1 (24.0–28.2) |
| retain: Postgres, for comparison | 40.4 (39.4–41.4) | 35.0 (34.1–35.7) | 40.9 (38.9–44.5) |
| recall, no date, concurrency 8 | 40.0 (39.2–41.5) | 11.9 (11.7–12.4) | 47.2 (45.4–48.9) |
| recall, no date, concurrency 8: Postgres, for comparison | 58.5 (58.4–59.8) | 48.4 (47.5–48.8) | 59.8 (58.7–60.9) |
| recall, with a date, concurrency 8 | 44.6 (44.2–46.4) | 14.3 (14.2–14.6) | 51.9 (49.1–55.2) |
| recall, with a date, concurrency 8: Postgres, for comparison | 65.2 (64.7–66.4) | 56.7 (55.9–57.8) | 67.3 (64.5–68.8) |
| reflect, concurrency 8 | 100.6 (97.4–104.7) | 38.1 (37.8–39.3) | 132.5 (123.1–136.9) |
| reflect, concurrency 8: Postgres, for comparison | 70.3 (69.3–71.1) | 59.7 (58.2–62.1) | 71.8 (70.2–73.0) |
| retain, concurrency 8 | 25.5 (24.7–26.2) | 9.4 (9.3–9.5) | 32.1 (29.8–34.8) |
| retain, concurrency 8: Postgres, for comparison | 61.2 (59.7–62.5) | 54.6 (52.7–54.7) | 60.7 (59.8–69.5) |
| idle, ms of CPU per second | 3.5 (3.4–3.6) | 2.7 (2.7–2.8) | 6.9 (6.4–8.0) |

**Same work: the answers compared request by request**

| | requests | identical answer | memories in both, of all (mean) | the same, worst request | the same, first 10 (mean) | memories in both with equal scores |
|---|---|---|---|---|---|---|
| python and go: recall, no date | 1200 | 0.2% | 82.5% | 50.2% | 76.4% | 100.0% |
| python and go: recall, with a date | 1200 | 0.0% | 85.2% | 46.3% | 80.5% | 100.0% |
| python and go: reflect | 1200 | 99.2% |  |  |  |  |
| python and python, two rounds: recall, no date | 960 | 0.0% | 81.2% | 54.6% | 83.9% | 100.0% |
| python and python, two rounds: recall, with a date | 960 | 0.0% | 86.3% | 62.9% | 84.7% | 100.0% |
| python and python, two rounds: reflect | 960 | 99.2% |  |  |  |  |
| python and python-2-workers: recall, no date | 1200 | 0.3% | 86.8% | 58.1% | 90.3% | 100.0% |
| python and python-2-workers: recall, with a date | 1200 | 0.0% | 91.1% | 63.3% | 92.0% | 100.0% |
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
