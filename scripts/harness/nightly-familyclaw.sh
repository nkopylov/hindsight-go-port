#!/bin/sh
# Nightly read-only check of prod familyclaw (plan P0.15, brief level 6): hsrun invariants through an SSH
# tunnel, semantic self-links = world+experience units, and reference drift (alembic head, sha256 of
# hindsight_api/**, pip freeze, Hermes plugin version). Report: counters only, in
# ~/Library/Logs/hindsight-harness/ (nightly-familyclaw-<date>.json and nightly-familyclaw.jsonl).
# Exit 0 green, 1 red, 3 skipped (no SSH: Mac offline or the agent has no key).
#
#   scripts/harness/nightly-familyclaw.sh             one run
#   scripts/harness/nightly-familyclaw.sh --install   install and load the launchd job for this checkout
#   scripts/harness/nightly-familyclaw.sh --uninstall
set -eu
root=$(cd "$(dirname "$0")/../.." && pwd)
label=org.alpenware.hindsight-harness.nightly-familyclaw
plist_src=$root/harness/launchd/$label.plist
plist_dst=$HOME/Library/LaunchAgents/$label.plist
log_dir=${HINDSIGHT_HARNESS_LOG_DIR:-$HOME/Library/Logs/hindsight-harness}
port=${FAMILYCLAW_TUNNEL_PORT:-15433}

case "${1:-}" in
--install)
	mkdir -p "$log_dir" "$HOME/Library/LaunchAgents"
	sed -e "s|@REPO@|$root|g" -e "s|@LOGDIR@|$log_dir|g" "$plist_src" >"$plist_dst"
	plutil -lint "$plist_dst"
	launchctl bootout "gui/$(id -u)/$label" 2>/dev/null || true
	launchctl bootstrap "gui/$(id -u)" "$plist_dst"
	launchctl print "gui/$(id -u)/$label" | sed -n '1,12p'
	exit 0
	;;
--uninstall)
	launchctl bootout "gui/$(id -u)/$label" 2>/dev/null || true
	rm -f "$plist_dst"
	exit 0
	;;
"") ;;
*)
	sed -n '2,10p' "$0" >&2
	exit 2
	;;
esac

. "$root/scripts/harness/familyclaw-lib.sh"
py=$root/.venv-ref/bin/python
[ -x "$py" ] || py=python3
report() { "$py" -I "$root/harness/familyclaw/nightly_report.py" "$log_dir" "$work" "$@"; }

work=$(mktemp -d "${TMPDIR:-/tmp}/nightly-familyclaw.XXXXXX")
trap 'fc_tunnel_close; rm -rf "$work"' EXIT INT TERM
echo "nightly-familyclaw: $(date -u +%FT%TZ) repo=$root"

if [ -z "$FC_AGENT" ] || ! fc_ssh true 2>"$work/ssh.err"; then
	report skipped "ssh to $FC_HOST failed: $(tr '\r\n' '  ' <"$work/ssh.err" | cut -c1-160)"
	exit 3
fi

if ! (cd "$root" && go build -o "$work/hsrun" ./cmd/hsrun) 2>"$work/build.err"; then
	report skipped "go build ./cmd/hsrun failed: $(head -c 160 "$work/build.err" | tr '\n' ' ')"
	exit 3
fi
if ! fc_tunnel_open "$port"; then
	report skipped "tunnel to $FC_HOST:5432 failed"
	exit 3
fi
"$work/hsrun" invariants --url "$(fc_url "$port")" --vector-indexes --json "$work/invariants.json" >"$work/invariants.txt" || true
fc_tunnel_close

fc_psql -At >"$work/self.txt" <<'EOF'
BEGIN READ ONLY;
SELECT (SELECT count(*) FROM memory_links WHERE link_type = 'semantic' AND from_unit_id = to_unit_id) || '|' ||
       (SELECT count(*) FROM memory_units WHERE fact_type IN ('world', 'experience'));
ROLLBACK;
EOF
fc_psql -At -c "'SELECT version_num FROM alembic_version'" >"$work/alembic.txt"
fc_venv_py <"$root/harness/familyclaw/prod_manifest.py" >"$work/manifest.sha256"
fc_ssh "cd /tmp && sudo -u openclaw env -i PYTHONDONTWRITEBYTECODE=1 $FC_VENV/bin/python3 -I -m pip freeze 2>/dev/null" >"$work/freeze.txt"
fc_ssh "sed -n 's/^version: *//p' /home/openclaw/.hermes/plugins/hindsight/plugin.yaml" >"$work/plugin.txt"

report run
