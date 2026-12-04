#!/usr/bin/env bash
# C7 (plan P0.19a): wire shape of the recorded chat bodies under recordings/pilot (or $1).
# Result: runs/checks/C7/result.json.
set -euo pipefail
cd "$(dirname "$0")/../.."
exec python3 -I harness/checks/c7_chat_wire.py "${1:-recordings/pilot}" runs/checks/C7/result.json
