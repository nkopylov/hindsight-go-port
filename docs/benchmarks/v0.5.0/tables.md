
2026-12-22T10:43:57Z; hindsight-api-slim 1.3.3 on Python 3.11.18; Go port at `d5e8872420a269522d0988ab8137164deb10642a`.
AMD EPYC 7763 64-Core Processor, Docker with 4 CPUs; PostgreSQL 18.7 (Debian 18.7-1.pgdg12+2); 5 rounds.
Bank: 1664 facts and 1125 observations. CPUs of the server: 0,1; of Postgres, the fake model and the client: 2,3. Other running containers: 0. Load average before each round: 2.11, 1.97, 3.21, 2.67, 2.37, 3.44, 3.52, 3.09, 3.50, 2.80, 2.62, 3.13, 2.97, 2.27, 2.88.

**Start to first answer on /health, seconds: median (min–max)**

| | python | go | python-2-workers |
|---|---|---|---|
| seeded database, 12 starts | 4.33 (4.30–4.50) | 1.91 (1.90–1.94) | – |
| empty database, 5 starts | 4.77 (4.77–5.01) | 2.04 (2.04–2.04) | – |

**Memory, MB (10^6 bytes): median of the rounds (min–max)**

| | python | go | python-2-workers |
|---|---|---|---|
| idle after start, RSS, all processes | 361 (360–361) | 139 (136–141) | 873 (872–874) |
| idle after start, RSS, main process | 303 (303–303) | 139 (136–141) | 140 (139–140) |
| idle after start, PSS, all processes | 344 (344–344) | 139 (136–141) | 763 (762–763) |
| after the first recall, RSS, all processes | 415 (414–415) | 142 (139–143) | 928 (926–929) |
| after the first recall, RSS, main process | 355 (355–355) | 142 (139–143) | 140 (139–140) |
| after the first recall, PSS, all processes | 398 (398–398) | 142 (139–143) | 817 (817–818) |
| at the end of the load, RSS, all processes | 455 (454–456) | 191 (190–194) | 1041 (1040–1042) |
| at the end of the load, RSS, main process | 395 (394–396) | 191 (190–194) | 140 (139–140) |
| at the end of the load, PSS, all processes | 439 (438–440) | 191 (190–194) | 922 (921–923) |
| idle after the load, RSS, all processes | 455 (454–456) | 191 (190–194) | 1041 (1040–1042) |
| idle after the load, RSS, main process | 395 (394–396) | 191 (190–194) | 140 (139–140) |
| idle after the load, PSS, all processes | 439 (438–440) | 191 (190–194) | 922 (921–923) |

**Latency, one request at a time, ms**

| | python | go | python-2-workers |
|---|---|---|---|
| recall, no date, p50 of 400 | 79.6 | 62.1 | 79.7 |
| recall, no date, p95 of 400 | 93.1 | 73.9 | 94.3 |
| recall, no date, max of 400 | 108.0 | 105.8 | 112.9 |
| recall, no date, p50 of each round (min–max) | 79.3 (77.8–83.3) | 62.1 (61.7–63.0) | 79.4 (78.6–82.1) |
| recall, with a date, p50 of 400 | 91.5 | 73.2 | 91.8 |
| recall, with a date, p95 of 400 | 111.4 | 92.8 | 111.5 |
| recall, with a date, max of 400 | 145.1 | 101.5 | 148.0 |
| recall, with a date, p50 of each round (min–max) | 91.1 (90.6–96.1) | 73.4 (72.7–73.8) | 91.3 (90.7–95.7) |
| reflect, p50 of 400 | 182.8 | 130.7 | 183.6 |
| reflect, p95 of 400 | 207.6 | 151.8 | 209.4 |
| reflect, max of 400 | 265.2 | 192.7 | 271.0 |
| reflect, p50 of each round (min–max) | 183.5 (180.6–185.9) | 130.3 (128.4–134.3) | 184.0 (180.7–187.0) |
| retain, p50 of 400 | 79.2 | 57.4 | 79.5 |
| retain, p95 of 400 | 94.2 | 64.0 | 91.2 |
| retain, max of 400 | 103.0 | 71.7 | 113.1 |
| retain, p50 of each round (min–max) | 79.7 (78.7–80.2) | 57.0 (56.5–58.1) | 79.6 (79.1–80.1) |
| first recall after a start | 239 (237–243) | 85 (81–86) | 239 (235–241) |

**Concurrency 8: requests per second, median of the rounds (min–max), and latency in ms**

| | python | go | python-2-workers |
|---|---|---|---|
| recall, no date, requests/s | 21 (20–22) | 22 (22–23) | 22 (21–22) |
| recall, no date, p50 | 370.1 | 346.7 | 342.2 |
| recall, no date, p95 | 506.9 | 449.9 | 498.6 |
| recall, with a date, requests/s | 19 (19–19) | 19 (19–19) | 20 (20–20) |
| recall, with a date, p50 | 406.9 | 397.5 | 385.1 |
| recall, with a date, p95 | 549.0 | 536.9 | 542.6 |
| reflect, requests/s | 9 (9–9) | 13 (13–13) | 10 (10–10) |
| reflect, p50 | 881.6 | 612.0 | 778.0 |
| reflect, p95 | 1045.8 | 745.0 | 1070.2 |
| retain, requests/s | 22 (21–23) | 25 (25–26) | 23 (22–23) |
| retain, p50 | 350.1 | 315.6 | 342.0 |
| retain, p95 | 445.2 | 384.8 | 470.1 |

**How busy the CPUs were at concurrency 8, %: median of the rounds (min–max)**

| | python | go | python-2-workers |
|---|---|---|---|
| recall, no date, the server's CPUs | 50 (48–52) | 29 (29–30) | 63 (61–65) |
| recall, no date, the CPUs of Postgres, the fake model and the client | 89 (84–91) | 99 (99–100) | 94 (91–95) |
| recall, no date, taken by other virtual machines, all CPUs | 0 (0–0) | 0 (0–0) | 0 (0–0) |
| recall, with a date, the server's CPUs | 52 (51–53) | 31 (31–35) | 63 (62–65) |
| recall, with a date, the CPUs of Postgres, the fake model and the client | 90 (88–91) | 99 (99–100) | 96 (94–97) |
| recall, with a date, taken by other virtual machines, all CPUs | 0 (0–0) | 0 (0–0) | 0 (0–0) |
| reflect, the server's CPUs | 55 (55–61) | 48 (47–52) | 84 (80–86) |
| reflect, the CPUs of Postgres, the fake model and the client | 61 (61–62) | 98 (97–98) | 72 (71–74) |
| reflect, taken by other virtual machines, all CPUs | 0 (0–0) | 0 (0–0) | 0 (0–0) |
| retain, the server's CPUs | 36 (36–47) | 17 (16–27) | 47 (46–52) |
| retain, the CPUs of Postgres, the fake model and the client | 94 (92–95) | 99 (99–99) | 97 (96–98) |
| retain, taken by other virtual machines, all CPUs | 0 (0–0) | 0 (0–0) | 0 (0–0) |

**CPU time per request, ms: median of the rounds (min–max)**

| | python | go | python-2-workers |
|---|---|---|---|
| recall, no date | 40.3 (40.1–42.4) | 24.4 (24.0–24.5) | 40.7 (40.3–43.0) |
| recall, no date: Postgres, for comparison | 53.3 (53.0–55.5) | 57.5 (56.4–58.6) | 53.5 (53.1–55.3) |
| recall, with a date | 45.4 (45.2–48.2) | 29.7 (29.5–29.9) | 45.7 (45.4–48.7) |
| recall, with a date: Postgres, for comparison | 61.9 (61.4–65.0) | 66.0 (65.9–66.4) | 61.9 (61.3–64.7) |
| reflect | 108.0 (105.9–109.5) | 63.8 (63.0–66.7) | 107.8 (105.7–110.9) |
| reflect: Postgres, for comparison | 65.0 (64.7–66.4) | 67.0 (66.5–70.0) | 65.8 (65.1–67.0) |
| retain | 30.7 (30.5–31.0) | 14.0 (13.7–14.1) | 31.3 (30.8–31.4) |
| retain: Postgres, for comparison | 49.6 (49.2–50.5) | 46.3 (46.0–47.4) | 49.9 (49.6–50.1) |
| recall, no date, concurrency 8 | 46.7 (46.5–47.1) | 25.9 (25.7–26.0) | 56.0 (55.0–57.2) |
| recall, no date, concurrency 8: Postgres, for comparison | 78.3 (76.9–79.8) | 83.0 (82.3–85.2) | 79.5 (78.5–80.2) |
| recall, with a date, concurrency 8 | 53.0 (52.7–53.6) | 31.3 (31.1–32.1) | 62.4 (61.2–62.8) |
| recall, with a date, concurrency 8: Postgres, for comparison | 89.3 (88.9–89.9) | 96.8 (96.6–98.6) | 90.9 (89.8–91.1) |
| reflect, concurrency 8 | 119.1 (116.9–123.3) | 70.8 (70.4–72.5) | 160.8 (154.9–165.1) |
| reflect, concurrency 8: Postgres, for comparison | 92.6 (91.9–93.4) | 102.7 (101.6–104.0) | 94.9 (93.8–95.1) |
| retain, concurrency 8 | 30.7 (29.7–33.5) | 14.2 (14.0–14.3) | 39.2 (38.0–39.5) |
| retain, concurrency 8: Postgres, for comparison | 77.6 (75.8–78.8) | 72.8 (72.1–74.2) | 78.5 (77.0–79.6) |
| idle, ms of CPU per second | 3.2 (3.2–3.5) | 3.5 (3.5–3.7) | 7.1 (6.9–8.3) |

**Same work: the answers compared request by request**

| | requests | identical answer | memories in both, of all (mean) | the same, worst request | the same, first 10 (mean) | memories in both with equal scores |
|---|---|---|---|---|---|---|
| python and go: recall, no date | 1200 | 0.1% | 80.6% | 50.8% | 75.2% | 100.0% |
| python and go: recall, with a date | 1200 | 0.0% | 84.1% | 51.6% | 80.1% | 100.0% |
| python and go: reflect | 1200 | 98.3% |  |  |  |  |
| python and python, two rounds: recall, no date | 960 | 0.3% | 85.9% | 56.0% | 92.2% | 100.0% |
| python and python, two rounds: recall, with a date | 960 | 0.0% | 90.7% | 64.2% | 93.5% | 100.0% |
| python and python, two rounds: reflect | 960 | 98.3% |  |  |  |  |
| python and python-2-workers: recall, no date | 1200 | 0.2% | 85.1% | 55.0% | 89.5% | 100.0% |
| python and python-2-workers: recall, with a date | 1200 | 0.0% | 90.5% | 61.9% | 92.9% | 100.0% |
| python and python-2-workers: reflect | 1200 | 98.3% |  |  |  |  |

**On disk**

| | MB (10^6 bytes) |
|---|---|
| go binary | 50.3 |
| go measured image files | 90.1 |
| go published image compressed | 29.8 |
| go published image files | 66.0 |
| python measured image files | 1355.6 |
| python published full image compressed | 1978.4 |
| python published slim image compressed | 526.3 |
| python published slim image files | 1308.9 |
| python venv | 1185.6 |

Failed requests: map[go:0 python:0 python-2-workers:0]. No sample is dropped except the warm-up requests and the first start of each server; all are in `raw.json`.
