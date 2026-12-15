#!/bin/sh
# Lint of the deploy kit (shellcheck); every remote script is checked as it runs: remote/common.sh + the script.
set -eu
kit=$(cd "$(dirname "$0")/.." && pwd)
cd "$kit/../.."
rc=0
shellcheck -x deploy/familyclaw/*.sh deploy/familyclaw/test/*.sh deploy/familyclaw/remote/backup.sh deploy/familyclaw/remote/invariants.sh || rc=1
for f in deploy/familyclaw/remote/*.sh; do
	case $f in */common.sh | */backup.sh | */invariants.sh) continue ;; esac
	cat deploy/familyclaw/remote/common.sh "$f" | sed '/^#!/d' | shellcheck -s sh - || {
		echo "lint: $f (with common.sh)" >&2
		rc=1
	}
done
[ "$rc" = 0 ] && echo "lint: shellcheck clean"
exit $rc
