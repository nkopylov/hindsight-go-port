
2026-12-27T11:33:35Z; hindsight-api-slim 1.4.1 on Python 3.11.18; Go port at `94d5bf9ddd4fb4348a0ecb179a9c4885f9b09da2`.
AMD EPYC 9V74 80-Core Processor, Docker with 4 CPUs; PostgreSQL 18.7 (Debian 18.7-1.pgdg12+2); 5 rounds.
Bank: 1664 facts and 1120 observations. CPUs of the server: 0,1; of Postgres, the fake model and the client: 2,3. Other running containers: 0. Load average before each round: 1.34, 2.21, 2.73, 2.61, 1.51, 2.72, 2.34, 2.29, 2.79, 2.55, 1.76, 2.64, 2.49, 2.33, 2.61.

**Start to first answer on /health, seconds: median (min–max)**

| | python | go | python-2-workers |
|---|---|---|---|
| seeded database, 12 starts | 3.40 (3.38–3.44) | 0.14 (0.13–0.14) | – |
| empty database, 5 starts | 3.76 (3.73–3.78) | 0.24 (0.23–0.32) | – |

**Memory, MB (10^6 bytes): median of the rounds (min–max)**

| | python | go | python-2-workers |
|---|---|---|---|
| idle after start, RSS, all processes | 361 (361–362) | 83 (83–84) | 875 (875–876) |
| idle after start, RSS, main process | 303 (303–303) | 83 (83–84) | 141 (140–141) |
| idle after start, PSS, all processes | 345 (344–345) | 83 (83–84) | 764 (763–764) |
| after the first recall, RSS, all processes | 416 (415–416) | 90 (88–90) | 930 (930–931) |
| after the first recall, RSS, main process | 356 (355–356) | 90 (88–90) | 141 (140–141) |
| after the first recall, PSS, all processes | 399 (399–400) | 90 (88–90) | 818 (817–819) |
| at the end of the load, RSS, all processes | 457 (456–459) | 135 (134–138) | 1044 (1043–1046) |
| at the end of the load, RSS, main process | 396 (396–398) | 135 (134–138) | 141 (140–141) |
| at the end of the load, PSS, all processes | 440 (439–443) | 135 (134–138) | 924 (923–925) |
| idle after the load, RSS, all processes | 457 (456–459) | 135 (134–138) | 1044 (1043–1046) |
| idle after the load, RSS, main process | 396 (396–398) | 135 (134–138) | 141 (140–141) |
| idle after the load, PSS, all processes | 440 (439–443) | 135 (134–138) | 924 (923–925) |

**Latency, one request at a time, ms**

| | python | go | python-2-workers |
|---|---|---|---|
| recall, no date, p50 of 400 | 63.4 | 30.1 | 63.4 |
| recall, no date, p95 of 400 | 70.8 | 37.5 | 72.6 |
| recall, no date, max of 400 | 76.5 | 41.5 | 78.1 |
| recall, no date, p50 of each round (min–max) | 63.6 (63.1–64.2) | 30.3 (29.5–31.0) | 63.6 (63.3–63.8) |
| recall, with a date, p50 of 400 | 72.8 | 33.3 | 72.5 |
| recall, with a date, p95 of 400 | 86.7 | 45.5 | 87.7 |
| recall, with a date, max of 400 | 95.7 | 51.1 | 108.8 |
| recall, with a date, p50 of each round (min–max) | 72.5 (72.2–73.7) | 33.7 (32.8–33.8) | 72.5 (72.4–72.6) |
| reflect, p50 of 400 | 142.6 | 76.8 | 143.7 |
| reflect, p95 of 400 | 159.6 | 93.5 | 163.3 |
| reflect, max of 400 | 183.9 | 103.9 | 173.6 |
| reflect, p50 of each round (min–max) | 142.9 (140.9–143.6) | 77.0 (75.7–78.2) | 143.9 (141.8–144.4) |
| retain, p50 of 400 | 62.5 | 39.5 | 62.4 |
| retain, p95 of 400 | 129.9 | 119.1 | 152.7 |
| retain, max of 400 | 229.1 | 445.5 | 443.2 |
| retain, p50 of each round (min–max) | 62.6 (61.3–75.9) | 39.7 (39.0–40.4) | 61.7 (61.2–65.1) |
| first recall after a start | 197 (194–200) | 51 (49–52) | 201 (195–202) |

**Concurrency 8: requests per second, median of the rounds (min–max), and latency in ms**

| | python | go | python-2-workers |
|---|---|---|---|
| recall, no date, requests/s | 27 (26–28) | 40 (40–40) | 29 (28–30) |
| recall, no date, p50 | 289.4 | 192.8 | 257.3 |
| recall, no date, p95 | 393.5 | 272.9 | 393.5 |
| recall, with a date, requests/s | 25 (25–26) | 36 (36–36) | 26 (26–27) |
| recall, with a date, p50 | 304.4 | 214.4 | 294.6 |
| recall, with a date, p95 | 413.9 | 296.7 | 411.2 |
| reflect, requests/s | 12 (11–12) | 22 (22–22) | 13 (13–14) |
| reflect, p50 | 693.3 | 358.0 | 608.2 |
| reflect, p95 | 796.1 | 454.2 | 815.6 |
| retain, requests/s | 28 (26–29) | 34 (27–37) | 27 (24–29) |
| retain, p50 | 276.0 | 226.1 | 282.6 |
| retain, p95 | 412.1 | 438.8 | 464.7 |

**How busy the CPUs were at concurrency 8, %: median of the rounds (min–max)**

| | python | go | python-2-workers |
|---|---|---|---|
| recall, no date, the server's CPUs | 53 (50–56) | 24 (23–24) | 64 (61–69) |
| recall, no date, the CPUs of Postgres, the fake model and the client | 82 (80–86) | 100 (100–100) | 90 (86–94) |
| recall, no date, taken by other virtual machines, all CPUs | 0 (0–0) | 0 (0–0) | 0 (0–0) |
| recall, with a date, the server's CPUs | 56 (55–56) | 26 (25–28) | 67 (64–67) |
| recall, with a date, the CPUs of Postgres, the fake model and the client | 86 (86–88) | 100 (100–100) | 91 (90–91) |
| recall, with a date, taken by other virtual machines, all CPUs | 0 (0–0) | 0 (0–0) | 0 (0–0) |
| reflect, the server's CPUs | 55 (55–56) | 43 (42–43) | 82 (76–86) |
| reflect, the CPUs of Postgres, the fake model and the client | 56 (55–57) | 99 (99–99) | 68 (64–70) |
| reflect, taken by other virtual machines, all CPUs | 0 (0–0) | 0 (0–0) | 0 (0–0) |
| retain, the server's CPUs | 35 (31–37) | 14 (12–16) | 42 (37–47) |
| retain, the CPUs of Postgres, the fake model and the client | 88 (81–92) | 91 (73–98) | 90 (75–97) |
| retain, taken by other virtual machines, all CPUs | 0 (0–0) | 0 (0–0) | 0 (0–0) |

**CPU time per request, ms: median of the rounds (min–max)**

| | python | go | python-2-workers |
|---|---|---|---|
| recall, no date | 32.1 (31.8–32.5) | 10.8 (10.6–10.8) | 32.5 (32.2–32.9) |
| recall, no date: Postgres, for comparison | 41.7 (41.1–42.1) | 43.0 (42.8–43.1) | 41.7 (41.5–42.8) |
| recall, with a date | 36.6 (36.5–37.5) | 13.0 (12.9–13.0) | 37.1 (36.5–37.5) |
| recall, with a date: Postgres, for comparison | 47.7 (47.5–47.9) | 52.0 (51.4–52.8) | 48.0 (47.4–48.6) |
| reflect | 85.2 (84.4–85.3) | 33.4 (32.9–33.8) | 85.9 (85.4–86.8) |
| reflect: Postgres, for comparison | 51.3 (51.0–52.0) | 42.4 (41.2–42.8) | 51.8 (51.5–52.5) |
| retain | 24.0 (23.4–24.3) | 8.7 (8.6–8.9) | 24.3 (24.2–25.2) |
| retain: Postgres, for comparison | 38.7 (38.5–39.2) | 31.8 (31.2–32.4) | 40.1 (38.3–40.8) |
| recall, no date, concurrency 8 | 37.5 (37.1–38.5) | 11.6 (11.5–11.7) | 43.8 (42.6–44.4) |
| recall, no date, concurrency 8: Postgres, for comparison | 57.0 (56.0–57.1) | 45.9 (45.7–46.5) | 57.4 (56.6–58.4) |
| recall, with a date, concurrency 8 | 42.7 (42.4–43.5) | 13.9 (13.8–14.1) | 49.0 (47.2–49.6) |
| recall, with a date, concurrency 8: Postgres, for comparison | 64.2 (63.7–64.6) | 51.5 (51.1–52.1) | 64.8 (64.5–65.0) |
| reflect, concurrency 8 | 94.4 (93.4–95.1) | 37.2 (37.0–37.4) | 120.6 (116.4–123.8) |
| reflect, concurrency 8: Postgres, for comparison | 68.7 (68.5–68.9) | 58.3 (57.2–58.8) | 70.2 (68.3–70.9) |
| retain, concurrency 8 | 23.3 (23.2–24.1) | 8.9 (8.8–9.0) | 30.2 (28.7–30.5) |
| retain, concurrency 8: Postgres, for comparison | 58.6 (57.6–59.2) | 49.0 (48.4–49.2) | 60.0 (59.1–61.3) |
| idle, ms of CPU per second | 3.1 (3.0–3.1) | 2.7 (2.6–2.8) | 6.6 (6.5–7.1) |

**Same work: the answers compared request by request**

| | requests | identical answer | memories in both, of all (mean) | the same, worst request | the same, first 10 (mean) | memories in both with equal scores |
|---|---|---|---|---|---|---|
| python and go: recall, no date | 1200 | 0.1% | 80.3% | 50.3% | 72.4% | 100.0% |
| python and go: recall, with a date | 1200 | 0.0% | 84.3% | 50.6% | 77.9% | 100.0% |
| python and go: reflect | 1200 | 99.2% |  |  |  |  |
| python and python, two rounds: recall, no date | 960 | 0.2% | 84.9% | 56.2% | 88.8% | 100.0% |
| python and python, two rounds: recall, with a date | 960 | 0.0% | 89.5% | 62.8% | 90.5% | 100.0% |
| python and python, two rounds: reflect | 960 | 99.2% |  |  |  |  |
| python and python-2-workers: recall, no date | 1200 | 0.3% | 86.6% | 55.9% | 90.8% | 100.0% |
| python and python-2-workers: recall, with a date | 1200 | 0.0% | 90.9% | 62.2% | 92.8% | 100.0% |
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
