# shellcheck shell=bash disable=SC2154
# Sourced by drill.sh --upgrade once the family copy is in pg0 and re-embedded: the v0.3.0 rollout of the catch-up
# to 1.3.3 (plan stage 4, D-3) on that copy, with the kit as the runbook uses it.
#   go-only v0.2.1 as on prod since P6.17 (no Python) -> snapshot: recall, invariants, row counts ->
#   install.sh --release of a v0.3.0 candidate built from this tree (pre-deploy dump, migrations to 987888d4c7fa on
#   start) -> compare and canary -> v0.2.1 on the migrated schema must refuse and change nothing ->
#   restore.sh --release v0.2.1 of the pre-deploy dump: everything equals the snapshot -> a failed activation of the
#   candidate (MCP turned off), which install.sh must undo by itself.
from=v0.2.1
cand=v0.3.0-rc1
old_head=kbtok1a2b3c4
new_head=987888d4c7fa
gohome=/home/openclaw/.hindsight-go
pgdata=/home/openclaw/.pg0/instances/hindsight/data

# the candidate as a release archive with checksums, as goreleaser names it; install.sh reads it from file://
rel=$out/release/$cand
mkdir -p "$rel/files"
GOOS=linux GOARCH=$DF_GOARCH CGO_ENABLED=0 go build -trimpath \
	-ldflags "-s -w -X github.com/nkopylov/hindsight-go-port/internal/version.Build=${cand#v}" \
	-o "$rel/files/" ./cmd/hindsight-api ./cmd/hsfront ./cmd/hindsight-admin
archive=hindsight-go-port_${cand#v}_linux_$DF_GOARCH.tar.gz
COPYFILE_DISABLE=1 tar -czf "$rel/$archive" -C "$rel/files" hindsight-api hsfront hindsight-admin
(cd "$rel" && shasum -a 256 "$archive" >checksums.txt)
base=file://$out/release

same() { cmp -s "$priv/snap-$1.txt" "$priv/snap-$2.txt"; }
ndiff() { paste -d '\t' "$priv/snap-$1.txt" "$priv/snap-$2.txt" | awk -F '\t' '$1 != $2' | wc -l | tr -d ' '; }
inv() { # NAME: the nightly invariants check now; its per-invariant rows in $priv/inv-NAME.json
	in_c 'systemctl start hindsight-invariants.service' || return 1
	in_c 'cat /var/lib/hindsight-invariants/last.json' | jq -S '{summary, results: [.results[] | {schema, name, rows, skipped}]}' >"$priv/inv-$1.json"
}
inv_summary() { jq -r .summary "$priv/inv-$1.json"; }
status_of() { # NAME: status.sh --expect go-only into $out/status-NAME.txt
	"$kit/status.sh" --expect go-only >"$out/status-$1.txt" 2>&1
}
fact_is() { grep -qx "$2	$3" "$out/status-$1.txt"; } # NAME KEY VALUE
no_postmaster() {
	local n=0
	while in_c "[ -f $pgdata/postmaster.pid ]"; do
		n=$((n + 1))
		[ "$n" -lt 60 ] || return 1
		sleep 1
	done
}
pg0cli() { in_c "runuser -u openclaw -- env HOME=/home/openclaw $gohome/bin/pg0 $1 --name hindsight >/dev/null"; }
dbsum() { # NAME: sha256 of a plain pg_dump (every table, without the rows of llm_requests) with Go stopped
	pg0cli start
	in_c "PGPASSWORD=hindsight $PG_BIN/pg_dump -h 127.0.0.1 -p 5432 -U hindsight -d hindsight --restrict-key=drill --exclude-table-data=llm_requests | sha256sum" >"$priv/db-$1.sha"
	pg0cli stop
	no_postmaster
}
point() { in_c "ln -sfn releases/$1 $gohome/current.new && chown -h openclaw:openclaw $gohome/current.new && mv -T $gohome/current.new $gohome/current"; }

# prod since P6.17: go-only, pg0 binary copied out of the venv, then the venv and both Python-side units deleted
in_c "install -d -o openclaw -g openclaw -m 0750 $gohome $gohome/bin && install -o openclaw -g openclaw -m 0755 $pg0 $gohome/bin/pg0 && echo go-only >$gohome/topology"
in_c 'rm -rf /home/openclaw/.hindsight-server/venv /etc/systemd/system/hindsight.service && systemctl daemon-reload'
check "as on prod: go-only marker, no venv, no hindsight.service, the env file kept" \
	"in_c '[ ! -e /home/openclaw/.hindsight-server/venv ] && [ ! -e /etc/systemd/system/hindsight.service ] && [ -f /home/openclaw/.hindsight-server/env ]'"

# 1. v0.2.1 go-only, from the published release
"$kit/install.sh" --release "$from" >"$out/install-from.txt" 2>&1 && r=0 || r=$?
check "install.sh --release $from in go-only without Python: exit 0" "[ $r = 0 ]"
[ "$r" = 0 ] || die "install.sh --release $from failed ($out/install-from.txt)"
in_c 'systemctl enable -q --now hs-probe.service'
status_of from && r=0 || r=$?
check "status.sh --expect go-only: $from, alembic $old_head, Python units not-found" \
	"[ $r = 0 ] && fact_is from release $from && fact_is from alembic_version $old_head && fact_is from hsfront.service_enabled not-found"
check "the activation did not bring back hsfront.service or the Python port drop-in" \
	"in_c '[ ! -e /etc/systemd/system/hsfront.service ] && [ ! -e /etc/systemd/system/hindsight.service.d ]'"

# 2. the snapshot
counts "$priv/counts-from.txt"
snap from
inv from && r=0 || r=$?
check "$from: invariants $(inv_summary from 2>/dev/null)" "[ $r = 0 ]"
check "$from: $(wc -l <"$priv/snap-from.txt" | tr -d ' ') recalls, $(grep -cv '^\[\]$' "$priv/snap-from.txt") with results, $(awk -F'|' '$1 == "memory_units" {print $2}' "$priv/counts-from.txt") memory units" \
	"! grep -q error '$priv/snap-from.txt' && grep -qv '^\[\]$' '$priv/snap-from.txt'"

# 3 and 4. the upgrade: install.sh takes the pre-deploy dump, Go migrates on start
t_up=$(in_c 'date +%s')
t0=$(now_ms)
DF_RELEASE_BASE=$base "$kit/install.sh" --release "$cand" >"$out/install-cand.txt" 2>&1 && r=0 || r=$?
mark upgrade "$t0" "$(now_ms)"
check "install.sh --release $cand: exit 0" "[ $r = 0 ]"
[ "$r" = 0 ] || die "install.sh --release $cand failed ($out/install-cand.txt)"
predump=$(sed -n 's/^backup \(\/root\/backups\/hindsight\/[^ ]*\.dump\) .*/\1/p' "$out/install-cand.txt")
check "pre-deploy dump ${predump##*/}: pg_restore --list ok, alembic $old_head in it" \
	"[ -n '$predump' ] && in_c '$PG_BIN/pg_restore -a -t alembic_version -f - $predump' | grep -c '^$old_head' >/dev/null"
in_c "journalctl -u hindsight-go.service --since @$t_up -o short-unix --no-pager" | grep -E 'Running upgrade|Schema startup' >"$out/migrations.txt" || true
mig_s=$(awk '/Running upgrade/ && !a { a = $1 } /Schema startup/ && a { printf "%.3f", $1 - a; exit }' "$out/migrations.txt")
check "Go ran 8 migrations on start, $old_head -> ... -> $new_head (${mig_s:-?} s)" \
	"[ \"\$(grep -c 'Running upgrade' '$out/migrations.txt')\" = 8 ] && grep 'Running upgrade' '$out/migrations.txt' | head -n 1 | grep -q 'upgrade $old_head ->' && grep 'Running upgrade' '$out/migrations.txt' | tail -n 1 | grep -q -- '-> $new_head '"
status_of cand && r=0 || r=$?
check "status.sh --expect go-only: $cand, alembic $new_head" \
	"[ $r = 0 ] && fact_is cand release $cand && fact_is cand alembic_version $new_head"

# 5. compare with the snapshot, then the canary
counts "$priv/counts-cand.txt"
LC_ALL=C join -t '|' -a 1 -a 2 -e - -o 0,1.2,2.2 <(LC_ALL=C sort "$priv/counts-from.txt") <(LC_ALL=C sort "$priv/counts-cand.txt") >"$out/counts-compare.txt"
check "every table of $from keeps its row count ($(awk -F'|' '$2 == "-"' "$out/counts-compare.txt" | wc -l | tr -d ' ') new tables: $(awk -F'|' '$2 == "-" {printf "%s%s=%s", (n++ ? ", " : ""), $1, $3}' "$out/counts-compare.txt"))" \
	"[ \"\$(awk -F'|' '\$2 != \"-\" && \$2 != \$3' '$out/counts-compare.txt' | wc -l | tr -d ' ')\" = 0 ]"
snap cand
paste -d '\t' "$priv/snap-from.txt" "$priv/snap-cand.txt" | awk -F '\t' '$1 != $2 { print NR "\t" $0 }' >"$priv/snap-diff-cand.tsv"
check "$cand: recall answers ($(ndiff from cand) of $(wc -l <"$priv/snap-from.txt" | tr -d ' ') differ from $from), none failed or newly empty" \
	"! grep -q error '$priv/snap-cand.txt' && [ \"\$(paste -d '\t' '$priv/snap-from.txt' '$priv/snap-cand.txt' | awk -F '\t' '\$1 != \"[]\" && \$2 == \"[]\"' | wc -l | tr -d ' ')\" = 0 ]"
inv cand && r=0 || r=$?
check "$cand: invariants $(inv_summary cand 2>/dev/null) (rows per invariant equal $from's: $(cmp -s "$priv/inv-from.json" "$priv/inv-cand.json" && echo yes || echo no))" \
	"[ $r = 0 ] && jq -e '.results | all(.rows == 0 or .skipped)' '$priv/inv-cand.json' >/dev/null"
"$kit/canary.sh" 4 >"$out/canary-cand.txt" 2>&1 && r=0 || r=$?
check "canary.sh on $cand: Go retain, consolidation, refresh; bank deleted" "[ $r = 0 ]"

# 7. v0.2.1 on the migrated schema: a clear refusal, and the database stays as it was
in_c 'systemctl stop hindsight-go.service'
no_postmaster || die "pg0 did not stop with Go"
dbsum before-refusal
point "$from"
t_ref=$(in_c 'date +%s')
in_c 'systemctl start hindsight-go.service'
sleep 25
refusal=$(in_c "journalctl -u hindsight-go.service --since @$t_ref -o cat --no-pager" | grep -m 1 -o 'is at alembic revision [^;]*; refusing to start' || true)
restarts=$(in_c 'systemctl show -p NRestarts --value hindsight-go.service')
h=$(in_c "curl -s -o /dev/null -w '%{http_code}' --max-time 2 http://127.0.0.1:8888/health" || true)
in_c 'systemctl stop hindsight-go.service'
no_postmaster || die "pg0 did not stop after the refusal"
echo "$refusal" >"$out/refusal.txt"
check "$from on $new_head refuses: '$refusal' ($restarts restarts in 25 s, :8888 answered $h)" \
	"[ -n \"\$(cat '$out/refusal.txt')\" ] && grep -q '$new_head' '$out/refusal.txt' && [ '$h' != 200 ]"
dbsum after-refusal
check "the refusal changed nothing (pg_dump of the database equal before and after)" \
	"cmp -s '$priv/db-before-refusal.sha' '$priv/db-after-refusal.sha'"
point "$cand"
in_c 'systemctl start hindsight-go.service'
wait_up 8888 /health 300 || die "$cand did not come back after the refusal"

# 6. the rollback (D-3): the pre-deploy dump plus v0.2.1
t0=$(now_ms)
"$kit/restore.sh" --yes --release "$from" "${predump##*/}" >"$out/rollback.txt" 2>&1 && r=0 || r=$?
mark rollback "$t0" "$(now_ms)"
check "restore.sh --yes --release $from ${predump##*/}: exit 0 ($(grep -o 'downtime_s [0-9.]*' "$out/rollback.txt" || true))" "[ $r = 0 ]"
[ "$r" = 0 ] || die "restore.sh failed ($out/rollback.txt)"
status_of rollback && r=0 || r=$?
check "status.sh --expect go-only: $from, alembic $old_head" \
	"[ $r = 0 ] && fact_is rollback release $from && fact_is rollback alembic_version $old_head"
counts "$priv/counts-rollback.txt"
check "after the rollback: row counts equal the snapshot's" "cmp -s '$priv/counts-from.txt' '$priv/counts-rollback.txt'"
snap rollback
check "after the rollback: recall answers equal the snapshot's ($(ndiff from rollback) differ)" "same from rollback"
inv rollback && r=0 || r=$?
check "after the rollback: invariants equal the snapshot's ($(inv_summary rollback 2>/dev/null))" \
	"[ $r = 0 ] && cmp -s '$priv/inv-from.json' '$priv/inv-rollback.json'"

# 8. a failed activation of the candidate after its migration: MCP off makes the activation's MCP check fail
in_c "printf 'HINDSIGHT_GO_SERVE_MCP=false\n' >$gohome/worker.env && chown openclaw:openclaw $gohome/worker.env"
t_fail=$(in_c 'date +%s')
t0=$(now_ms)
DF_RELEASE_BASE=$base "$kit/install.sh" --release "$cand" >"$out/install-fail.txt" 2>&1 && r=0 || r=$?
mark failed-upgrade "$t0" "$(now_ms)"
in_c "rm -f $gohome/worker.env && systemctl restart hindsight-go.service"
wait_up 8888 /health 300 || true
check "failed activation of $cand after its migration: install.sh exits 1 and restores its pre-deploy dump with $from" \
	"[ $r = 1 ] && grep -q 'MCP initialize answered 501' '$out/install-fail.txt' && grep -q 'restoring /root/backups/hindsight/hindsight-.*-pre-$cand.dump with release $from' '$out/install-fail.txt' && grep -q 'restore done (go-only)' '$out/install-fail.txt' && in_c 'journalctl -u hindsight-go.service --since @$t_fail -o cat --no-pager' | grep -c -- '-> $new_head ' >/dev/null"
status_of failed && r=0 || r=$?
check "status.sh --expect go-only: $from, alembic $old_head" \
	"[ $r = 0 ] && fact_is failed release $from && fact_is failed alembic_version $old_head"
counts "$priv/counts-failed.txt"
check "after the failed activation: row counts equal the snapshot's" "cmp -s '$priv/counts-from.txt' '$priv/counts-failed.txt'"
snap failed
check "after the failed activation: recall answers equal the snapshot's ($(ndiff from failed) differ)" "same from failed"
