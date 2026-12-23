
2026-12-23T12:51:09Z; hindsight-api-slim 1.3.3 on Python 3.11.18; Go port at `7b5eefa93c7b27dd238e5f5dada20b80e8df3a09`.
AMD EPYC 9V74 80-Core Processor, Docker with 4 CPUs; PostgreSQL 18.7 (Debian 18.7-1.pgdg12+2); 5 rounds.
Bank: 1664 facts and 1122 observations. CPUs of the server: 0,1; of Postgres, the fake model and the client: 2,3. Other running containers: 0. Load average before each round: 2.07, 2.29, 2.86, 2.43, 2.14, 3.08, 2.44, 2.01, 2.66, 2.70, 1.92, 2.64, 2.93, 2.70, 2.90.

**Start to first answer on /health, seconds: median (min–max)**

| | python | go | python-2-workers |
|---|---|---|---|
| seeded database, 12 starts | 3.44 (3.39–3.51) | 0.23 (0.22–0.24) | – |
| empty database, 5 starts | 3.79 (3.75–3.93) | 0.32 (0.32–0.33) | – |

**Memory, MB (10^6 bytes): median of the rounds (min–max)**

| | python | go | python-2-workers |
|---|---|---|---|
| idle after start, RSS, all processes | 361 (361–361) | 119 (118–122) | 875 (874–875) |
| idle after start, RSS, main process | 303 (303–303) | 119 (118–122) | 140 (140–140) |
| idle after start, PSS, all processes | 344 (344–345) | 119 (118–122) | 763 (763–763) |
| after the first recall, RSS, all processes | 415 (415–416) | 121 (120–124) | 930 (929–930) |
| after the first recall, RSS, main process | 355 (355–355) | 121 (120–124) | 140 (140–140) |
| after the first recall, PSS, all processes | 399 (399–399) | 121 (120–124) | 818 (817–818) |
| at the end of the load, RSS, all processes | 458 (457–459) | 163 (161–166) | 1047 (1046–1049) |
| at the end of the load, RSS, main process | 397 (396–398) | 163 (161–166) | 140 (140–140) |
| at the end of the load, PSS, all processes | 441 (441–442) | 163 (161–166) | 926 (925–928) |
| idle after the load, RSS, all processes | 458 (457–459) | 163 (161–166) | 1047 (1046–1049) |
| idle after the load, RSS, main process | 397 (396–398) | 163 (161–166) | 140 (140–140) |
| idle after the load, PSS, all processes | 441 (441–442) | 163 (161–166) | 926 (925–928) |

**Latency, one request at a time, ms**

| | python | go | python-2-workers |
|---|---|---|---|
| recall, no date, p50 of 400 | 64.7 | 41.3 | 64.8 |
| recall, no date, p95 of 400 | 72.8 | 49.4 | 73.2 |
| recall, no date, max of 400 | 78.6 | 61.1 | 78.4 |
| recall, no date, p50 of each round (min–max) | 64.8 (63.8–66.4) | 41.5 (40.4–42.0) | 65.1 (64.0–66.2) |
| recall, with a date, p50 of 400 | 74.3 | 47.5 | 74.3 |
| recall, with a date, p95 of 400 | 88.6 | 59.2 | 90.1 |
| recall, with a date, max of 400 | 98.7 | 65.0 | 101.5 |
| recall, with a date, p50 of each round (min–max) | 74.3 (73.5–75.6) | 47.5 (47.1–48.4) | 74.3 (74.1–74.4) |
| reflect, p50 of 400 | 147.7 | 93.3 | 149.3 |
| reflect, p95 of 400 | 167.0 | 110.0 | 169.4 |
| reflect, max of 400 | 196.1 | 125.0 | 189.9 |
| reflect, p50 of each round (min–max) | 147.3 (146.3–149.4) | 93.3 (92.6–94.0) | 149.0 (147.7–151.6) |
| retain, p50 of 400 | 63.4 | 44.3 | 64.6 |
| retain, p95 of 400 | 83.2 | 52.6 | 77.1 |
| retain, max of 400 | 253.7 | 141.4 | 164.4 |
| retain, p50 of each round (min–max) | 63.0 (62.5–65.3) | 44.1 (43.9–45.2) | 64.4 (63.0–66.0) |
| first recall after a start | 202 (195–203) | 57 (56–59) | 200 (195–200) |

**Concurrency 8: requests per second, median of the rounds (min–max), and latency in ms**

| | python | go | python-2-workers |
|---|---|---|---|
| recall, no date, requests/s | 26 (26–27) | 36 (35–36) | 28 (27–30) |
| recall, no date, p50 | 294.0 | 215.3 | 267.4 |
| recall, no date, p95 | 406.8 | 290.2 | 406.7 |
| recall, with a date, requests/s | 24 (24–25) | 30 (30–31) | 26 (25–27) |
| recall, with a date, p50 | 315.1 | 256.2 | 296.8 |
| recall, with a date, p95 | 425.0 | 338.9 | 425.8 |
| reflect, requests/s | 11 (11–12) | 19 (19–19) | 13 (13–14) |
| reflect, p50 | 716.9 | 419.0 | 601.7 |
| reflect, p95 | 835.1 | 516.8 | 838.7 |
| retain, requests/s | 27 (25–29) | 33 (31–34) | 29 (28–29) |
| retain, p50 | 280.6 | 240.7 | 275.2 |
| retain, p95 | 404.4 | 299.5 | 369.9 |

**How busy the CPUs were at concurrency 8, %: median of the rounds (min–max)**

| | python | go | python-2-workers |
|---|---|---|---|
| recall, no date, the server's CPUs | 53 (50–55) | 31 (30–32) | 66 (64–67) |
| recall, no date, the CPUs of Postgres, the fake model and the client | 82 (80–84) | 100 (99–100) | 90 (86–93) |
| recall, no date, taken by other virtual machines, all CPUs | 0 (0–0) | 0 (0–0) | 0 (0–0) |
| recall, with a date, the server's CPUs | 55 (53–56) | 33 (33–35) | 67 (65–67) |
| recall, with a date, the CPUs of Postgres, the fake model and the client | 84 (84–87) | 99 (99–100) | 92 (89–94) |
| recall, with a date, taken by other virtual machines, all CPUs | 0 (0–0) | 0 (0–0) | 0 (0–0) |
| reflect, the server's CPUs | 56 (54–56) | 52 (52–53) | 85 (82–86) |
| reflect, the CPUs of Postgres, the fake model and the client | 57 (55–59) | 98 (96–98) | 70 (68–73) |
| reflect, taken by other virtual machines, all CPUs | 0 (0–0) | 0 (0–0) | 0 (0–0) |
| retain, the server's CPUs | 36 (32–37) | 16 (15–18) | 45 (44–47) |
| retain, the CPUs of Postgres, the fake model and the client | 91 (81–93) | 99 (96–99) | 97 (96–97) |
| retain, taken by other virtual machines, all CPUs | 0 (0–0) | 0 (0–0) | 0 (0–0) |

**CPU time per request, ms: median of the rounds (min–max)**

| | python | go | python-2-workers |
|---|---|---|---|
| recall, no date | 32.6 (32.0–33.7) | 15.5 (15.4–15.6) | 33.0 (32.7–34.0) |
| recall, no date: Postgres, for comparison | 42.7 (42.3–43.6) | 39.7 (39.2–40.1) | 42.7 (42.3–43.9) |
| recall, with a date | 36.7 (36.6–37.2) | 19.3 (19.1–19.6) | 37.7 (37.0–37.9) |
| recall, with a date: Postgres, for comparison | 49.1 (48.5–49.9) | 48.8 (48.5–49.7) | 49.4 (49.0–49.9) |
| reflect | 86.9 (86.0–88.9) | 47.2 (46.9–48.4) | 89.2 (87.3–91.8) |
| reflect: Postgres, for comparison | 52.7 (52.0–53.5) | 48.0 (47.8–48.5) | 52.9 (52.4–53.2) |
| retain | 24.0 (23.7–25.0) | 10.1 (9.8–10.2) | 24.7 (24.2–25.5) |
| retain: Postgres, for comparison | 40.5 (40.1–41.1) | 36.4 (35.7–36.7) | 41.3 (39.8–42.5) |
| recall, no date, concurrency 8 | 39.0 (38.0–39.3) | 17.3 (17.0–17.4) | 45.1 (44.2–46.5) |
| recall, no date, concurrency 8: Postgres, for comparison | 57.6 (57.4–57.8) | 51.8 (51.3–52.1) | 58.6 (58.4–59.9) |
| recall, with a date, concurrency 8 | 43.6 (42.9–44.1) | 21.4 (21.3–21.6) | 50.2 (49.7–50.9) |
| recall, with a date, concurrency 8: Postgres, for comparison | 65.6 (65.1–66.0) | 61.9 (61.4–62.5) | 66.9 (65.8–67.5) |
| reflect, concurrency 8 | 97.2 (94.2–100.5) | 53.3 (53.3–53.6) | 124.6 (124.2–129.8) |
| reflect, concurrency 8: Postgres, for comparison | 70.7 (69.6–71.5) | 66.4 (66.1–66.8) | 72.0 (71.4–72.7) |
| retain, concurrency 8 | 24.6 (23.3–25.4) | 10.0 (9.9–10.1) | 31.1 (30.9–31.3) |
| retain, concurrency 8: Postgres, for comparison | 60.7 (60.0–61.7) | 55.6 (54.3–57.0) | 62.4 (61.8–64.9) |
| idle, ms of CPU per second | 3.3 (3.3–3.5) | 2.6 (2.6–2.7) | 6.9 (6.8–7.0) |

**Same work: the answers compared request by request**

| | requests | identical answer | memories in both, of all (mean) | the same, worst request | the same, first 10 (mean) | memories in both with equal scores |
|---|---|---|---|---|---|---|
| python and go: recall, no date | 1200 | 0.0% | 77.7% | 49.8% | 71.3% | 100.0% |
| python and go: recall, with a date | 1200 | 0.0% | 82.2% | 54.2% | 77.1% | 100.0% |
| python and go: reflect | 1200 | 99.2% |  |  |  |  |
| python and python, two rounds: recall, no date | 960 | 0.4% | 87.1% | 64.5% | 94.6% | 100.0% |
| python and python, two rounds: recall, with a date | 960 | 0.0% | 92.4% | 61.2% | 96.9% | 100.0% |
| python and python, two rounds: reflect | 960 | 99.2% |  |  |  |  |
| python and python-2-workers: recall, no date | 1200 | 0.1% | 83.1% | 51.9% | 87.2% | 100.0% |
| python and python-2-workers: recall, with a date | 1200 | 0.0% | 88.0% | 62.9% | 89.0% | 100.0% |
| python and python-2-workers: reflect | 1200 | 99.2% |  |  |  |  |

**On disk**

| | MB (10^6 bytes) |
|---|---|
| go binary | 70.1 |
| go measured image files | 130.0 |
| go published image compressed | 29.8 |
| go published image files | 66.0 |
| python measured image files | 1355.6 |
| python published full image compressed | 1978.4 |
| python published slim image compressed | 526.3 |
| python published slim image files | 1308.9 |
| python venv | 1185.6 |

Failed requests: map[go:0 python:0 python-2-workers:0]. No sample is dropped except the warm-up requests and the first start of each server; all are in `raw.json`.
