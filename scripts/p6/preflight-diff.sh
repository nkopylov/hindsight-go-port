#!/usr/bin/env bash
# P6.0 preflight: read-only facts of familyclaw that a Go-only topology depends on, as KEY=VALUE lines,
# compared with a baseline (default scripts/p6/preflight.baseline, the facts of 2026-12-15). Exit 0 when every
# baseline key has the same value, 1 when one differs (listed), 2 when the collection failed.
# Secrets are never printed: env values only for an allowlist of non-secret names. Keys under info.* are shown,
# not compared.
#
#   scripts/p6/preflight-diff.sh [--baseline FILE] [--out FILE]      (MAC-ONLY: ssh familyclaw)
set -euo pipefail

root=$(cd "$(dirname "$0")/../.." && pwd)
baseline=$root/scripts/p6/preflight.baseline
out=
while [ $# -gt 0 ]; do
	case $1 in
	--baseline) baseline=$2; shift 2 ;;
	--out) out=$2; shift 2 ;;
	*) echo "usage: $0 [--baseline FILE] [--out FILE]" >&2; exit 2 ;;
	esac
done
# shellcheck source=scripts/harness/familyclaw-lib.sh
. "$root/scripts/harness/familyclaw-lib.sh"
tmp=$(mktemp -d)
trap '/bin/rm -rf "$tmp"' EXIT

fc_ssh 'bash -s' >"$tmp/facts" 2>"$tmp/err" <<'EOF' || { cat "$tmp/err" >&2; exit 2; }
set -u
FC=/home/openclaw
V=$FC/.hindsight-server/venv
PG0=$V/lib/python3.12/site-packages/pg0/bin/pg0
kv() { printf '%s=%s\n' "$1" "$2"; }
prop() { systemctl show -p "$2" --value "$1" 2>/dev/null; }
kv host.arch "$(uname -m)"
kv host.os "$(. /etc/os-release; echo "$PRETTY_NAME")"
kv host.cpus "$(nproc)"
kv host.mem_total_mb "$(free -m | awk '/^Mem:/{print $2}')"
kv host.swap_total_mb "$(free -m | awk '/^Swap:/{print $2}')"
kv info.mem_available_mb "$(free -m | awk '/^Mem:/{print $7}')"
kv info.disk_avail_root "$(df -h / | awk 'NR==2{print $4}')"
kv access.ssh_user "$(id -un)"
kv access.openclaw_sudo_nopasswd_all "$(sudo -l -U openclaw 2>/dev/null | grep -q 'NOPASSWD: ALL' && echo yes || echo no)"
kv access.openclaw_linger "$(loginctl show-user openclaw -p Linger --value 2>/dev/null)"
for u in hindsight hindsight-go hsfront hermes-gateway hermes-dashboard; do
	kv "unit.$u.state" "$(systemctl is-enabled "$u" 2>/dev/null)/$(systemctl is-active "$u" 2>/dev/null)"
	kv "unit.$u.user" "$(prop "$u" User)"
	kv "unit.$u.workdir" "$(prop "$u" WorkingDirectory)"
	kv "unit.$u.memory_max" "$(prop "$u" MemoryMax)"
	kv "info.unit.$u.memory_current" "$(prop "$u" MemoryCurrent)"
done
kv unit.hindsight.exec "$(systemctl cat hindsight 2>/dev/null | sed -n 's/^ExecStart=//p' | head -1)"
kv unit.hindsight.envfiles "$(systemctl cat hindsight 2>/dev/null | sed -n 's/^EnvironmentFile=//p' | paste -sd, -)"
kv unit.hindsight.dropins "$(systemctl show -p DropInPaths --value hindsight)"
kv unit.hindsight.kill_mode "$(prop hindsight KillMode)"
kv unit.hermes-gateway.user_unit_enabled "$(sudo -u openclaw XDG_RUNTIME_DIR=/run/user/$(id -u openclaw) systemctl --user is-enabled hermes-gateway 2>/dev/null)"
d=$(prop hindsight WorkingDirectory); found=absent
while [ -n "$d" ]; do [ -f "$d/.env" ] && { found="$d/.env"; break; }; [ "$d" = / ] && break; d=$(dirname "$d"); done
kv python.dotenv "$found"
kv python.env_names "$(grep -v '^[[:space:]]*#' $FC/.hindsight-server/env | grep = | cut -d= -f1 | sort | paste -sd, -)"
for n in HINDSIGHT_API_HOST HINDSIGHT_API_PORT HINDSIGHT_API_LLM_PROVIDER HINDSIGHT_API_LLM_MODEL HINDSIGHT_API_EMBEDDINGS_PROVIDER \
	HINDSIGHT_API_EMBEDDINGS_OPENROUTER_MODEL HINDSIGHT_API_RERANKER_PROVIDER HINDSIGHT_API_ENABLE_RERANKING \
	HINDSIGHT_API_ENABLE_TEXT_SEARCH HINDSIGHT_API_QUERY_ANALYZER_LANGUAGES HINDSIGHT_API_DATABASE_URL HF_HOME; do
	kv "python.env.$n" "$(grep "^$n=" $FC/.hindsight-server/env | tail -1 | cut -d= -f2-)"
done
kv go.env_names "$(grep -v '^[[:space:]]*#' $FC/.hindsight-go/env 2>/dev/null | grep = | cut -d= -f1 | sort | paste -sd, -)"
kv go.release "$(readlink $FC/.hindsight-go/current)"
kv go.worker_env "$([ -f $FC/.hindsight-go/worker.env ] && cut -d= -f1 $FC/.hindsight-go/worker.env | paste -sd, - || echo absent)"
kv python.version "$($V/bin/python3 -V 2>&1)"
fr=$(cd /tmp && sudo -u openclaw env -i PYTHONDONTWRITEBYTECODE=1 $V/bin/python3 -I -m pip freeze 2>/dev/null | sort -f)
kv python.freeze_count "$(printf '%s\n' "$fr" | grep -c '==')"
kv python.freeze_sha256 "$(printf '%s\n' "$fr" | sha256sum | cut -c1-16)"
kv python.hindsight_api_slim "$(printf '%s\n' "$fr" | sed -n 's/^hindsight-api-slim==//p')"
kv python.pg0_embedded "$(printf '%s\n' "$fr" | sed -n 's/^pg0-embedded==//p')"
kv pg0.binary "$([ -x "$PG0" ] && echo "$PG0" || echo missing)"
kv pg0.binary_version "$("$PG0" --version 2>/dev/null)"
kv pg0.on_path "$(sudo -u openclaw bash -lc 'command -v pg0' 2>/dev/null || echo no)"
kv pg0.installation "$(ls $FC/.pg0/installation 2>/dev/null | paste -sd, -)"
kv pg0.instances "$(ls $FC/.pg0/instances 2>/dev/null | paste -sd, -)"
pm=$(sed -n 's/.*"pid": *\([0-9]*\).*/\1/p' $FC/.pg0/instances/hindsight/instance.json 2>/dev/null)
kv pg0.instance_port "$(sed -n 's/.*"port": *\([0-9]*\).*/\1/p' $FC/.pg0/instances/hindsight/instance.json 2>/dev/null)"
if [ -n "$pm" ] && [ -d "/proc/$pm" ]; then
	kv pg0.postmaster_user "$(ps -o user= -p "$pm")"
	kv pg0.postmaster_ppid "$(ps -o ppid= -p "$pm" | tr -d ' ')"
	kv pg0.postmaster_cgroup "$(cut -d: -f3 /proc/$pm/cgroup)"
	kv pg0.postmaster_fsync_off "$(tr '\0' ' ' </proc/$pm/cmdline | grep -q ' -F ' && echo yes || echo no)"
else
	kv pg0.postmaster_user "not-running"
fi
kv info.postgres_rss_kb "$(ps -eo rss,args | awk '/[p]ostgres/{s+=$1} END{print s}')"
q() { cd /tmp && PGPASSWORD=hindsight PGOPTIONS="-c default_transaction_read_only=on" $FC/.pg0/installation/18.7.0/bin/psql -X -q -A -t -h 127.0.0.1 -p 5432 -U hindsight -d hindsight -c "$1" 2>/dev/null; }
kv db.server_version "$(q 'SHOW server_version')"
kv db.alembic "$(q 'SELECT version_num FROM public.alembic_version')"
kv db.schemas "$(q "SELECT string_agg(nspname, ',' ORDER BY nspname) FROM pg_namespace WHERE nspname NOT LIKE 'pg\_%' AND nspname <> 'information_schema'")"
kv db.extensions "$(q "SELECT string_agg(extname||' '||extversion, ',' ORDER BY extname) FROM pg_extension")"
kv info.db.banks "$(q 'SELECT count(*) FROM public.banks')"
kv info.db.memory_units "$(q 'SELECT count(*) FROM public.memory_units')"
kv info.db.mental_models "$(q 'SELECT count(*) FROM public.mental_models')"
kv info.db.webhooks "$(q 'SELECT count(*) FROM public.webhooks')"
P=$FC/.hermes/plugins/hindsight
kv hermes.plugin_version "$(sed -n 's/^version: *//p' $P/plugin.yaml)"
kv hermes.plugin_sha "$(sed -n 's/.*"sha": *"\([0-9a-f]\{12\}\).*/\1/p' $P/.hermes-catalog.json)"
kv hermes.hindsight_client "$(find $FC/.hermes -maxdepth 8 -type d -name 'hindsight_client-*.dist-info' 2>/dev/null | sed 's/.*hindsight_client-\(.*\)\.dist-info/\1/' | sort -u | paste -sd, -)"
kv hermes.api_url "$(python3 -c 'import json;print(json.load(open("/home/openclaw/.hermes/hindsight/config.json")).get("api_url"))')"
kv hermes.config_keys "$(python3 -c 'import json;print(",".join(sorted(json.load(open("/home/openclaw/.hermes/hindsight/config.json")))))')"
kv hermes.plugins_auto_apply "$(python3 -c 'import yaml;c=yaml.safe_load(open("/home/openclaw/.hermes/config.yaml"));print((c.get("plugins") or {}).get("auto_apply", "unset"))' 2>/dev/null || echo unknown)"
kv hermes.hindsight_mcp_server "$(grep -c -E '127\.0\.0\.1:888[0-9]' $FC/.hermes/config.yaml)"
EOF

[ -n "$out" ] && cp "$tmp/facts" "$out"
cat "$tmp/facts"
status=0
while IFS= read -r line; do
	case $line in '' | '#'*) continue ;; esac
	k=${line%%=*}
	want=${line#*=}
	got=$(grep -m1 "^$k=" "$tmp/facts" | cut -d= -f2- || true)
	if [ "$got" != "$want" ]; then
		echo "CHANGED $k: baseline '$want', now '$got'" >&2
		status=1
	fi
done <"$baseline"
[ "$status" = 0 ] && echo "preflight-diff: every baseline fact unchanged ($(grep -c '^[a-z]' "$baseline") keys)" >&2
exit "$status"
