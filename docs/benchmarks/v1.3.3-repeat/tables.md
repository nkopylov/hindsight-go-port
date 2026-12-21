
2026-12-21T15:19:32Z; hindsight-api-slim 1.3.3 on Python 3.11.18; Go port at `6afd2536a6a2cdb3778fb87c8ba8df7338bef5ff`.
AMD EPYC 9V74 80-Core Processor, Docker with 4 CPUs; PostgreSQL 18.7 (Debian 18.7-1.pgdg12+2); 5 rounds.
Bank: 1664 facts and 1126 observations. CPUs of the server: 0,1; of Postgres, the fake model and the client: 2,3. Other running containers: 0. Load average before each round: 1.48, 1.35, 2.70, 2.35, 2.03, 2.93, 2.29, 1.81, 2.70, 4.02, 2.49, 2.94, 2.81, 2.07, 2.96.

**Start to first answer on /health, seconds: median (min–max)**

| | python | go | python-2-workers |
|---|---|---|---|
| seeded database, 12 starts | 3.32 (3.31–3.37) | 1.51 (1.49–1.54) | – |
| empty database, 5 starts | 3.86 (3.72–3.91) | 1.62 (1.60–1.63) | – |

**Memory, MB (10^6 bytes): median of the rounds (min–max)**

| | python | go | python-2-workers |
|---|---|---|---|
| idle after start, RSS, all processes | 361 (360–361) | 141 (137–152) | 875 (874–875) |
| idle after start, RSS, main process | 303 (303–303) | 141 (137–152) | 140 (140–140) |
| idle after start, PSS, all processes | 344 (344–345) | 141 (137–152) | 763 (762–763) |
| after the first recall, RSS, all processes | 416 (415–416) | 143 (142–154) | 930 (929–930) |
| after the first recall, RSS, main process | 355 (355–356) | 143 (142–154) | 140 (140–140) |
| after the first recall, PSS, all processes | 399 (399–399) | 143 (142–154) | 817 (816–818) |
| at the end of the load, RSS, all processes | 459 (458–461) | 190 (190–192) | 1047 (1044–1049) |
| at the end of the load, RSS, main process | 398 (397–400) | 190 (190–192) | 140 (140–140) |
| at the end of the load, PSS, all processes | 443 (441–444) | 190 (190–192) | 926 (924–929) |
| idle after the load, RSS, all processes | 459 (458–461) | 190 (190–192) | 1047 (1044–1049) |
| idle after the load, RSS, main process | 398 (397–400) | 190 (190–192) | 140 (140–140) |
| idle after the load, PSS, all processes | 443 (441–444) | 190 (190–192) | 926 (924–929) |

**Latency, one request at a time, ms**

| | python | go | python-2-workers |
|---|---|---|---|
| recall, no date, p50 of 400 | 62.2 | 47.8 | 62.8 |
| recall, no date, p95 of 400 | 69.9 | 56.1 | 71.7 |
| recall, no date, max of 400 | 78.3 | 67.2 | 77.6 |
| recall, no date, p50 of each round (min–max) | 62.1 (61.0–64.2) | 47.7 (47.3–49.2) | 62.4 (61.9–65.5) |
| recall, with a date, p50 of 400 | 71.1 | 56.5 | 71.7 |
| recall, with a date, p95 of 400 | 85.8 | 71.4 | 87.2 |
| recall, with a date, max of 400 | 95.0 | 92.2 | 106.7 |
| recall, with a date, p50 of each round (min–max) | 70.7 (70.5–73.0) | 55.9 (55.7–58.9) | 70.7 (70.2–75.7) |
| reflect, p50 of 400 | 142.8 | 100.1 | 143.1 |
| reflect, p95 of 400 | 164.7 | 115.3 | 164.8 |
| reflect, max of 400 | 181.1 | 131.3 | 178.4 |
| reflect, p50 of each round (min–max) | 141.8 (141.0–150.7) | 99.3 (98.5–105.8) | 141.8 (139.3–152.6) |
| retain, p50 of 400 | 60.4 | 43.9 | 59.9 |
| retain, p95 of 400 | 76.2 | 50.5 | 76.6 |
| retain, max of 400 | 157.4 | 93.7 | 176.8 |
| retain, p50 of each round (min–max) | 59.6 (59.4–65.4) | 43.2 (43.0–46.5) | 59.7 (59.3–61.9) |
| first recall after a start | 195 (191–201) | 63 (63–67) | 193 (192–202) |

**Concurrency 8: requests per second, median of the rounds (min–max), and latency in ms**

| | python | go | python-2-workers |
|---|---|---|---|
| recall, no date, requests/s | 28 (27–29) | 31 (29–31) | 30 (28–30) |
| recall, no date, p50 | 282.7 | 250.3 | 259.6 |
| recall, no date, p95 | 384.3 | 344.7 | 375.2 |
| recall, with a date, requests/s | 25 (25–26) | 27 (25–27) | 27 (26–27) |
| recall, with a date, p50 | 305.4 | 287.9 | 291.8 |
| recall, with a date, p95 | 411.7 | 388.4 | 402.4 |
| reflect, requests/s | 12 (11–12) | 18 (17–18) | 14 (13–14) |
| reflect, p50 | 689.5 | 449.3 | 589.0 |
| reflect, p95 | 819.3 | 558.7 | 796.3 |
| retain, requests/s | 30 (26–31) | 32 (23–33) | 29 (27–30) |
| retain, p50 | 264.6 | 252.1 | 265.6 |
| retain, p95 | 355.7 | 453.9 | 407.4 |

**How busy the CPUs were at concurrency 8, %: median of the rounds (min–max)**

| | python | go | python-2-workers |
|---|---|---|---|
| recall, no date, the server's CPUs | 51 (50–55) | 29 (29–29) | 66 (60–68) |
| recall, no date, the CPUs of Postgres, the fake model and the client | 84 (82–89) | 99 (99–99) | 92 (87–94) |
| recall, no date, taken by other virtual machines, all CPUs | 0 (0–0) | 0 (0–0) | 0 (0–0) |
| recall, with a date, the server's CPUs | 54 (53–55) | 31 (31–31) | 65 (61–67) |
| recall, with a date, the CPUs of Postgres, the fake model and the client | 86 (84–87) | 99 (99–99) | 92 (90–94) |
| recall, with a date, taken by other virtual machines, all CPUs | 0 (0–0) | 0 (0–0) | 0 (0–0) |
| reflect, the server's CPUs | 55 (54–56) | 48 (48–49) | 84 (75–84) |
| reflect, the CPUs of Postgres, the fake model and the client | 58 (54–58) | 97 (97–97) | 71 (66–73) |
| reflect, taken by other virtual machines, all CPUs | 0 (0–0) | 0 (0–0) | 0 (0–0) |
| retain, the server's CPUs | 36 (35–38) | 15 (11–18) | 42 (40–45) |
| retain, the CPUs of Postgres, the fake model and the client | 93 (87–93) | 100 (71–100) | 94 (85–98) |
| retain, taken by other virtual machines, all CPUs | 0 (0–0) | 0 (0–0) | 0 (0–0) |

**CPU time per request, ms: median of the rounds (min–max)**

| | python | go | python-2-workers |
|---|---|---|---|
| recall, no date | 31.2 (30.7–32.2) | 17.1 (16.9–17.5) | 31.4 (31.3–33.1) |
| recall, no date: Postgres, for comparison | 41.0 (40.7–42.3) | 44.1 (44.0–45.7) | 41.5 (41.2–43.8) |
| recall, with a date | 35.6 (35.5–36.8) | 20.7 (20.5–21.5) | 36.0 (35.5–38.9) |
| recall, with a date: Postgres, for comparison | 46.7 (46.5–48.0) | 50.4 (49.8–53.5) | 46.7 (46.6–49.9) |
| reflect | 82.8 (82.6–89.8) | 47.0 (46.2–48.4) | 83.4 (82.3–90.3) |
| reflect: Postgres, for comparison | 51.2 (50.9–53.6) | 53.0 (52.5–56.5) | 51.1 (50.7–54.0) |
| retain | 22.7 (22.7–26.2) | 9.8 (9.7–10.5) | 22.9 (22.7–23.8) |
| retain: Postgres, for comparison | 37.9 (37.7–40.3) | 35.5 (35.2–40.0) | 39.3 (37.6–40.9) |
| recall, no date, concurrency 8 | 36.2 (35.8–37.7) | 18.8 (18.7–20.2) | 43.4 (41.0–45.9) |
| recall, no date, concurrency 8: Postgres, for comparison | 56.2 (55.5–57.7) | 59.7 (59.4–64.3) | 57.4 (56.5–60.2) |
| recall, with a date, concurrency 8 | 41.2 (40.9–42.5) | 23.0 (22.7–23.8) | 48.1 (45.0–50.8) |
| recall, with a date, concurrency 8: Postgres, for comparison | 63.1 (62.9–65.0) | 69.3 (68.8–74.2) | 64.0 (63.6–68.1) |
| reflect, concurrency 8 | 92.4 (90.8–100.6) | 53.1 (52.8–55.6) | 119.7 (112.8–129.6) |
| reflect, concurrency 8: Postgres, for comparison | 67.5 (67.2–70.6) | 74.5 (74.3–79.9) | 69.2 (68.0–73.6) |
| retain, concurrency 8 | 22.8 (22.3–26.1) | 10.1 (10.0–10.8) | 29.1 (26.5–30.8) |
| retain, concurrency 8: Postgres, for comparison | 57.1 (56.3–61.3) | 57.5 (55.8–59.6) | 60.0 (59.0–62.8) |
| idle, ms of CPU per second | 3.3 (3.3–3.5) | 2.9 (2.6–2.9) | 6.8 (6.6–7.2) |

**Same work: the answers compared request by request**

| | requests | identical answer | memories in both, of all (mean) | the same, worst request | the same, first 10 (mean) | memories in both with equal scores |
|---|---|---|---|---|---|---|
| python and go: recall, no date | 1200 | 0.2% | 82.6% | 51.9% | 74.2% | 100.0% |
| python and go: recall, with a date | 1200 | 0.0% | 85.6% | 48.4% | 81.7% | 100.0% |
| python and go: reflect | 1200 | 99.2% |  |  |  |  |
| python and python, two rounds: recall, no date | 960 | 0.1% | 83.4% | 53.6% | 83.4% | 100.0% |
| python and python, two rounds: recall, with a date | 960 | 0.0% | 88.0% | 62.5% | 88.1% | 100.0% |
| python and python, two rounds: reflect | 960 | 99.2% |  |  |  |  |
| python and python-2-workers: recall, no date | 1200 | 0.2% | 84.2% | 53.9% | 86.8% | 100.0% |
| python and python-2-workers: recall, with a date | 1200 | 0.0% | 90.0% | 61.5% | 91.5% | 100.0% |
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
