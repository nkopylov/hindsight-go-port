
2026-12-24T17:14:23Z; hindsight-api-slim 1.3.3 on Python 3.11.18; Go port at `415f6d69b0bd35b685da3a1414a8ff0764759f4a`.
AMD EPYC 9V45 96-Core Processor, Docker with 4 CPUs; PostgreSQL 18.7 (Debian 18.7-1.pgdg12+2); 5 rounds.
Bank: 1664 facts and 1123 observations. CPUs of the server: 0,1; of Postgres, the fake model and the client: 2,3. Other running containers: 0. Load average before each round: 1.87, 1.85, 3.03, 2.24, 2.24, 3.25, 2.62, 1.93, 2.57, 2.40, 2.36, 2.24, 2.81, 2.04, 2.59.

**Start to first answer on /health, seconds: median (min–max)**

| | python | go | python-2-workers |
|---|---|---|---|
| seeded database, 12 starts | 3.35 (3.25–3.43) | 0.12 (0.12–0.13) | – |
| empty database, 5 starts | 3.60 (3.58–3.71) | 0.20 (0.20–0.21) | – |

**Memory, MB (10^6 bytes): median of the rounds (min–max)**

| | python | go | python-2-workers |
|---|---|---|---|
| idle after start, RSS, all processes | 361 (360–362) | 95 (93–97) | 874 (873–875) |
| idle after start, RSS, main process | 303 (303–304) | 95 (93–97) | 140 (140–140) |
| idle after start, PSS, all processes | 345 (344–345) | 95 (93–97) | 763 (762–763) |
| after the first recall, RSS, all processes | 415 (415–416) | 98 (97–99) | 929 (927–930) |
| after the first recall, RSS, main process | 355 (355–356) | 98 (97–99) | 140 (140–140) |
| after the first recall, PSS, all processes | 399 (398–399) | 98 (97–99) | 818 (816–818) |
| at the end of the load, RSS, all processes | 458 (455–460) | 142 (140–142) | 1045 (1044–1046) |
| at the end of the load, RSS, main process | 397 (395–400) | 142 (140–142) | 140 (140–140) |
| at the end of the load, PSS, all processes | 441 (439–443) | 142 (140–142) | 925 (924–926) |
| idle after the load, RSS, all processes | 458 (455–460) | 142 (140–142) | 1045 (1044–1046) |
| idle after the load, RSS, main process | 397 (395–400) | 142 (140–142) | 140 (140–140) |
| idle after the load, PSS, all processes | 441 (439–443) | 142 (140–142) | 925 (924–926) |

**Latency, one request at a time, ms**

| | python | go | python-2-workers |
|---|---|---|---|
| recall, no date, p50 of 400 | 50.0 | 30.1 | 50.9 |
| recall, no date, p95 of 400 | 57.1 | 36.9 | 58.5 |
| recall, no date, max of 400 | 80.1 | 51.4 | 84.9 |
| recall, no date, p50 of each round (min–max) | 49.9 (48.8–53.9) | 29.9 (29.4–31.8) | 50.6 (49.5–53.7) |
| recall, with a date, p50 of 400 | 57.9 | 34.5 | 57.2 |
| recall, with a date, p95 of 400 | 70.8 | 44.0 | 69.2 |
| recall, with a date, max of 400 | 92.8 | 65.0 | 95.8 |
| recall, with a date, p50 of each round (min–max) | 58.5 (56.0–58.8) | 34.0 (33.3–37.4) | 57.6 (56.4–58.5) |
| reflect, p50 of 400 | 116.3 | 64.4 | 113.9 |
| reflect, p95 of 400 | 142.8 | 78.8 | 135.3 |
| reflect, max of 400 | 204.6 | 97.0 | 157.5 |
| reflect, p50 of each round (min–max) | 114.7 (113.6–121.0) | 65.2 (63.1–65.6) | 113.3 (109.0–119.5) |
| retain, p50 of 400 | 52.4 | 33.0 | 50.9 |
| retain, p95 of 400 | 64.9 | 38.7 | 63.4 |
| retain, max of 400 | 124.5 | 60.4 | 78.0 |
| retain, p50 of each round (min–max) | 52.6 (48.8–57.7) | 32.5 (31.8–35.5) | 50.2 (49.4–53.8) |
| first recall after a start | 167 (162–184) | 44 (42–50) | 170 (169–190) |

**Concurrency 8: requests per second, median of the rounds (min–max), and latency in ms**

| | python | go | python-2-workers |
|---|---|---|---|
| recall, no date, requests/s | 32 (28–33) | 48 (47–50) | 35 (33–36) |
| recall, no date, p50 | 251.7 | 159.0 | 221.1 |
| recall, no date, p95 | 345.5 | 218.7 | 323.0 |
| recall, with a date, requests/s | 30 (28–32) | 42 (41–44) | 33 (32–33) |
| recall, with a date, p50 | 261.1 | 183.1 | 234.5 |
| recall, with a date, p95 | 354.3 | 258.4 | 329.2 |
| reflect, requests/s | 13 (11–14) | 28 (27–29) | 16 (15–17) |
| reflect, p50 | 593.8 | 282.8 | 486.6 |
| reflect, p95 | 746.4 | 362.0 | 685.0 |
| retain, requests/s | 31 (30–36) | 41 (40–44) | 34 (31–36) |
| retain, p50 | 239.8 | 188.4 | 229.4 |
| retain, p95 | 335.3 | 249.9 | 329.9 |

**How busy the CPUs were at concurrency 8, %: median of the rounds (min–max)**

| | python | go | python-2-workers |
|---|---|---|---|
| recall, no date, the server's CPUs | 50 (48–50) | 29 (28–29) | 68 (64–69) |
| recall, no date, the CPUs of Postgres, the fake model and the client | 76 (73–81) | 100 (100–100) | 88 (86–90) |
| recall, no date, taken by other virtual machines, all CPUs | 0 (0–0) | 0 (0–0) | 0 (0–0) |
| recall, with a date, the server's CPUs | 53 (53–54) | 31 (30–32) | 70 (68–71) |
| recall, with a date, the CPUs of Postgres, the fake model and the client | 80 (77–84) | 100 (99–100) | 91 (91–92) |
| recall, with a date, taken by other virtual machines, all CPUs | 0 (0–0) | 0 (0–0) | 0 (0–0) |
| reflect, the server's CPUs | 53 (53–54) | 50 (50–50) | 87 (83–88) |
| reflect, the CPUs of Postgres, the fake model and the client | 51 (46–52) | 98 (97–98) | 64 (64–67) |
| reflect, taken by other virtual machines, all CPUs | 0 (0–0) | 0 (0–0) | 0 (0–0) |
| retain, the server's CPUs | 38 (35–41) | 15 (15–15) | 50 (47–52) |
| retain, the CPUs of Postgres, the fake model and the client | 89 (86–92) | 98 (98–99) | 95 (94–97) |
| retain, taken by other virtual machines, all CPUs | 0 (0–0) | 0 (0–0) | 0 (0–0) |

**CPU time per request, ms: median of the rounds (min–max)**

| | python | go | python-2-workers |
|---|---|---|---|
| recall, no date | 24.9 (24.6–28.3) | 10.4 (10.0–10.8) | 26.2 (25.2–28.3) |
| recall, no date: Postgres, for comparison | 33.7 (32.5–35.0) | 27.5 (27.0–29.9) | 34.1 (32.8–35.4) |
| recall, with a date | 28.9 (27.6–30.4) | 12.5 (12.4–13.7) | 28.9 (27.9–29.9) |
| recall, with a date: Postgres, for comparison | 38.9 (37.8–39.7) | 33.8 (33.0–37.0) | 38.5 (38.0–39.5) |
| reflect | 70.0 (69.6–77.9) | 30.6 (29.7–31.3) | 68.4 (65.4–73.6) |
| reflect: Postgres, for comparison | 42.2 (42.0–43.0) | 35.3 (33.8–35.8) | 42.1 (41.2–43.5) |
| retain | 21.6 (19.6–23.7) | 7.1 (6.9–7.4) | 20.4 (19.6–21.5) |
| retain: Postgres, for comparison | 32.4 (30.5–36.0) | 27.0 (26.3–29.1) | 31.0 (30.7–34.6) |
| recall, no date, concurrency 8 | 29.9 (29.3–34.6) | 11.5 (11.1–11.9) | 37.9 (36.4–39.5) |
| recall, no date, concurrency 8: Postgres, for comparison | 45.2 (43.3–47.8) | 37.9 (36.4–38.9) | 46.8 (46.2–48.8) |
| recall, with a date, concurrency 8 | 34.5 (33.3–37.6) | 14.2 (13.7–14.5) | 41.6 (39.6–42.4) |
| recall, with a date, concurrency 8: Postgres, for comparison | 50.1 (49.5–51.8) | 44.2 (42.2–45.0) | 52.0 (51.0–53.1) |
| reflect, concurrency 8 | 78.1 (74.4–91.8) | 34.8 (33.4–36.0) | 103.5 (99.3–115.1) |
| reflect, concurrency 8: Postgres, for comparison | 54.3 (53.4–57.5) | 45.9 (45.2–48.1) | 56.5 (55.0–60.3) |
| retain, concurrency 8 | 22.0 (20.5–24.2) | 7.4 (7.1–7.6) | 27.5 (25.1–30.9) |
| retain, concurrency 8: Postgres, for comparison | 51.0 (47.2–54.4) | 45.0 (42.3–46.4) | 53.6 (49.6–57.3) |
| idle, ms of CPU per second | 3.2 (2.9–3.6) | 2.3 (2.2–2.3) | 6.3 (5.6–7.5) |

**Same work: the answers compared request by request**

| | requests | identical answer | memories in both, of all (mean) | the same, worst request | the same, first 10 (mean) | memories in both with equal scores |
|---|---|---|---|---|---|---|
| python and go: recall, no date | 1200 | 0.2% | 83.3% | 51.3% | 74.5% | 100.0% |
| python and go: recall, with a date | 1200 | 0.0% | 86.1% | 51.3% | 81.2% | 100.0% |
| python and go: reflect | 1200 | 99.2% |  |  |  |  |
| python and python, two rounds: recall, no date | 960 | 0.1% | 84.1% | 53.5% | 86.3% | 100.0% |
| python and python, two rounds: recall, with a date | 960 | 0.0% | 88.4% | 60.0% | 88.3% | 100.0% |
| python and python, two rounds: reflect | 960 | 99.2% |  |  |  |  |
| python and python-2-workers: recall, no date | 1200 | 0.2% | 84.6% | 53.1% | 87.7% | 100.0% |
| python and python-2-workers: recall, with a date | 1200 | 0.0% | 89.3% | 59.4% | 89.9% | 100.0% |
| python and python-2-workers: reflect | 1200 | 99.2% |  |  |  |  |

**On disk**

| | MB (10^6 bytes) |
|---|---|
| go binary | 68.1 |
| go measured image files | 139.2 |
| go published image compressed | 56.9 |
| go published image files | 123.4 |
| python measured image files | 1355.6 |
| python published full image compressed | 1978.4 |
| python published slim image compressed | 526.3 |
| python published slim image files | 1308.9 |
| python venv | 1185.6 |

Failed requests: map[go:0 python:0 python-2-workers:0]. No sample is dropped except the warm-up requests and the first start of each server; all are in `raw.json`.
