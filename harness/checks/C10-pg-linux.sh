#!/usr/bin/env bash
# C10 (plan P0.17): postgres from pg0 0.18.1 exec'd directly under libfaketime on Linux: now() = clock file,
# the next transaction follows a rewrite, vector and gen_random_uuid() work. On Linux it probes the local
# install (setup-ref.sh); elsewhere it runs in an ubuntu:24.04 container (docker, e.g. OrbStack).
# Result: runs/checks/C10/result.json.
set -euo pipefail
root=$(cd "$(dirname "$0")/../.." && pwd)
out=$root/runs/checks/C10
rm -rf "$out"
mkdir -p "$out"
if [ "$(uname)" = Linux ]; then
	lib=${HSRUN_FAKETIME_LIB:-$(ls /usr/lib/*-linux-gnu/faketime/libfaketime.so.1 2>/dev/null | head -1)}
	exec bash "$root/harness/checks/c10_probe.sh" "${HSREF_PG_BIN:-$HOME/.pg0/installation/18.7.0/bin}" "$lib" "$out"
fi
command -v docker > /dev/null || { echo "C10: not Linux and no docker" >&2; exit 1; }
exec docker run --rm -v "$root/harness/checks:/checks:ro" -v "$out:/out" ubuntu:24.04 bash /checks/c10_container.sh
