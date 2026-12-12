#!/usr/bin/env bash
# G6.3 backup cross-compatibility (plan phase 6, P6.3): Python and Go hindsight-admin backups of one
# source restore under both (py->py, py->go, go->py, go->go); each restored database equals the source
# (hsdump policy diff, rows of every backed-up table, identity sequences); the two manifests are equal
# without created_at; a backup with an extra column restores under both, one with a changed column type
# fails under both with the same text and leaves the target untouched.
#
#   scripts/p6/backup-xcompat.sh [--source synthetic]                      (CLOUD-OK)
#   scripts/p6/backup-xcompat.sh --source familyclaw-copy --dump FILE      (MAC-ONLY, P6.12; FILE stays private)
#
# Report: out/p6/backup-xcompat/report.json. Scratch (cluster, zips): runs/backup-xcompat, removed on success.
set -euo pipefail

root=$(cd "$(dirname "$0")/../.." && pwd)
cd "$root"
bin=runs/backup-xcompat-bin
mkdir -p "$bin"
go build -o "$bin/" ./cmd/hindsight-admin ./tools/backupxcompat
status=0
"$bin/backupxcompat" --go-admin "$bin/hindsight-admin" "$@" || status=$?
/bin/rm -rf "$bin"
exit "$status"
