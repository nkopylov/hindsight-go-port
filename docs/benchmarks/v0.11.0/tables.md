
2026-12-24T13:23:45Z; hindsight-api-slim 1.3.3 on Python 3.11.18; Go port at `e52a9149ed7a39ba00aa01562737a917765c3d0d`.
INTEL(R) XEON(R) PLATINUM 8573C, Docker with 4 CPUs; PostgreSQL 18.7 (Debian 18.7-1.pgdg12+2); 5 rounds.
Bank: 1664 facts and 1125 observations. CPUs of the server: 0,1; of Postgres, the fake model and the client: 2,3. Other running containers: 0. Load average before each round: 2.24, 2.46, 2.67, 2.25, 2.36, 3.05, 3.02, 2.93, 2.85, 2.53, 2.15, 3.04, 2.36, 2.82, 2.96.

**Start to first answer on /health, seconds: median (min–max)**

| | python | go | python-2-workers |
|---|---|---|---|
| seeded database, 12 starts | 4.25 (4.23–4.40) | 0.17 (0.17–0.18) | – |
| empty database, 5 starts | 4.68 (4.63–4.69) | 0.28 (0.28–0.29) | – |

**Memory, MB (10^6 bytes): median of the rounds (min–max)**

| | python | go | python-2-workers |
|---|---|---|---|
| idle after start, RSS, all processes | 361 (361–361) | 94 (94–95) | 875 (875–876) |
| idle after start, RSS, main process | 303 (303–304) | 94 (94–95) | 140 (140–140) |
| idle after start, PSS, all processes | 344 (344–345) | 94 (94–95) | 763 (763–764) |
| after the first recall, RSS, all processes | 415 (415–416) | 96 (95–97) | 930 (929–930) |
| after the first recall, RSS, main process | 355 (355–356) | 96 (95–97) | 140 (140–140) |
| after the first recall, PSS, all processes | 399 (398–399) | 96 (95–97) | 817 (817–818) |
| at the end of the load, RSS, all processes | 458 (457–458) | 140 (139–142) | 1046 (1045–1048) |
| at the end of the load, RSS, main process | 397 (397–398) | 140 (139–142) | 140 (140–140) |
| at the end of the load, PSS, all processes | 441 (441–442) | 140 (139–142) | 925 (924–927) |
| idle after the load, RSS, all processes | 458 (457–458) | 140 (139–142) | 1046 (1045–1048) |
| idle after the load, RSS, main process | 397 (397–398) | 140 (139–142) | 140 (140–140) |
| idle after the load, PSS, all processes | 441 (441–442) | 140 (139–142) | 925 (924–927) |

**Latency, one request at a time, ms**

| | python | go | python-2-workers |
|---|---|---|---|
| recall, no date, p50 of 400 | 80.1 | 44.9 | 79.6 |
| recall, no date, p95 of 400 | 91.0 | 55.5 | 91.9 |
| recall, no date, max of 400 | 118.5 | 76.9 | 113.2 |
| recall, no date, p50 of each round (min–max) | 79.7 (78.8–81.8) | 44.9 (44.1–46.3) | 79.4 (78.8–80.9) |
| recall, with a date, p50 of 400 | 92.7 | 53.5 | 92.3 |
| recall, with a date, p95 of 400 | 111.4 | 69.9 | 110.5 |
| recall, with a date, max of 400 | 131.3 | 74.2 | 123.8 |
| recall, with a date, p50 of each round (min–max) | 92.7 (91.3–94.5) | 53.6 (52.3–54.5) | 91.7 (90.2–95.0) |
| reflect, p50 of 400 | 182.0 | 100.0 | 182.5 |
| reflect, p95 of 400 | 206.2 | 118.3 | 206.5 |
| reflect, max of 400 | 258.5 | 146.2 | 220.2 |
| reflect, p50 of each round (min–max) | 180.6 (179.4–189.2) | 100.0 (98.0–101.8) | 182.6 (180.3–186.4) |
| retain, p50 of 400 | 77.8 | 54.7 | 78.3 |
| retain, p95 of 400 | 90.7 | 64.5 | 90.5 |
| retain, max of 400 | 162.5 | 77.1 | 119.6 |
| retain, p50 of each round (min–max) | 77.3 (76.7–80.7) | 54.6 (53.8–56.2) | 77.5 (77.0–80.3) |
| first recall after a start | 270 (258–273) | 68 (65–70) | 268 (262–278) |

**Concurrency 8: requests per second, median of the rounds (min–max), and latency in ms**

| | python | go | python-2-workers |
|---|---|---|---|
| recall, no date, requests/s | 22 (21–22) | 31 (30–31) | 23 (21–23) |
| recall, no date, p50 | 359.2 | 252.0 | 329.8 |
| recall, no date, p95 | 507.8 | 340.9 | 503.5 |
| recall, with a date, requests/s | 19 (19–20) | 26 (26–27) | 21 (20–21) |
| recall, with a date, p50 | 399.6 | 292.6 | 381.2 |
| recall, with a date, p95 | 547.3 | 404.1 | 532.8 |
| reflect, requests/s | 9 (8–9) | 18 (18–18) | 10 (10–10) |
| reflect, p50 | 903.2 | 445.6 | 812.5 |
| reflect, p95 | 1047.1 | 555.8 | 1079.2 |
| retain, requests/s | 22 (22–23) | 26 (25–27) | 23 (22–23) |
| retain, p50 | 344.9 | 300.5 | 347.0 |
| retain, p95 | 456.2 | 380.0 | 452.8 |

**How busy the CPUs were at concurrency 8, %: median of the rounds (min–max)**

| | python | go | python-2-workers |
|---|---|---|---|
| recall, no date, the server's CPUs | 56 (53–56) | 29 (29–32) | 69 (62–71) |
| recall, no date, the CPUs of Postgres, the fake model and the client | 85 (83–86) | 99 (99–100) | 91 (84–93) |
| recall, no date, taken by other virtual machines, all CPUs | 0 (0–0) | 0 (0–0) | 0 (0–0) |
| recall, with a date, the server's CPUs | 56 (55–58) | 32 (32–33) | 69 (64–74) |
| recall, with a date, the CPUs of Postgres, the fake model and the client | 86 (85–87) | 100 (99–100) | 92 (88–94) |
| recall, with a date, taken by other virtual machines, all CPUs | 0 (0–0) | 0 (0–0) | 0 (0–0) |
| reflect, the server's CPUs | 57 (57–57) | 49 (49–51) | 87 (80–88) |
| reflect, the CPUs of Postgres, the fake model and the client | 54 (52–54) | 98 (98–99) | 64 (60–65) |
| reflect, taken by other virtual machines, all CPUs | 0 (0–0) | 0 (0–0) | 0 (0–0) |
| retain, the server's CPUs | 34 (33–34) | 16 (15–16) | 43 (41–44) |
| retain, the CPUs of Postgres, the fake model and the client | 94 (90–95) | 99 (99–99) | 97 (96–98) |
| retain, taken by other virtual machines, all CPUs | 0 (0–0) | 0 (0–0) | 0 (0–0) |

**CPU time per request, ms: median of the rounds (min–max)**

| | python | go | python-2-workers |
|---|---|---|---|
| recall, no date | 40.9 (40.8–42.0) | 17.3 (16.7–17.4) | 41.4 (40.5–42.4) |
| recall, no date: Postgres, for comparison | 52.1 (51.1–52.3) | 41.3 (40.2–41.8) | 51.8 (51.2–52.5) |
| recall, with a date | 46.6 (46.0–48.0) | 21.3 (21.1–21.6) | 46.7 (45.6–48.3) |
| recall, with a date: Postgres, for comparison | 60.4 (60.0–61.6) | 53.3 (52.1–54.5) | 60.2 (59.5–61.6) |
| reflect | 110.4 (109.6–115.1) | 48.4 (47.9–48.7) | 111.6 (109.2–114.7) |
| reflect: Postgres, for comparison | 63.0 (62.8–65.2) | 50.5 (49.4–51.2) | 63.9 (62.5–64.7) |
| retain | 28.4 (28.0–29.9) | 11.4 (11.1–12.4) | 29.0 (28.3–30.1) |
| retain: Postgres, for comparison | 49.1 (48.8–51.2) | 45.2 (43.9–46.6) | 50.0 (49.8–51.0) |
| recall, no date, concurrency 8 | 50.2 (49.1–51.4) | 18.2 (18.0–18.8) | 59.2 (57.1–61.4) |
| recall, no date, concurrency 8: Postgres, for comparison | 73.1 (72.4–74.3) | 59.9 (59.6–60.7) | 74.5 (73.3–74.6) |
| recall, with a date, concurrency 8 | 56.5 (55.4–58.4) | 23.2 (22.8–23.6) | 65.9 (64.4–69.4) |
| recall, with a date, concurrency 8: Postgres, for comparison | 83.9 (83.5–84.4) | 71.0 (70.2–71.8) | 84.7 (83.4–85.4) |
| reflect, concurrency 8 | 126.8 (125.4–131.5) | 53.1 (52.1–54.0) | 166.3 (161.9–173.3) |
| reflect, concurrency 8: Postgres, for comparison | 87.8 (87.5–89.5) | 73.3 (72.7–75.1) | 88.1 (86.9–90.5) |
| retain, concurrency 8 | 28.4 (28.1–28.9) | 11.2 (11.1–11.3) | 36.9 (34.5–37.8) |
| retain, concurrency 8: Postgres, for comparison | 77.1 (75.7–78.8) | 71.3 (68.1–73.9) | 80.2 (78.5–81.1) |
| idle, ms of CPU per second | 4.0 (3.7–4.4) | 3.0 (3.0–3.2) | 7.9 (7.7–8.6) |

**Same work: the answers compared request by request**

| | requests | identical answer | memories in both, of all (mean) | the same, worst request | the same, first 10 (mean) | memories in both with equal scores |
|---|---|---|---|---|---|---|
| python and go: recall, no date | 1200 | 0.1% | 79.9% | 46.9% | 74.9% | 100.0% |
| python and go: recall, with a date | 1200 | 0.0% | 83.7% | 50.9% | 79.4% | 100.0% |
| python and go: reflect | 1200 | 99.2% |  |  |  |  |
| python and python, two rounds: recall, no date | 960 | 0.3% | 85.7% | 54.5% | 92.2% | 100.0% |
| python and python, two rounds: recall, with a date | 960 | 0.0% | 90.9% | 61.3% | 94.1% | 100.0% |
| python and python, two rounds: reflect | 960 | 99.2% |  |  |  |  |
| python and python-2-workers: recall, no date | 1200 | 0.1% | 84.4% | 53.6% | 89.3% | 100.0% |
| python and python-2-workers: recall, with a date | 1200 | 0.0% | 88.8% | 62.7% | 90.4% | 100.0% |
| python and python-2-workers: reflect | 1200 | 99.2% |  |  |  |  |

**On disk**

| | MB (10^6 bytes) |
|---|---|
| go binary | 66.0 |
| go measured image files | 123.9 |
| go published image compressed | 56.9 |
| go published image files | 123.4 |
| python measured image files | 1355.6 |
| python published full image compressed | 1978.4 |
| python published slim image compressed | 526.3 |
| python published slim image files | 1308.9 |
| python venv | 1185.6 |

Failed requests: map[go:0 python:0 python-2-workers:0]. No sample is dropped except the warm-up requests and the first start of each server; all are in `raw.json`.
