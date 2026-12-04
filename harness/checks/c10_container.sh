#!/usr/bin/env bash
# C10 inside a fresh Ubuntu 24.04 container (the production OS): libfaketime from apt, PG 18.7 unpacked by
# pg0-embedded 0.18.1 from PyPI, then c10_probe.sh as an unprivileged user. Called by C10-pg-linux.sh.
set -euo pipefail
export DEBIAN_FRONTEND=noninteractive
apt-get update -qq > /dev/null
apt-get install -y -qq faketime python3-venv locales > /dev/null
sed -i 's/^# *en_US.UTF-8/en_US.UTF-8/' /etc/locale.gen && locale-gen > /dev/null
useradd -m -s /bin/bash hs
rc=0
su hs -c '
set -euo pipefail
python3 -m venv ~/venv
~/venv/bin/pip install -q pg0-embedded==0.18.1
pg0=$(ls ~/venv/lib/python3*/site-packages/pg0/bin/pg0)
"$pg0" start --name c10 --data-dir ~/c10-unpack > /dev/null
"$pg0" stop --name c10 > /dev/null
"$pg0" drop --force --name c10 > /dev/null
lib=$(ls /usr/lib/*-linux-gnu/faketime/libfaketime.so.1)
bash /checks/c10_probe.sh ~/.pg0/installation/18.7.0/bin "$lib" /tmp/c10-out
' || rc=$?
cp /tmp/c10-out/result.json /out/result.json
exit "$rc"
