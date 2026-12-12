#!/bin/sh
# Sets HSFRONT_PYTHON_ROUTES (from the environment) in $GO_HOME/hsfront.env after hsfront -check accepts it,
# then restarts hsfront only. When hsfront does not come back healthy, the previous file is restored.
f=$GO_HOME/hsfront.env
routes=$HSFRONT_PYTHON_ROUTES
"$GO_HOME/current/hsfront" -check -python-routes "$routes"
[ -f "$f" ] && cp -p "$f" "$f.prev"
{
	grep -v '^HSFRONT_PYTHON_ROUTES=' "$f" 2>/dev/null || true
	printf 'HSFRONT_PYTHON_ROUTES="%s"\n' "$routes"
} >"$f.new"
chown openclaw:openclaw "$f.new"
chmod 0644 "$f.new"
mv "$f.new" "$f"
systemctl restart hsfront.service
if ! wait_http http://127.0.0.1:8888/healthz 60; then
	echo "pin: hsfront not healthy; restoring the previous $f" >&2
	if [ -f "$f.prev" ]; then mv "$f.prev" "$f"; else rm -f "$f"; fi
	systemctl restart hsfront.service
	exit 1
fi
rm -f "$f.prev"
echo "pin: hsfront restarted; pinned to Python: ${routes:-none}"
