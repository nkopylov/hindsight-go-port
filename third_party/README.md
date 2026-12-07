# Third-party notices

## dateparser 1.5.1 (BSD-3-Clause, Scrapinghub) — `dateparser/LICENSE`

The recall query analyzer's date search is a Go port of parts of dateparser 1.5.1:

- `internal/temporal/dateparse/*.go`: the en/ru/de search, translation, date and relative-time parsers;
- parts of `internal/temporal` (language applicability, sentence split, timezone-token removal): the
  `dateparser/` rows of `docs/port-map.tsv`;
- `internal/temporal/dateparse/locales.json` and `internal/temporal/dateparser_data.json`: locale data for en, ru
  and de, generated from the dateparser package by `tools/temporalcorpus/locales.py`.

## Unicode CLDR 44.1.0 (Unicode License V3) — `cldr/LICENSE`

dateparser 1.5.1 builds its locale data from CLDR 44.1.0. The two generated JSON files above carry that data
(month and weekday names, relative-time words, date orders) for en, ru and de.
