# Admin commands of 0.5.0

`hindsight-admin` now has `run-db-migration`, `repair-bank`, `rename-bank` and `reembed` of Hindsight 1.4.0, with the
same arguments, output lines and exit codes. This page says how they were checked and where they differ.

## How they were checked

[`tools/admincompare`](../../tools/admincompare/compare.py) fills one database with two banks that have rows in the
tables of a memory bank, in two schemas. It then copies the database twice, runs Hindsight's command on one copy and
the port's on the other, and compares exit code, output, every row of every table, and every index, constraint,
function, trigger and column. A stored file is compared by its content, not by how it is split into rows. Embeddings
come from a local endpoint that derives the vector from the text.

| Command | Cases | Different |
|---|---|---|
| `run-db-migration`: new and current database, tenant schema, each option, lost index | 9 | 0 |
| `repair-bank`: each option, tenant schema, unknown bank and schema, indexes of a deleted bank | 13 | 0 |
| `rename-bank`: each option, each refusal, aliases, stored files | 11 | 0 |
| `rename-bank` killed and interrupted, then run again | 4 | 1 (keys below) |
| `rename-bank` with files of a knowledge bank | 1 | 1 (files below) |
| `reembed`: other and same dimension, tenant schemas, each option, refusals, chains of commands | 14 | 0 |
| `reembed` killed and interrupted, then run again, with another model, or with the other program | 9 | 0 |
| unreachable database | 4 | 0 |

The server of the port also starts on a database that either program re-embedded, before and after `--finish`.

To repeat it, with a PostgreSQL superuser URL and a Python environment that has Hindsight 1.4.0:

```sh
python tools/admincompare/compare.py --pg URL --py-admin …/hindsight-admin --go-admin …/hindsight-admin
```

## Differences

The numbers are rows of [`deviations.md`](../deviations.md).

- **Files of a knowledge bank survive `rename-bank`** (DV-AD1). Hindsight deletes them: they are stored under the
  old id, it copies only attachments and documents, and then clears the old id's files. The port moves all files in
  the same transaction as the rows.
- **Files that cannot be found are refused** (DV-AD2) by `rename-bank` and `repair-bank --attachments`, before any
  change: with `HINDSIGHT_API_FILE_STORAGE_EXTENSION` set, the port does not know where they are. If the storage type is not set and files are missing from the
  database, it refuses too, and says how to go on if they are lost.
- **Foreign keys of a killed `rename-bank` are restored** by the next one (DV-AD3).
- **`reembed` cannot be taken for finished when it is not** (DV-AD4). Killed at one point, Hindsight's next run
  reports `already swapped` while the old vectors are in place.
- **`reembed` run again after the swap** builds indexes that an interrupted run left out (DV-AD5).
- **`--batch-size` below 1** is refused (DV-AD6).
- **`repair-bank --all`** cannot drop the indexes of a bank created while it runs (DV-AD7).

## Limits, the same in Hindsight

- `reembed` covers memories and mental models. The passages of a knowledge bank keep their vectors.
- `rename-bank` holds locks on the rows of the bank until all of them are moved. Clients that still use the old id
  get a 404 or, if they create banks on demand, a new empty bank.
- An error is one line in the port and a traceback in Hindsight. The exit code is 1 in both.

`run-db-migration` migrates from Hindsight 1.3.0 and later, like the server of the port.
