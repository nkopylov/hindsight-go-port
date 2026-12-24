
2026-12-24T10:11:14Z; hindsight-api-slim 1.3.3 on Python 3.11.18; Go port at `4f021fc23531f4c084c64921dc7196ddbe7ec5dc`.
AMD EPYC 7763 64-Core Processor, Docker with 4 CPUs; PostgreSQL 18.7 (Debian 18.7-1.pgdg12+2); 5 rounds.
Bank: 1664 facts and 1119 observations. CPUs of the server: 0,1; of Postgres, the fake model and the client: 2,3. Other running containers: 0. Load average before each round: 1.78, 2.51, 3.21, 3.54, 2.23, 2.50, 3.33, 1.97, 2.38, 2.40, 2.79, 2.96, 3.08, 2.72, 3.15.

**Start to first answer on /health, seconds: median (min–max)**

| | python | go | python-2-workers |
|---|---|---|---|
| seeded database, 12 starts | 4.45 (4.42–4.56) | 0.19 (0.18–0.22) | – |
| empty database, 5 starts | 4.92 (4.88–4.93) | 0.32 (0.32–0.32) | – |

**Memory, MB (10^6 bytes): median of the rounds (min–max)**

| | python | go | python-2-workers |
|---|---|---|---|
| idle after start, RSS, all processes | 360 (360–361) | 94 (93–95) | 873 (872–874) |
| idle after start, RSS, main process | 303 (303–303) | 94 (93–95) | 140 (140–140) |
| idle after start, PSS, all processes | 344 (344–345) | 94 (93–95) | 762 (762–763) |
| after the first recall, RSS, all processes | 414 (414–415) | 97 (95–97) | 928 (927–928) |
| after the first recall, RSS, main process | 355 (355–355) | 97 (95–97) | 140 (140–140) |
| after the first recall, PSS, all processes | 398 (398–399) | 97 (95–97) | 817 (816–817) |
| at the end of the load, RSS, all processes | 454 (454–457) | 139 (136–141) | 1041 (1040–1043) |
| at the end of the load, RSS, main process | 395 (394–396) | 139 (136–141) | 140 (140–140) |
| at the end of the load, PSS, all processes | 438 (438–440) | 139 (136–141) | 922 (921–924) |
| idle after the load, RSS, all processes | 454 (454–457) | 139 (136–141) | 1041 (1040–1043) |
| idle after the load, RSS, main process | 395 (394–396) | 139 (136–141) | 140 (140–140) |
| idle after the load, PSS, all processes | 438 (438–440) | 139 (136–141) | 922 (921–924) |

**Latency, one request at a time, ms**

| | python | go | python-2-workers |
|---|---|---|---|
| recall, no date, p50 of 400 | 80.7 | 47.7 | 81.0 |
| recall, no date, p95 of 400 | 94.8 | 58.2 | 90.6 |
| recall, no date, max of 400 | 121.3 | 70.7 | 99.5 |
| recall, no date, p50 of each round (min–max) | 80.3 (79.8–82.1) | 47.6 (46.7–49.9) | 81.2 (80.5–81.8) |
| recall, with a date, p50 of 400 | 94.1 | 54.5 | 93.8 |
| recall, with a date, p95 of 400 | 111.7 | 71.1 | 113.2 |
| recall, with a date, max of 400 | 146.4 | 76.9 | 143.4 |
| recall, with a date, p50 of each round (min–max) | 93.7 (93.3–96.8) | 54.3 (53.4–56.3) | 93.5 (92.5–95.6) |
| reflect, p50 of 400 | 184.9 | 103.5 | 183.6 |
| reflect, p95 of 400 | 204.8 | 126.2 | 207.7 |
| reflect, max of 400 | 270.2 | 153.8 | 246.7 |
| reflect, p50 of each round (min–max) | 185.0 (183.3–185.8) | 102.9 (102.2–105.6) | 183.2 (182.7–184.8) |
| retain, p50 of 400 | 81.1 | 53.8 | 81.2 |
| retain, p95 of 400 | 95.0 | 62.2 | 99.7 |
| retain, max of 400 | 114.5 | 77.9 | 113.1 |
| retain, p50 of each round (min–max) | 80.7 (80.2–84.0) | 53.6 (52.9–55.5) | 81.1 (79.4–82.8) |
| first recall after a start | 247 (241–249) | 70 (70–72) | 245 (241–249) |

**Concurrency 8: requests per second, median of the rounds (min–max), and latency in ms**

| | python | go | python-2-workers |
|---|---|---|---|
| recall, no date, requests/s | 21 (20–21) | 28 (28–29) | 22 (21–22) |
| recall, no date, p50 | 375.8 | 271.4 | 352.3 |
| recall, no date, p95 | 515.2 | 381.1 | 507.9 |
| recall, with a date, requests/s | 19 (18–19) | 25 (24–25) | 19 (19–20) |
| recall, with a date, p50 | 415.0 | 312.5 | 400.4 |
| recall, with a date, p95 | 555.8 | 424.4 | 556.6 |
| reflect, requests/s | 9 (9–9) | 16 (16–16) | 10 (10–10) |
| reflect, p50 | 892.2 | 489.4 | 807.9 |
| reflect, p95 | 1037.5 | 613.0 | 1118.5 |
| retain, requests/s | 22 (22–23) | 26 (25–27) | 22 (22–23) |
| retain, p50 | 351.1 | 302.7 | 351.0 |
| retain, p95 | 456.0 | 379.0 | 470.9 |

**How busy the CPUs were at concurrency 8, %: median of the rounds (min–max)**

| | python | go | python-2-workers |
|---|---|---|---|
| recall, no date, the server's CPUs | 51 (50–51) | 28 (28–28) | 63 (58–67) |
| recall, no date, the CPUs of Postgres, the fake model and the client | 87 (86–88) | 100 (100–100) | 93 (88–95) |
| recall, no date, taken by other virtual machines, all CPUs | 0 (0–0) | 0 (0–0) | 0 (0–0) |
| recall, with a date, the server's CPUs | 53 (53–59) | 31 (31–39) | 65 (60–69) |
| recall, with a date, the CPUs of Postgres, the fake model and the client | 89 (89–92) | 100 (100–100) | 94 (93–96) |
| recall, with a date, taken by other virtual machines, all CPUs | 0 (0–0) | 0 (0–0) | 0 (0–0) |
| reflect, the server's CPUs | 56 (55–58) | 47 (47–48) | 82 (76–86) |
| reflect, the CPUs of Postgres, the fake model and the client | 59 (59–60) | 99 (98–99) | 70 (67–70) |
| reflect, taken by other virtual machines, all CPUs | 0 (0–0) | 0 (0–0) | 0 (0–0) |
| retain, the server's CPUs | 37 (36–46) | 17 (17–26) | 47 (42–53) |
| retain, the CPUs of Postgres, the fake model and the client | 94 (93–94) | 99 (99–99) | 97 (97–98) |
| retain, taken by other virtual machines, all CPUs | 0 (0–0) | 0 (0–0) | 0 (0–0) |

**CPU time per request, ms: median of the rounds (min–max)**

| | python | go | python-2-workers |
|---|---|---|---|
| recall, no date | 41.2 (41.0–42.8) | 18.2 (18.1–18.5) | 42.0 (41.2–42.2) |
| recall, no date: Postgres, for comparison | 53.8 (53.7–55.3) | 44.1 (42.7–44.7) | 54.3 (54.1–54.6) |
| recall, with a date | 47.1 (46.6–48.5) | 23.1 (22.4–23.2) | 47.5 (47.0–49.4) |
| recall, with a date: Postgres, for comparison | 62.4 (61.7–64.1) | 54.7 (53.9–57.2) | 62.8 (62.0–64.1) |
| reflect | 108.2 (107.5–110.3) | 50.2 (49.4–50.7) | 108.9 (107.9–111.4) |
| reflect: Postgres, for comparison | 66.5 (66.2–67.6) | 53.0 (50.8–56.3) | 66.7 (66.3–67.9) |
| retain | 31.8 (31.7–33.2) | 13.0 (12.8–13.5) | 32.4 (31.9–33.0) |
| retain: Postgres, for comparison | 50.4 (50.1–51.3) | 43.5 (42.9–47.6) | 50.2 (49.9–51.5) |
| recall, no date, concurrency 8 | 48.0 (47.1–48.3) | 19.3 (19.1–19.8) | 56.2 (54.5–58.5) |
| recall, no date, concurrency 8: Postgres, for comparison | 78.4 (78.1–78.7) | 64.6 (63.9–65.9) | 80.8 (79.1–81.3) |
| recall, with a date, concurrency 8 | 54.9 (54.3–56.5) | 24.7 (24.5–25.0) | 64.3 (60.0–65.7) |
| recall, with a date, concurrency 8: Postgres, for comparison | 90.0 (89.6–90.6) | 75.6 (74.8–77.5) | 91.5 (91.0–92.1) |
| reflect, concurrency 8 | 121.1 (120.2–124.5) | 55.7 (55.7–56.1) | 160.6 (153.7–166.3) |
| reflect, concurrency 8: Postgres, for comparison | 93.3 (93.2–94.7) | 79.3 (78.3–80.0) | 95.8 (94.5–95.9) |
| retain, concurrency 8 | 31.1 (30.6–32.1) | 13.3 (13.1–13.6) | 39.2 (35.3–40.2) |
| retain, concurrency 8: Postgres, for comparison | 78.6 (77.6–79.8) | 70.8 (69.0–72.7) | 80.3 (79.5–82.1) |
| idle, ms of CPU per second | 3.3 (3.3–3.5) | 3.3 (3.2–3.4) | 7.3 (7.1–7.3) |

**Same work: the answers compared request by request**

| | requests | identical answer | memories in both, of all (mean) | the same, worst request | the same, first 10 (mean) | memories in both with equal scores |
|---|---|---|---|---|---|---|
| python and go: recall, no date | 1200 | 0.2% | 82.3% | 48.1% | 76.6% | 100.0% |
| python and go: recall, with a date | 1200 | 0.0% | 85.4% | 52.7% | 82.0% | 100.0% |
| python and go: reflect | 1200 | 99.2% |  |  |  |  |
| python and python, two rounds: recall, no date | 960 | 0.3% | 87.4% | 53.7% | 89.6% | 100.0% |
| python and python, two rounds: recall, with a date | 960 | 0.0% | 91.5% | 64.0% | 93.4% | 100.0% |
| python and python, two rounds: reflect | 960 | 99.2% |  |  |  |  |
| python and python-2-workers: recall, no date | 1200 | 0.1% | 85.6% | 51.8% | 88.2% | 100.0% |
| python and python-2-workers: recall, with a date | 1200 | 0.0% | 89.0% | 62.1% | 89.3% | 100.0% |
| python and python-2-workers: reflect | 1200 | 99.2% |  |  |  |  |

**On disk**

| | MB (10^6 bytes) |
|---|---|
| go binary | 65.9 |
| go measured image files | 123.6 |
| go published image compressed | 56.9 |
| go published image files | 123.4 |
| python measured image files | 1355.6 |
| python published full image compressed | 1978.4 |
| python published slim image compressed | 526.3 |
| python published slim image files | 1308.9 |
| python venv | 1185.6 |

Failed requests: map[go:0 python:0 python-2-workers:0]. No sample is dropped except the warm-up requests and the first start of each server; all are in `raw.json`.
