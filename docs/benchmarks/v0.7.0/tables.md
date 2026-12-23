
2026-12-23T00:00:53Z; hindsight-api-slim 1.3.3 on Python 3.11.18; Go port at `c75cd3bed18fa1ae5bea623f4461c125f2ad0905`.
AMD EPYC 9V74 80-Core Processor, Docker with 4 CPUs; PostgreSQL 18.7 (Debian 18.7-1.pgdg12+2); 5 rounds.
Bank: 1664 facts and 1121 observations. CPUs of the server: 0,1; of Postgres, the fake model and the client: 2,3. Other running containers: 0. Load average before each round: 1.62, 2.63, 3.33, 2.55, 2.80, 2.95, 2.08, 1.57, 2.47, 2.77, 2.93, 2.96, 2.54, 2.18, 2.49.

**Start to first answer on /health, seconds: median (min–max)**

| | python | go | python-2-workers |
|---|---|---|---|
| seeded database, 12 starts | 3.59 (3.53–3.69) | 0.23 (0.22–0.26) | – |
| empty database, 5 starts | 3.89 (3.83–3.97) | 0.33 (0.32–0.33) | – |

**Memory, MB (10^6 bytes): median of the rounds (min–max)**

| | python | go | python-2-workers |
|---|---|---|---|
| idle after start, RSS, all processes | 361 (360–361) | 119 (116–121) | 875 (874–875) |
| idle after start, RSS, main process | 303 (303–303) | 119 (116–121) | 140 (140–140) |
| idle after start, PSS, all processes | 344 (344–345) | 119 (116–121) | 763 (762–763) |
| after the first recall, RSS, all processes | 415 (415–415) | 120 (118–123) | 930 (929–930) |
| after the first recall, RSS, main process | 355 (355–355) | 120 (118–123) | 140 (140–140) |
| after the first recall, PSS, all processes | 399 (398–399) | 120 (118–123) | 817 (817–818) |
| at the end of the load, RSS, all processes | 457 (456–457) | 162 (160–163) | 1045 (1044–1048) |
| at the end of the load, RSS, main process | 396 (395–396) | 162 (160–163) | 140 (140–140) |
| at the end of the load, PSS, all processes | 440 (439–440) | 162 (160–163) | 925 (924–926) |
| idle after the load, RSS, all processes | 457 (456–457) | 162 (160–163) | 1045 (1044–1048) |
| idle after the load, RSS, main process | 396 (395–396) | 162 (160–163) | 140 (140–140) |
| idle after the load, PSS, all processes | 440 (439–440) | 162 (160–163) | 925 (924–926) |

**Latency, one request at a time, ms**

| | python | go | python-2-workers |
|---|---|---|---|
| recall, no date, p50 of 400 | 65.1 | 42.1 | 66.2 |
| recall, no date, p95 of 400 | 72.5 | 49.6 | 75.0 |
| recall, no date, max of 400 | 78.3 | 57.8 | 84.7 |
| recall, no date, p50 of each round (min–max) | 65.1 (64.3–66.3) | 42.3 (41.6–42.6) | 66.1 (64.8–67.0) |
| recall, with a date, p50 of 400 | 74.9 | 48.4 | 75.7 |
| recall, with a date, p95 of 400 | 90.0 | 61.4 | 90.8 |
| recall, with a date, max of 400 | 99.7 | 77.8 | 102.3 |
| recall, with a date, p50 of each round (min–max) | 74.7 (73.3–76.3) | 48.8 (47.5–49.4) | 75.9 (74.8–77.2) |
| reflect, p50 of 400 | 150.6 | 96.0 | 152.2 |
| reflect, p95 of 400 | 174.7 | 111.2 | 175.4 |
| reflect, max of 400 | 212.1 | 131.5 | 200.5 |
| reflect, p50 of each round (min–max) | 150.9 (147.2–154.6) | 96.0 (94.8–98.5) | 153.2 (147.5–156.1) |
| retain, p50 of 400 | 64.3 | 45.6 | 65.2 |
| retain, p95 of 400 | 105.0 | 79.2 | 80.2 |
| retain, max of 400 | 380.3 | 244.2 | 194.4 |
| retain, p50 of each round (min–max) | 64.3 (63.6–65.0) | 45.5 (44.3–46.7) | 64.9 (62.2–67.6) |
| first recall after a start | 204 (203–215) | 57 (56–58) | 209 (205–232) |

**Concurrency 8: requests per second, median of the rounds (min–max), and latency in ms**

| | python | go | python-2-workers |
|---|---|---|---|
| recall, no date, requests/s | 27 (25–28) | 35 (34–36) | 29 (27–29) |
| recall, no date, p50 | 291.4 | 221.9 | 268.0 |
| recall, no date, p95 | 403.7 | 302.4 | 401.8 |
| recall, with a date, requests/s | 24 (23–25) | 29 (29–30) | 26 (25–26) |
| recall, with a date, p50 | 322.0 | 262.2 | 300.0 |
| recall, with a date, p95 | 445.4 | 354.4 | 427.6 |
| reflect, requests/s | 11 (11–11) | 19 (19–19) | 12 (12–13) |
| reflect, p50 | 734.2 | 418.0 | 622.6 |
| reflect, p95 | 854.6 | 525.9 | 866.2 |
| retain, requests/s | 27 (27–28) | 31 (27–32) | 28 (27–28) |
| retain, p50 | 287.8 | 254.1 | 281.7 |
| retain, p95 | 389.0 | 373.7 | 394.0 |

**How busy the CPUs were at concurrency 8, %: median of the rounds (min–max)**

| | python | go | python-2-workers |
|---|---|---|---|
| recall, no date, the server's CPUs | 53 (52–55) | 32 (31–34) | 69 (62–70) |
| recall, no date, the CPUs of Postgres, the fake model and the client | 84 (79–86) | 100 (99–100) | 92 (86–93) |
| recall, no date, taken by other virtual machines, all CPUs | 0 (0–0) | 0 (0–0) | 0 (0–0) |
| recall, with a date, the server's CPUs | 54 (53–57) | 34 (33–34) | 69 (64–71) |
| recall, with a date, the CPUs of Postgres, the fake model and the client | 83 (81–86) | 100 (99–100) | 92 (89–94) |
| recall, with a date, taken by other virtual machines, all CPUs | 0 (0–0) | 0 (0–0) | 0 (0–0) |
| reflect, the server's CPUs | 55 (55–56) | 54 (53–55) | 86 (75–87) |
| reflect, the CPUs of Postgres, the fake model and the client | 56 (55–57) | 98 (97–98) | 68 (64–71) |
| reflect, taken by other virtual machines, all CPUs | 0 (0–0) | 0 (0–0) | 0 (0–0) |
| retain, the server's CPUs | 36 (35–38) | 15 (13–16) | 47 (45–49) |
| retain, the CPUs of Postgres, the fake model and the client | 90 (88–91) | 96 (85–99) | 96 (94–97) |
| retain, taken by other virtual machines, all CPUs | 0 (0–0) | 0 (0–0) | 0 (0–0) |

**CPU time per request, ms: median of the rounds (min–max)**

| | python | go | python-2-workers |
|---|---|---|---|
| recall, no date | 33.0 (32.8–33.6) | 15.9 (15.8–16.1) | 34.0 (32.9–34.6) |
| recall, no date: Postgres, for comparison | 42.7 (42.4–43.7) | 39.7 (39.2–40.2) | 43.6 (42.8–43.7) |
| recall, with a date | 37.6 (37.2–38.7) | 20.1 (19.8–20.3) | 38.6 (37.9–39.1) |
| recall, with a date: Postgres, for comparison | 48.7 (48.5–50.0) | 49.8 (48.7–50.0) | 49.6 (49.3–50.1) |
| reflect | 89.8 (87.9–93.8) | 48.8 (48.2–50.0) | 91.5 (88.2–96.2) |
| reflect: Postgres, for comparison | 53.3 (52.5–53.7) | 48.7 (48.6–49.7) | 53.7 (52.5–54.7) |
| retain | 25.0 (24.9–25.4) | 10.4 (10.1–10.6) | 25.7 (24.1–27.2) |
| retain: Postgres, for comparison | 40.0 (39.8–41.7) | 37.6 (35.9–38.1) | 40.9 (39.7–42.6) |
| recall, no date, concurrency 8 | 39.0 (37.3–39.6) | 18.0 (17.8–18.2) | 46.9 (44.8–49.0) |
| recall, no date, concurrency 8: Postgres, for comparison | 57.9 (57.3–58.8) | 53.4 (51.5–53.7) | 60.3 (59.3–61.2) |
| recall, with a date, concurrency 8 | 45.3 (44.1–45.9) | 22.5 (22.1–22.6) | 51.8 (49.5–53.8) |
| recall, with a date, concurrency 8: Postgres, for comparison | 65.8 (65.5–66.5) | 64.5 (63.1–64.6) | 66.8 (66.8–68.2) |
| reflect, concurrency 8 | 100.0 (98.3–102.5) | 55.6 (54.4–55.8) | 130.9 (120.0–138.9) |
| reflect, concurrency 8: Postgres, for comparison | 70.7 (69.8–71.2) | 67.7 (67.0–68.8) | 71.9 (69.8–74.2) |
| retain, concurrency 8 | 25.4 (25.1–26.2) | 10.4 (10.0–10.5) | 32.7 (30.8–34.7) |
| retain, concurrency 8: Postgres, for comparison | 61.3 (61.0–62.8) | 57.0 (55.5–61.4) | 63.5 (63.2–66.3) |
| idle, ms of CPU per second | 3.3 (3.2–3.4) | 2.7 (2.7–2.8) | 7.3 (6.7–7.9) |

**Same work: the answers compared request by request**

| | requests | identical answer | memories in both, of all (mean) | the same, worst request | the same, first 10 (mean) | memories in both with equal scores |
|---|---|---|---|---|---|---|
| python and go: recall, no date | 1200 | 0.2% | 82.9% | 53.4% | 75.6% | 100.0% |
| python and go: recall, with a date | 1200 | 0.0% | 85.8% | 52.0% | 81.7% | 100.0% |
| python and go: reflect | 1200 | 98.5% |  |  |  |  |
| python and python, two rounds: recall, no date | 960 | 0.1% | 83.7% | 53.9% | 85.7% | 100.0% |
| python and python, two rounds: recall, with a date | 960 | 0.0% | 88.4% | 63.9% | 86.9% | 100.0% |
| python and python, two rounds: reflect | 960 | 98.3% |  |  |  |  |
| python and python-2-workers: recall, no date | 1200 | 0.2% | 83.8% | 53.7% | 87.4% | 100.0% |
| python and python-2-workers: recall, with a date | 1200 | 0.0% | 89.4% | 62.7% | 89.7% | 100.0% |
| python and python-2-workers: reflect | 1200 | 98.4% |  |  |  |  |

**On disk**

| | MB (10^6 bytes) |
|---|---|
| go binary | 68.6 |
| go measured image files | 115.6 |
| go published image compressed | 29.8 |
| go published image files | 66.0 |
| python measured image files | 1355.6 |
| python published full image compressed | 1978.4 |
| python published slim image compressed | 526.3 |
| python published slim image files | 1308.9 |
| python venv | 1185.6 |

Failed requests: map[go:0 python:0 python-2-workers:0]. No sample is dropped except the warm-up requests and the first start of each server; all are in `raw.json`.
