
2026-12-21T14:48:34Z; hindsight-api-slim 1.3.3 on Python 3.11.18; Go port at `7dfa8971100053ae01868420407fd11b2ca56d8d`.
AMD EPYC 7763 64-Core Processor, Docker with 4 CPUs; PostgreSQL 18.7 (Debian 18.7-1.pgdg12+2); 5 rounds.
Bank: 1664 facts and 1123 observations. CPUs of the server: 0,1; of Postgres, the fake model and the client: 2,3. Other running containers: 0. Load average before each round: 1.36, 2.31, 2.31, 2.65, 2.27, 2.09, 2.79, 3.12, 2.43, 2.46.

**Start to first answer on /health, seconds: median (min–max)**

| | python | go |
|---|---|---|
| seeded database, 12 starts | 4.48 (4.42–4.58) | 1.96 (1.94–1.99) |
| empty database, 5 starts | 5.01 (4.96–5.13) | 2.09 (2.09–2.11) |

**Memory, MB (10^6 bytes): median of the rounds (min–max)**

| | python | go |
|---|---|---|
| idle after start, RSS, all processes | 360 (360–361) | 141 (136–149) |
| idle after start, RSS, main process | 303 (302–303) | 141 (136–149) |
| idle after start, PSS, all processes | 344 (344–344) | 141 (136–149) |
| after the first recall, RSS, all processes | 414 (414–415) | 150 (142–151) |
| after the first recall, RSS, main process | 355 (355–355) | 150 (142–151) |
| after the first recall, PSS, all processes | 398 (398–399) | 150 (142–151) |
| at the end of the load, RSS, all processes | 457 (455–458) | 192 (190–193) |
| at the end of the load, RSS, main process | 397 (395–398) | 192 (190–193) |
| at the end of the load, PSS, all processes | 441 (439–442) | 192 (190–193) |
| idle after the load, RSS, all processes | 457 (455–458) | 192 (190–193) |
| idle after the load, RSS, main process | 397 (395–398) | 192 (190–193) |
| idle after the load, PSS, all processes | 441 (439–442) | 192 (190–193) |

**Latency, one request at a time, ms**

| | python | go |
|---|---|---|
| recall, no date, p50 of 400 | 81.1 | 102.0 |
| recall, no date, p95 of 400 | 97.1 | 126.1 |
| recall, no date, max of 400 | 125.0 | 158.8 |
| recall, no date, p50 of each round (min–max) | 81.6 (80.5–82.7) | 102.0 (101.7–103.5) |
| recall, with a date, p50 of 400 | 92.8 | 121.8 |
| recall, with a date, p95 of 400 | 111.4 | 147.9 |
| recall, with a date, max of 400 | 124.4 | 177.0 |
| recall, with a date, p50 of each round (min–max) | 93.3 (91.8–93.6) | 121.8 (121.1–123.9) |
| reflect, p50 of 400 | 189.8 | 284.0 |
| reflect, p95 of 400 | 213.8 | 319.3 |
| reflect, max of 400 | 227.8 | 382.6 |
| reflect, p50 of each round (min–max) | 190.0 (188.0–191.4) | 284.6 (281.5–285.7) |
| retain, p50 of 400 | 81.8 | 60.4 |
| retain, p95 of 400 | 96.7 | 68.3 |
| retain, max of 400 | 121.1 | 79.8 |
| retain, p50 of each round (min–max) | 81.7 (80.9–83.0) | 60.2 (59.7–63.4) |
| first recall after a start | 243 (241–268) | 132 (130–157) |

**Concurrency 8: requests per second, median of the rounds (min–max), and latency in ms**

| | python | go |
|---|---|---|
| recall, no date, requests/s | 21 (20–21) | 19 (18–19) |
| recall, no date, p50 | 374.3 | 414.9 |
| recall, no date, p95 | 529.6 | 617.5 |
| recall, with a date, requests/s | 18 (18–19) | 16 (16–16) |
| recall, with a date, p50 | 421.7 | 488.8 |
| recall, with a date, p95 | 588.9 | 689.6 |
| reflect, requests/s | 8 (8–9) | 6 (6–6) |
| reflect, p50 | 929.9 | 1328.6 |
| reflect, p95 | 1087.0 | 1535.3 |
| retain, requests/s | 22 (22–23) | 24 (23–25) |
| retain, p50 | 353.6 | 327.5 |
| retain, p95 | 449.3 | 412.2 |

**How busy the CPUs were at concurrency 8, %: median of the rounds (min–max)**

| | python | go |
|---|---|---|
| recall, no date, the server's CPUs | 52 (51–54) | 81 (77–81) |
| recall, no date, the CPUs of Postgres, the fake model and the client | 86 (83–88) | 80 (76–80) |
| recall, no date, taken by other virtual machines, all CPUs | 0 (0–0) | 0 (0–0) |
| recall, with a date, the server's CPUs | 54 (53–57) | 80 (80–84) |
| recall, with a date, the CPUs of Postgres, the fake model and the client | 87 (85–90) | 78 (77–81) |
| recall, with a date, taken by other virtual machines, all CPUs | 0 (0–0) | 0 (0–0) |
| reflect, the server's CPUs | 58 (55–58) | 97 (97–98) |
| reflect, the CPUs of Postgres, the fake model and the client | 57 (57–60) | 41 (41–44) |
| reflect, taken by other virtual machines, all CPUs | 0 (0–0) | 0 (0–0) |
| retain, the server's CPUs | 37 (37–39) | 20 (20–21) |
| retain, the CPUs of Postgres, the fake model and the client | 94 (92–94) | 100 (100–100) |
| retain, taken by other virtual machines, all CPUs | 0 (0–0) | 0 (0–0) |

**CPU time per request, ms: median of the rounds (min–max)**

| | python | go |
|---|---|---|
| recall, no date | 43.0 (42.4–44.0) | 67.4 (66.8–68.3) |
| recall, no date: Postgres, for comparison | 53.0 (52.6–55.1) | 57.4 (56.7–58.9) |
| recall, with a date | 47.7 (46.4–48.3) | 80.0 (79.9–80.9) |
| recall, with a date: Postgres, for comparison | 61.2 (60.7–61.9) | 66.8 (65.8–68.0) |
| reflect | 114.9 (112.0–117.2) | 231.8 (231.3–235.0) |
| reflect: Postgres, for comparison | 65.3 (64.7–65.8) | 66.9 (65.6–68.3) |
| retain | 32.9 (32.2–33.6) | 16.6 (16.0–16.8) |
| retain: Postgres, for comparison | 50.3 (50.1–51.4) | 47.1 (46.7–48.0) |
| recall, no date, concurrency 8 | 50.1 (48.8–50.1) | 85.9 (85.7–86.7) |
| recall, no date, concurrency 8: Postgres, for comparison | 78.0 (76.4–78.3) | 79.9 (79.7–80.6) |
| recall, with a date, concurrency 8 | 56.3 (55.9–57.1) | 99.8 (99.5–100.4) |
| recall, with a date, concurrency 8: Postgres, for comparison | 88.9 (88.2–89.2) | 93.6 (92.5–94.2) |
| reflect, concurrency 8 | 127.1 (126.1–131.3) | 323.4 (321.9–325.3) |
| reflect, concurrency 8: Postgres, for comparison | 92.1 (91.2–92.5) | 92.8 (91.8–93.3) |
| retain, concurrency 8 | 32.1 (31.2–33.2) | 16.9 (16.6–17.1) |
| retain, concurrency 8: Postgres, for comparison | 77.9 (77.2–78.3) | 75.9 (74.2–79.3) |
| idle, ms of CPU per second | 3.7 (3.7–4.2) | 3.5 (3.5–3.6) |

**Same work: the answers compared request by request**

| | requests | identical answer | memories in both, of all (mean) | the same, worst request | the same, first 10 (mean) | memories in both with equal scores |
|---|---|---|---|---|---|---|
| python and go: recall, no date | 1200 | 0.2% | 81.4% | 50.5% | 72.8% | 100.0% |
| python and go: recall, with a date | 1200 | 0.0% | 84.6% | 51.8% | 78.7% | 100.0% |
| python and go: reflect | 1200 | 99.2% |  |  |  |  |
| python and python, two rounds: recall, no date | 960 | 0.1% | 83.2% | 54.8% | 86.0% | 100.0% |
| python and python, two rounds: recall, with a date | 960 | 0.0% | 88.2% | 61.0% | 87.7% | 100.0% |
| python and python, two rounds: reflect | 960 | 99.2% |  |  |  |  |

Failed requests: map[go:0 python:0]. No sample is dropped except the warm-up requests and the first start of each server; all are in `raw.json`.
