
2026-12-24T00:19:59Z; hindsight-api-slim 1.3.3 on Python 3.11.18; Go port at `980aaf15e0d4b18983a9a365dacc7180f009e108`.
AMD EPYC 7763 64-Core Processor, Docker with 4 CPUs; PostgreSQL 18.7 (Debian 18.7-1.pgdg12+2); 5 rounds.
Bank: 1664 facts and 1120 observations. CPUs of the server: 0,1; of Postgres, the fake model and the client: 2,3. Other running containers: 0. Load average before each round: 1.77, 2.67, 5.37, 3.36, 2.62, 3.00, 2.92, 2.35, 3.43, 2.37, 2.48, 3.22, 2.59, 2.91, 3.18.

**Start to first answer on /health, seconds: median (min–max)**

| | python | go | python-2-workers |
|---|---|---|---|
| seeded database, 12 starts | 4.30 (4.26–4.44) | 0.18 (0.18–0.19) | – |
| empty database, 5 starts | 4.75 (4.73–4.80) | 0.31 (0.31–0.31) | – |

**Memory, MB (10^6 bytes): median of the rounds (min–max)**

| | python | go | python-2-workers |
|---|---|---|---|
| idle after start, RSS, all processes | 360 (360–361) | 95 (92–95) | 873 (873–873) |
| idle after start, RSS, main process | 303 (303–303) | 95 (92–95) | 140 (140–140) |
| idle after start, PSS, all processes | 344 (343–344) | 95 (92–95) | 763 (762–763) |
| after the first recall, RSS, all processes | 414 (414–414) | 97 (96–97) | 927 (927–928) |
| after the first recall, RSS, main process | 355 (355–355) | 97 (96–97) | 140 (140–140) |
| after the first recall, PSS, all processes | 398 (398–398) | 97 (96–97) | 817 (817–817) |
| at the end of the load, RSS, all processes | 456 (456–458) | 138 (137–140) | 1044 (1042–1045) |
| at the end of the load, RSS, main process | 396 (396–397) | 138 (137–140) | 140 (140–140) |
| at the end of the load, PSS, all processes | 440 (440–441) | 138 (137–140) | 925 (924–926) |
| idle after the load, RSS, all processes | 456 (456–458) | 138 (137–140) | 1044 (1042–1045) |
| idle after the load, RSS, main process | 396 (396–397) | 138 (137–140) | 140 (140–140) |
| idle after the load, PSS, all processes | 440 (440–441) | 138 (137–140) | 925 (924–926) |

**Latency, one request at a time, ms**

| | python | go | python-2-workers |
|---|---|---|---|
| recall, no date, p50 of 400 | 78.2 | 45.1 | 79.2 |
| recall, no date, p95 of 400 | 88.8 | 55.3 | 90.1 |
| recall, no date, max of 400 | 96.6 | 64.6 | 97.8 |
| recall, no date, p50 of each round (min–max) | 78.3 (77.4–78.6) | 45.1 (44.6–45.4) | 78.9 (78.7–80.1) |
| recall, with a date, p50 of 400 | 90.5 | 53.0 | 91.1 |
| recall, with a date, p95 of 400 | 109.7 | 68.9 | 111.3 |
| recall, with a date, max of 400 | 146.1 | 79.1 | 140.4 |
| recall, with a date, p50 of each round (min–max) | 90.4 (89.5–92.6) | 52.6 (52.3–55.8) | 91.1 (90.5–92.3) |
| reflect, p50 of 400 | 179.0 | 100.7 | 178.5 |
| reflect, p95 of 400 | 202.2 | 118.7 | 203.3 |
| reflect, max of 400 | 238.1 | 134.4 | 252.3 |
| reflect, p50 of each round (min–max) | 179.1 (178.1–180.3) | 100.9 (100.3–101.5) | 178.6 (176.9–180.1) |
| retain, p50 of 400 | 77.6 | 52.2 | 77.7 |
| retain, p95 of 400 | 91.2 | 62.3 | 90.3 |
| retain, max of 400 | 129.2 | 69.1 | 122.7 |
| retain, p50 of each round (min–max) | 77.7 (77.2–78.0) | 52.3 (51.4–53.3) | 77.5 (76.9–79.0) |
| first recall after a start | 238 (233–252) | 67 (66–68) | 241 (237–246) |

**Concurrency 8: requests per second, median of the rounds (min–max), and latency in ms**

| | python | go | python-2-workers |
|---|---|---|---|
| recall, no date, requests/s | 20 (20–22) | 29 (29–30) | 22 (21–22) |
| recall, no date, p50 | 373.5 | 268.6 | 347.9 |
| recall, no date, p95 | 513.4 | 361.2 | 510.8 |
| recall, with a date, requests/s | 19 (19–20) | 25 (24–26) | 19 (19–20) |
| recall, with a date, p50 | 400.7 | 307.2 | 393.0 |
| recall, with a date, p95 | 536.0 | 422.4 | 550.3 |
| reflect, requests/s | 9 (9–9) | 17 (16–17) | 10 (10–11) |
| reflect, p50 | 871.8 | 476.9 | 793.3 |
| reflect, p95 | 1004.0 | 607.7 | 1076.5 |
| retain, requests/s | 23 (23–23) | 27 (27–27) | 23 (23–24) |
| retain, p50 | 338.4 | 290.6 | 335.3 |
| retain, p95 | 433.9 | 367.3 | 439.3 |

**How busy the CPUs were at concurrency 8, %: median of the rounds (min–max)**

| | python | go | python-2-workers |
|---|---|---|---|
| recall, no date, the server's CPUs | 52 (48–56) | 27 (27–28) | 63 (60–67) |
| recall, no date, the CPUs of Postgres, the fake model and the client | 86 (84–89) | 100 (100–100) | 92 (91–93) |
| recall, no date, taken by other virtual machines, all CPUs | 0 (0–0) | 0 (0–0) | 0 (0–0) |
| recall, with a date, the server's CPUs | 52 (52–53) | 31 (30–37) | 62 (62–65) |
| recall, with a date, the CPUs of Postgres, the fake model and the client | 89 (88–92) | 100 (100–100) | 93 (93–95) |
| recall, with a date, taken by other virtual machines, all CPUs | 0 (0–0) | 0 (0–0) | 0 (0–0) |
| reflect, the server's CPUs | 55 (55–56) | 46 (46–51) | 82 (82–86) |
| reflect, the CPUs of Postgres, the fake model and the client | 59 (59–60) | 99 (98–99) | 70 (68–71) |
| reflect, taken by other virtual machines, all CPUs | 0 (0–0) | 0 (0–0) | 0 (0–0) |
| retain, the server's CPUs | 36 (36–45) | 17 (16–27) | 47 (46–55) |
| retain, the CPUs of Postgres, the fake model and the client | 94 (94–94) | 99 (99–99) | 97 (97–97) |
| retain, taken by other virtual machines, all CPUs | 0 (0–0) | 0 (0–0) | 0 (0–0) |

**CPU time per request, ms: median of the rounds (min–max)**

| | python | go | python-2-workers |
|---|---|---|---|
| recall, no date | 40.1 (39.6–40.2) | 16.9 (16.7–17.2) | 40.9 (40.5–41.2) |
| recall, no date: Postgres, for comparison | 52.3 (52.2–52.8) | 42.3 (41.9–43.0) | 52.9 (52.6–53.1) |
| recall, with a date | 45.3 (45.0–46.9) | 21.7 (21.4–21.9) | 46.3 (45.5–47.3) |
| recall, with a date: Postgres, for comparison | 60.8 (60.5–62.7) | 53.7 (52.9–56.8) | 61.3 (60.8–63.6) |
| reflect | 105.7 (104.5–108.3) | 48.2 (47.6–48.7) | 106.7 (105.8–107.8) |
| reflect: Postgres, for comparison | 63.6 (62.9–64.7) | 51.4 (50.8–51.7) | 64.2 (63.1–65.3) |
| retain | 30.2 (29.9–30.6) | 12.1 (12.0–12.3) | 30.6 (30.2–31.7) |
| retain: Postgres, for comparison | 49.1 (48.2–49.6) | 42.6 (41.9–43.3) | 48.5 (48.2–50.2) |
| recall, no date, concurrency 8 | 47.2 (46.4–47.9) | 18.3 (18.1–18.8) | 55.1 (54.4–57.5) |
| recall, no date, concurrency 8: Postgres, for comparison | 76.1 (75.6–77.7) | 63.5 (62.1–63.9) | 79.3 (77.8–79.8) |
| recall, with a date, concurrency 8 | 53.3 (53.0–53.6) | 23.7 (23.5–24.1) | 61.2 (60.8–65.5) |
| recall, with a date, concurrency 8: Postgres, for comparison | 88.3 (87.2–88.8) | 74.2 (72.9–76.1) | 90.1 (88.7–91.9) |
| reflect, concurrency 8 | 118.7 (117.4–119.2) | 53.8 (53.2–54.4) | 158.3 (157.5–159.6) |
| reflect, concurrency 8: Postgres, for comparison | 91.3 (90.9–92.1) | 76.6 (76.4–78.7) | 92.9 (92.4–93.6) |
| retain, concurrency 8 | 29.9 (29.3–31.2) | 12.6 (12.5–12.8) | 38.2 (36.7–38.9) |
| retain, concurrency 8: Postgres, for comparison | 75.6 (74.3–76.3) | 68.0 (67.3–69.4) | 77.4 (75.7–78.2) |
| idle, ms of CPU per second | 3.1 (2.9–3.4) | 3.1 (3.1–3.2) | 6.7 (6.5–7.4) |

**Same work: the answers compared request by request**

| | requests | identical answer | memories in both, of all (mean) | the same, worst request | the same, first 10 (mean) | memories in both with equal scores |
|---|---|---|---|---|---|---|
| python and go: recall, no date | 1200 | 0.2% | 83.1% | 53.0% | 74.4% | 100.0% |
| python and go: recall, with a date | 1200 | 0.0% | 85.6% | 53.7% | 81.9% | 100.0% |
| python and go: reflect | 1200 | 99.2% |  |  |  |  |
| python and python, two rounds: recall, no date | 960 | 0.2% | 86.6% | 54.9% | 86.5% | 100.0% |
| python and python, two rounds: recall, with a date | 960 | 0.0% | 90.0% | 63.4% | 90.7% | 100.0% |
| python and python, two rounds: reflect | 960 | 99.2% |  |  |  |  |
| python and python-2-workers: recall, no date | 1200 | 0.2% | 86.4% | 58.5% | 89.2% | 100.0% |
| python and python-2-workers: recall, with a date | 1200 | 0.0% | 92.0% | 63.1% | 94.7% | 100.0% |
| python and python-2-workers: reflect | 1200 | 99.2% |  |  |  |  |

**On disk**

| | MB (10^6 bytes) |
|---|---|
| go binary | 65.7 |
| go measured image files | 123.4 |
| go published image compressed | 29.8 |
| go published image files | 66.0 |
| python measured image files | 1355.6 |
| python published full image compressed | 1978.4 |
| python published slim image compressed | 526.3 |
| python published slim image files | 1308.9 |
| python venv | 1185.6 |

Failed requests: map[go:0 python:0 python-2-workers:0]. No sample is dropped except the warm-up requests and the first start of each server; all are in `raw.json`.
