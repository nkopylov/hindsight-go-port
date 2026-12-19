# Third-party notices

## dateparser 1.5.1 (BSD-3-Clause, Scrapinghub) — `dateparser/LICENSE`

The recall query analyzer's date search is a Go port of parts of dateparser 1.5.1:

- `internal/temporal/dateparse/*.go`: the en/ru/de search, translation, date and relative-time parsers;
- parts of `internal/temporal` (language applicability, sentence split, timezone-token removal): the
  `dateparser/` rows of `docs/port-map.tsv`;
- `internal/temporal/dateparse/locales.json` and `internal/temporal/dateparser_data.json`: locale data for en, ru
  and de, generated from the dateparser package by `tools/temporalcorpus/locales.py`.

## text2date 0.1.3 (MIT, Vectorize AI) — `text2date/LICENSE`

Recall's default query analyzer is a Go port of the text2date 0.1.3 library: `internal/text2date/*.go` ports
`text2date/runtime.py` and `text2date/resolve.py` (the `text2date/` rows of `docs/port-map.tsv`), and
`internal/text2date/weights/model.safetensors` (the hs-date-1 model) and `internal/text2date/holidays.json` are the
package's own files, unchanged. `text2date/README.md` lists their checksums.

## Unicode CLDR 44.1.0 (Unicode License V3) — `cldr/LICENSE`

dateparser 1.5.1 builds its locale data from CLDR 44.1.0. The two generated JSON files above carry that data
(month and weekday names, relative-time words, date orders) for en, ru and de.
