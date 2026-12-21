#!/bin/sh
# Read-only checks before a deploy. Args: ARCH (uname -m the build targets). Prints key=value facts.
want_arch=$1
fail() {
	echo "preflight: $*" >&2
	exit 1
}
arch=$(uname -m)
[ "$arch" = "$want_arch" ] || fail "server is $arch, the build is for $want_arch"
[ "$(topology)" = go-only ] || unit_exists hindsight.service || fail "hindsight.service is not installed"
[ -f "$PY_ENV" ] || fail "$PY_ENV is missing"
if grep -q '^HINDSIGHT_API_DATABASE_URL=' "$PY_ENV"; then
	fail "$PY_ENV sets HINDSIGHT_API_DATABASE_URL; the kit assumes Python starts pg0"
fi
[ -x "$PG_BIN/pg_dump" ] && [ -x "$PG_BIN/pg_restore" ] && [ -x "$PG_BIN/psql" ] || fail "no pg_dump/pg_restore/psql in $PG_BIN"
[ -z "$(stray_dotenv)" ] || fail "$(stray_dotenv) would override the env files of the unit; move its keys there"
command -v curl >/dev/null || fail "curl is missing"
id openclaw >/dev/null 2>&1 || fail "user openclaw is missing"
prev=$(readlink "$GO_HOME/current" 2>/dev/null || true)
echo "arch=$arch"
echo "prev_release=${prev##*/}"
echo "topology=$(topology)"
echo "python_env_port=$(sed -n 's/^HINDSIGHT_API_PORT=//p' "$PY_ENV")"
for u in hindsight.service hindsight-go.service hsfront.service; do
	echo "$u=$(systemctl is-active "$u" 2>/dev/null || true)"
done
echo "mem_available_mb=$(awk '/^MemAvailable:/ {print int($2 / 1024)}' /proc/meminfo)"
echo "disk_free_root_mb=$(df -Pm /root | awk 'NR == 2 {print $4}')"
