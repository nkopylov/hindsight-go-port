Hand-written migrations above the 1.3.0 head (`kbtok1a2b3c4`): `<NNNN>_<revision>.sql`, numbered
from 0001 without gaps, each a `text/template` of `ddl.Params` (`{{.Schema}}` is the quoted schema).
A file with the line `-- hs:no-transaction` runs statement by statement outside a transaction.
How to write one and the checks it needs: docs/catchup.md, "Migrations".
