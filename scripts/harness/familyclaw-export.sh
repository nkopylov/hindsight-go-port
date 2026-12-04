#!/bin/sh
# Private familyclaw corpus (plan P0.15), read-only against prod: pg_dump -Fc of the hindsight database,
# the bank's documents and retain calls, the prod recall queries, and corpus/private/{family,queries.yaml,
# .text-hashes}. Needs corpus/private/fact-questions.yaml (hand-written, private). Mac only.
# Usage: scripts/harness/familyclaw-export.sh   (writes corpus/private/** and runs/familyclaw/<date>/)
set -eu
root=$(cd "$(dirname "$0")/../.." && pwd)
. "$root/scripts/harness/familyclaw-lib.sh"
date=$(date -u +%F)
priv=$root/corpus/private
run=$root/runs/familyclaw/$date
mkdir -p "$priv" "$run"

fc_ssh "$FC_PGENV $FC_PG_BIN/pg_dump -Fc $FC_PGCONN" >"$run/familyclaw.dump.part"
mv "$run/familyclaw.dump.part" "$priv/familyclaw-$date.dump"
fc_psql -At <"$root/harness/familyclaw/export.sql" >"$run/export.json"
fc_ssh 'cd /tmp && python3 -I -' <"$root/harness/familyclaw/journal_queries.py" >"$run/journal-queries.json"
"$root/.venv-ref/bin/python" -I "$root/harness/familyclaw/build_corpus.py" \
	"$run/export.json" "$run/journal-queries.json" "$priv"

# Host and unit facts for 18-phase0-checks.md (13 §8, 14 §2): no secrets, no data.
fc_ssh 'sh -s' >"$run/prod-facts.txt" <<'EOF'
echo "unit_working_directory=$(systemctl show -p WorkingDirectory --value hindsight)"
d=$(systemctl show -p WorkingDirectory --value hindsight)
[ -e "$d/.env" ] && echo "dotenv_in_working_directory=yes" || echo "dotenv_in_working_directory=no"
echo "host_timezone=$(timedatectl show -p Timezone --value)"
echo "date_Z=$(date +%Z)"
pid=$(systemctl show -p MainPID --value hindsight)
tz=$(tr '\0' '\n' </proc/$pid/environ | sed -n 's/^TZ=//p')
echo "process_TZ=${tz:-unset}"
cd /tmp && sudo -u openclaw env -i PYTHONDONTWRITEBYTECODE=1 /home/openclaw/.hindsight-server/venv/bin/python3 -I \
	-c 'import time; print("venv_time_tzname=%s,%s" % time.tzname)'
EOF
cat "$run/prod-facts.txt"
git -C "$root" status --porcelain -- corpus/private
