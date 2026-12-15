#!/bin/sh
# Deploys the Go port to familyclaw in the hybrid topology (plan phase 6 §0.2, D14):
#   hsfront :8888 -> Go :8890, 501 -> Python :8889; pg0 started by Python; Go worker claims ported types only.
# Usage: deploy/familyclaw/install.sh [--dry-run]
# Steps: cross-build (GOOS=linux GOARCH=amd64 CGO_ENABLED=0) into out/deploy/<stamp>, read-only preflight,
# upload of the stage to /root/hindsight-df/<stamp>, pg_dump -Fc backup (checked by pg_restore --list),
# then activation: release in /home/openclaw/.hindsight-go/releases/<stamp>, units, Python port drop-in,
# restarts Python -> Go -> hsfront, /healthz and a recall on bank family through :8888. A failed activation
# rolls back to pure Python on :8888 (rollback.sh). Re-running with the same tree is idempotent.
# --dry-run builds locally and prints every remote command and script instead of running it.
set -eu
kit=$(cd "$(dirname "$0")" && pwd)
# shellcheck source=deploy/familyclaw/lib.sh
. "$kit/lib.sh"

while [ $# -gt 0 ]; do
	case $1 in
	--dry-run) dry=1 ;;
	*)
		echo "usage: $0 [--dry-run]" >&2
		exit 2
		;;
	esac
	shift
done
case $GOARCH_TARGET in
amd64) uname_arch=x86_64 ;;
arm64) uname_arch=aarch64 ;;
*)
	echo "install: unsupported DF_GOARCH $GOARCH_TARGET" >&2
	exit 2
	;;
esac

cd "$root"
build=$root/out/deploy/build
/bin/rm -rf "$build"
mkdir -p "$build/bin"
GOOS=linux GOARCH=$GOARCH_TARGET CGO_ENABLED=0 go build -trimpath -o "$build/bin/" ./cmd/hindsight-api ./cmd/hsfront ./cmd/hsinvariants
(cd "$build/bin" && shasum -a 256 hindsight-api hsfront hsinvariants >SHA256SUMS)
commit=$(git rev-parse HEAD)
stamp=$(git rev-parse --short=12 HEAD)
dirty=no
if [ -n "$(git status --porcelain -- cmd internal harness/sql go.mod go.sum)" ]; then
	dirty=yes
	stamp=$stamp-dirty-$(shasum -a 256 "$build/bin/SHA256SUMS" | cut -c1-8)
fi
cat >"$build/bin/VERSION" <<EOF
stamp=$stamp
commit=$commit
dirty=$dirty
built_at=$(date -u +%Y-%m-%dT%H:%M:%SZ)
go=$(go env GOVERSION) linux/$GOARCH_TARGET
EOF
mkdir -p "$build/units/hindsight.service.d" "$build/env" "$build/remote"
cp "$kit"/units/*.service "$kit"/units/*.timer "$kit"/units/*.conf "$build/units/"
cp "$kit"/units/hindsight.service.d/* "$build/units/hindsight.service.d/"
cp "$kit/env/hindsight-go.env" "$kit/env/hsfront.env" "$build/env/"
cp "$kit/remote/backup.sh" "$kit/remote/invariants.sh" "$build/remote/"
stage=$root/out/deploy/$stamp
/bin/rm -rf "$stage"
mv "$build" "$stage"
echo "install: built $stamp (dirty=$dirty) in $stage"

prev=
if [ -n "$dry" ]; then
	on_server "preflight (read-only)" preflight.sh "$uname_arch"
else
	facts=$(on_server "preflight (read-only)" preflight.sh "$uname_arch")
	printf '%s\n' "$facts" | sed 's/^/  /'
	prev=$(printf '%s\n' "$facts" | sed -n 's/^prev_release=//p')
fi
send_tar "upload stage $stamp" "$stage" "/root/hindsight-df/$stamp"
on_server "backup before deploy" backup-now.sh "$stamp"
if ! on_server "activate $stamp" activate.sh "$stamp"; then
	echo "install: activation of $stamp failed; rolling back to pure Python on :8888" >&2
	if ! on_server "rollback" rollback.sh "$prev"; then
		echo "install: ROLLBACK FAILED; check the server by hand (deploy/familyclaw/status.sh)" >&2
	fi
	exit 1
fi
echo "install: $stamp is live (previous release: ${prev:-none}); next: deploy/familyclaw/status.sh --expect hybrid"
