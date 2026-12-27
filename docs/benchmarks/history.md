# Benchmarks of earlier versions

For the current version see [benchmarks](../benchmarks.md). v0.13.1 and v0.13.2 were measured against Hindsight 1.4.1, the versions before
them against 1.3.3.

Median time of each version against Python in the same run. The machines differ, so compare the percentages and not the
milliseconds of different runs. All tables are in [folders of this directory](.).

| | v0.3.0 | v0.3.1 | v0.8.0 | v0.9.0 | v0.10.0 | v0.11.0 | v0.12.0 | v0.13.0 | v0.13.1 | v0.13.2 |
|---|---|---|---|---|---|---|---|---|---|---|
| Recall, no date | 26% slower | 26% faster | 43% faster | 42% faster | 41% faster | 44% faster | 44% faster | 40% faster | 44% faster | 46% faster |
| Recall, with a date | 31% slower | 23% faster | 42% faster | 41% faster | 42% faster | 42% faster | 41% faster | 40% faster | 42% faster | 44% faster |
| Reflect | 50% slower | 30% faster | 44% faster | 44% faster | 44% faster | 45% faster | 44% faster | 45% faster | 45% faster | 47% faster |
| Retain | 26% faster | 29% faster | 34% faster | 33% faster | 34% faster | 30% faster | 34% faster | 37% faster | 34% faster | 33% faster |
| Memory after start | 141 MB | 145 MB | 93 MB | 95 MB | 94 MB | 94 MB | 94 MB | 95 MB | 94 MB | 84 MB |
| Start, database ready | 1.96 s | 1.15 s | 0.2 s | 0.2 s | 0.2 s | 0.2 s | 0.2 s | 0.1 s | 0.2 s | 0.1 s |

v0.3.1 was measured twice on one day, on two machines ([first](v1.3.3/tables.md),
[second](v1.3.3-repeat/tables.md)); the second gave 23%, 21%, 30% and 27%. In that run Python was better in one
figure: retain with 8 requests at a time, p95, 356 ms against 454 ms. Postgres is the limit there.

## The release v0.3.0

v0.3.0 is **slower than Python** at recall and reflect. The same benchmark, with the port built from the tag `v0.3.0`
(2026-12-21, AMD EPYC 7763; [tables](v0.3.0/tables.md), [samples](v0.3.0/raw.json)):

| | Hindsight (Python) 1.3.3 | Port v0.3.0 | Port against Python |
|---|---|---|---|
| Recall, no date, p50 | 81.1 ms | 102 ms | 26% slower |
| Recall, with a date, p50 | 92.8 ms | 122 ms | 31% slower |
| Reflect, p50 | 190 ms | 284 ms | 50% slower |
| Retain, p50 | 81.8 ms | 60.4 ms | 26% faster |
| CPU time per recall, no date / with a date | 43.0 / 47.7 ms | 67.4 / 80.0 ms | 1.6 / 1.7 times as much |
| CPU time per reflect | 115 ms | 232 ms | 2.0 times as much |
| CPU time per retain | 32.9 ms | 16.6 ms | half |
| Memory, idle after start | 360 MB | 141 MB | 2.6× better |
| Start, database ready | 4.48 s | 1.96 s | 2.3× better |

Compare the columns of this table, not the milliseconds of two tables. The
[catch-up log](../catchup-log.md#l3-text2date) lists what was changed since.
