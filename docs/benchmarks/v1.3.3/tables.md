
2026-12-21T14:17:58Z; hindsight-api-slim 1.3.3 on Python 3.11.18; Go port at `702574f01a50fa5eb7627f469d4472d68c82985a`.
AMD EPYC 9V45 96-Core Processor, Docker with 4 CPUs; PostgreSQL 18.7 (Debian 18.7-1.pgdg12+2); 5 rounds.
Bank: 1664 facts and 1120 observations. CPUs of the server: 0,1; of Postgres, the fake model and the client: 2,3. Other running containers: 0. Load average before each round: 1.36, 1.25, 2.40, 2.53, 2.12, 2.87, 2.27, 1.83, 2.72, 2.43, 2.14, 2.89, 2.93, 2.63, 2.78.

**Start to first answer on /health, seconds: median (min–max)**

| | python | go | python-2-workers |
|---|---|---|---|
| seeded database, 12 starts | 3.09 (2.94–3.45) | 1.15 (1.09–1.22) | – |
| empty database, 5 starts | 3.33 (3.30–3.45) | 1.22 (1.22–1.28) | – |

**Memory, MB (10^6 bytes): median of the rounds (min–max)**

| | python | go | python-2-workers |
|---|---|---|---|
| idle after start, RSS, all processes | 361 (360–361) | 145 (136–156) | 875 (874–875) |
| idle after start, RSS, main process | 303 (303–303) | 145 (136–156) | 140 (140–140) |
| idle after start, PSS, all processes | 344 (344–345) | 145 (136–156) | 763 (762–763) |
| after the first recall, RSS, all processes | 415 (415–416) | 146 (142–161) | 929 (928–930) |
| after the first recall, RSS, main process | 355 (355–356) | 146 (142–161) | 140 (140–140) |
| after the first recall, PSS, all processes | 399 (398–399) | 146 (142–161) | 817 (817–818) |
| at the end of the load, RSS, all processes | 461 (460–461) | 190 (189–192) | 1049 (1048–1049) |
| at the end of the load, RSS, main process | 400 (400–401) | 190 (189–192) | 140 (140–140) |
| at the end of the load, PSS, all processes | 444 (443–445) | 190 (189–192) | 928 (927–928) |
| idle after the load, RSS, all processes | 461 (460–461) | 190 (189–192) | 1049 (1048–1049) |
| idle after the load, RSS, main process | 400 (400–401) | 190 (189–192) | 140 (140–140) |
| idle after the load, PSS, all processes | 444 (443–445) | 190 (189–192) | 928 (927–928) |

**Latency, one request at a time, ms**

| | python | go | python-2-workers |
|---|---|---|---|
| recall, no date, p50 of 400 | 51.7 | 38.5 | 49.4 |
| recall, no date, p95 of 400 | 59.4 | 46.6 | 58.2 |
| recall, no date, max of 400 | 78.1 | 60.9 | 101.2 |
| recall, no date, p50 of each round (min–max) | 52.0 (47.4–55.9) | 38.7 (37.6–39.4) | 49.2 (46.4–52.5) |
| recall, with a date, p50 of 400 | 58.5 | 44.9 | 58.0 |
| recall, with a date, p95 of 400 | 71.6 | 57.3 | 71.3 |
| recall, with a date, max of 400 | 94.9 | 70.5 | 93.7 |
| recall, with a date, p50 of each round (min–max) | 59.4 (52.7–61.7) | 45.4 (43.1–47.3) | 59.5 (54.2–61.1) |
| reflect, p50 of 400 | 116.1 | 80.9 | 116.7 |
| reflect, p95 of 400 | 139.2 | 97.1 | 141.2 |
| reflect, max of 400 | 196.0 | 151.0 | 191.0 |
| reflect, p50 of each round (min–max) | 116.9 (105.3–120.5) | 81.1 (78.0–84.7) | 118.1 (108.3–122.3) |
| retain, p50 of 400 | 50.6 | 35.8 | 53.4 |
| retain, p95 of 400 | 66.1 | 44.1 | 67.8 |
| retain, max of 400 | 120.0 | 132.5 | 94.6 |
| retain, p50 of each round (min–max) | 50.1 (48.0–53.9) | 35.2 (34.1–40.1) | 53.9 (47.6–56.0) |
| first recall after a start | 174 (155–191) | 52 (50–56) | 167 (162–174) |

**Concurrency 8: requests per second, median of the rounds (min–max), and latency in ms**

| | python | go | python-2-workers |
|---|---|---|---|
| recall, no date, requests/s | 32 (31–35) | 39 (38–40) | 35 (34–38) |
| recall, no date, p50 | 244.1 | 201.2 | 211.5 |
| recall, no date, p95 | 335.8 | 266.3 | 308.9 |
| recall, with a date, requests/s | 30 (29–32) | 34 (33–35) | 33 (32–35) |
| recall, with a date, p50 | 260.7 | 227.8 | 235.6 |
| recall, with a date, p95 | 347.7 | 302.6 | 329.1 |
| reflect, requests/s | 14 (13–15) | 22 (21–23) | 16 (15–17) |
| reflect, p50 | 579.6 | 363.4 | 494.0 |
| reflect, p95 | 716.5 | 455.0 | 663.2 |
| retain, requests/s | 33 (32–36) | 40 (37–41) | 33 (32–36) |
| retain, p50 | 229.5 | 203.8 | 231.0 |
| retain, p95 | 321.1 | 264.2 | 318.0 |

**How busy the CPUs were at concurrency 8, %: median of the rounds (min–max)**

| | python | go | python-2-workers |
|---|---|---|---|
| recall, no date, the server's CPUs | 49 (48–50) | 31 (31–33) | 67 (62–68) |
| recall, no date, the CPUs of Postgres, the fake model and the client | 78 (77–82) | 99 (99–99) | 90 (87–91) |
| recall, no date, taken by other virtual machines, all CPUs | 0 (0–0) | 0 (0–0) | 0 (0–0) |
| recall, with a date, the server's CPUs | 52 (50–54) | 33 (32–34) | 69 (66–70) |
| recall, with a date, the CPUs of Postgres, the fake model and the client | 81 (80–84) | 99 (99–99) | 91 (90–94) |
| recall, with a date, taken by other virtual machines, all CPUs | 0 (0–0) | 0 (0–0) | 0 (0–0) |
| reflect, the server's CPUs | 53 (52–54) | 52 (51–52) | 85 (82–87) |
| reflect, the CPUs of Postgres, the fake model and the client | 55 (52–57) | 96 (95–97) | 68 (67–70) |
| reflect, taken by other virtual machines, all CPUs | 0 (0–0) | 0 (0–0) | 0 (0–0) |
| retain, the server's CPUs | 36 (36–38) | 15 (15–16) | 47 (47–50) |
| retain, the CPUs of Postgres, the fake model and the client | 91 (85–92) | 100 (99–100) | 97 (96–97) |
| retain, taken by other virtual machines, all CPUs | 0 (0–0) | 0 (0–0) | 0 (0–0) |

**CPU time per request, ms: median of the rounds (min–max)**

| | python | go | python-2-workers |
|---|---|---|---|
| recall, no date | 25.9 (23.2–28.7) | 14.4 (14.1–15.0) | 24.7 (22.8–27.1) |
| recall, no date: Postgres, for comparison | 35.0 (32.2–36.5) | 35.7 (34.6–36.3) | 33.3 (31.3–36.0) |
| recall, with a date | 29.2 (26.2–30.8) | 16.9 (16.3–17.6) | 29.7 (26.5–30.9) |
| recall, with a date: Postgres, for comparison | 39.7 (35.9–41.0) | 40.0 (38.5–42.4) | 39.8 (36.5–41.3) |
| reflect | 69.4 (62.3–72.1) | 40.3 (38.9–42.0) | 70.4 (64.1–75.3) |
| reflect: Postgres, for comparison | 43.5 (39.8–44.1) | 44.0 (40.9–45.2) | 43.9 (41.0–44.8) |
| retain | 19.8 (18.7–21.5) | 7.9 (7.7–8.4) | 21.7 (18.6–22.4) |
| retain: Postgres, for comparison | 31.9 (30.4–35.3) | 29.1 (28.7–32.6) | 34.9 (30.5–36.1) |
| recall, no date, concurrency 8 | 29.8 (27.9–32.3) | 16.1 (15.6–16.6) | 35.1 (33.1–39.3) |
| recall, no date, concurrency 8: Postgres, for comparison | 45.8 (43.4–46.7) | 47.8 (46.7–48.7) | 46.3 (43.4–48.9) |
| recall, with a date, concurrency 8 | 33.8 (31.3–36.9) | 19.0 (18.5–19.6) | 41.6 (38.9–43.1) |
| recall, with a date, concurrency 8: Postgres, for comparison | 52.3 (47.7–52.5) | 55.0 (52.7–56.7) | 52.0 (50.9–53.7) |
| reflect, concurrency 8 | 75.3 (72.1–83.2) | 46.0 (44.2–47.7) | 103.1 (97.2–112.4) |
| reflect, concurrency 8: Postgres, for comparison | 54.4 (53.6–58.1) | 60.4 (58.2–62.5) | 57.6 (54.6–59.6) |
| retain, concurrency 8 | 20.6 (20.0–22.2) | 8.2 (7.7–8.6) | 27.7 (25.5–28.9) |
| retain, concurrency 8: Postgres, for comparison | 50.2 (47.3–51.6) | 46.4 (45.2–50.3) | 54.3 (49.7–57.0) |
| idle, ms of CPU per second | 2.4 (1.2–3.4) | 2.4 (2.0–2.4) | 5.4 (3.1–6.5) |

**Same work: the answers compared request by request**

| | requests | identical answer | memories in both, of all (mean) | the same, worst request | the same, first 10 (mean) | memories in both with equal scores |
|---|---|---|---|---|---|---|
| python and go: recall, no date | 1200 | 0.1% | 79.7% | 49.4% | 71.1% | 100.0% |
| python and go: recall, with a date | 1200 | 0.0% | 83.3% | 46.8% | 79.4% | 100.0% |
| python and go: reflect | 1200 | 99.2% |  |  |  |  |
| python and python, two rounds: recall, no date | 960 | 0.2% | 84.3% | 54.2% | 88.3% | 100.0% |
| python and python, two rounds: recall, with a date | 960 | 0.0% | 89.1% | 62.2% | 90.2% | 100.0% |
| python and python, two rounds: reflect | 960 | 99.2% |  |  |  |  |
| python and python-2-workers: recall, no date | 1200 | 0.2% | 84.0% | 53.6% | 88.1% | 100.0% |
| python and python-2-workers: recall, with a date | 1200 | 0.0% | 88.6% | 63.5% | 89.2% | 100.0% |
| python and python-2-workers: reflect | 1200 | 99.2% |  |  |  |  |

**On disk**

| | MB (10^6 bytes) |
|---|---|
| go binary | 49.8 |
| go measured image files | 66.0 |
| go published image compressed | 29.8 |
| go published image files | 66.0 |
| python measured image files | 1355.6 |
| python published full image compressed | 1978.4 |
| python published slim image compressed | 526.3 |
| python published slim image files | 1308.9 |
| python venv | 1185.6 |

Failed requests: map[go:0 python:0 python-2-workers:0]. No sample is dropped except the warm-up requests and the first start of each server; all are in `raw.json`.
