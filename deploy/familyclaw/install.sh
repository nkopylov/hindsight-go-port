#!/bin/sh
# Deploys the Go port to familyclaw in the topology the server is in (plan phase 6 §0.2, D14):
#   hybrid:  hsfront :8888 -> Go :8890, 501 -> Python :8889; pg0 started by Python; Go worker claims ported types only;
#   go-only: Go :8888 starts and stops pg0 (after cutover.sh).
# Usage: deploy/familyclaw/install.sh [--dry-run] [--release vX.Y.Z]
# Steps: cross-build (GOOS=linux GOARCH=amd64 CGO_ENABLED=0) into out/deploy/<stamp>, read-only preflight,
# upload of the stage to /root/hindsight-df/<stamp>, pg_dump -Fc backup (checked by pg_restore --list),
# then activation: release in /home/openclaw/.hindsight-go/releases/<stamp>, units, Python port drop-in,
# restarts Python -> Go -> hsfront (go-only: Go), /healthz and a recall on bank family through :8888. A failed
# activation rolls back to pure Python on :8888 (rollback.sh); in go-only it restores the pre-deploy dump with the
# previous release (restore.sh), since a release may have migrated the schema (D-3). Re-running with the same tree
# is idempotent.
# --dry-run builds locally and prints every remote command and script instead of running it.
# --release takes hindsight-api, hsfront and hindsight-admin from that GitHub release (checksums verified);
# hsinvariants, which the release does not ship, is built from this tree. DF_RELEASE_BASE replaces the download
# base URL (default https://github.com/nkopylov/hindsight-go-port/releases/download), e.g. file:///dir for a candidate.
set -eu
kit=$(cd "$(dirname "$0")" && pwd)
# shellcheck source=deploy/familyclaw/lib.sh
. "$kit/lib.sh"

while [ $# -gt 0 ]; do
	case $1 in
	--dry-run) dry=1 ;;
	--release)
		release=${2:?--release needs a tag}
		shift
		;;
	*)
		echo "usage: $0 [--dry-run] [--release vX.Y.Z]" >&2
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
if [ -n "${release:-}" ]; then
	dl=$build/dl
	mkdir -p "$dl"
	archive=hindsight-go-port_${release#v}_linux_$GOARCH_TARGET.tar.gz
	url=${DF_RELEASE_BASE:-https://github.com/nkopylov/hindsight-go-port/releases/download}/$release
	curl -fsSL -o "$dl/$archive" "$url/$archive"
	curl -fsSL -o "$dl/checksums.txt" "$url/checksums.txt"
	(cd "$dl" && grep " $archive\$" checksums.txt | shasum -a 256 -c -)
	tar -xzf "$dl/$archive" -C "$build/bin" hindsight-api hsfront hindsight-admin
	/bin/rm -rf "${dl:?}"
	GOOS=linux GOARCH=$GOARCH_TARGET CGO_ENABLED=0 go build -trimpath -o "$build/bin/" ./cmd/hsinvariants
else
	GOOS=linux GOARCH=$GOARCH_TARGET CGO_ENABLED=0 go build -trimpath -o "$build/bin/" ./cmd/hindsight-api ./cmd/hsfront ./cmd/hsinvariants ./cmd/hindsight-admin
fi
(cd "$build/bin" && shasum -a 256 hindsight-api hsfront hsinvariants hindsight-admin >SHA256SUMS)
commit=$(git rev-parse HEAD)
stamp=${release:-$(git rev-parse --short=12 HEAD)}
dirty=no
if [ -z "${release:-}" ] && [ -n "$(git status --porcelain -- cmd internal harness/sql go.mod go.sum)" ]; then
	dirty=yes
	stamp=$stamp-dirty-$(shasum -a 256 "$build/bin/SHA256SUMS" | cut -c1-8)
fi
cat >"$build/bin/VERSION" <<EOF
stamp=$stamp
release=${release:-}
commit=$commit
dirty=$dirty
built_at=$(date -u +%Y-%m-%dT%H:%M:%SZ)
go=$(go env GOVERSION) linux/$GOARCH_TARGET
EOF
mkdir -p "$build/units/hindsight.service.d" "$build/units/go-only" "$build/env" "$build/remote"
cp "$kit"/units/*.service "$kit"/units/*.timer "$kit"/units/*.conf "$build/units/"
cp "$kit"/units/go-only/* "$build/units/go-only/"
cp "$kit/cutover-queries.txt" "$build/"
cp "$kit"/units/hindsight.service.d/* "$build/units/hindsight.service.d/"
cp "$kit/env/hindsight-go.env" "$kit/env/go-only.env" "$kit/env/hsfront.env" "$build/env/"
cp "$kit/remote/backup.sh" "$kit/remote/invariants.sh" "$build/remote/"
stage=$root/out/deploy/$stamp
/bin/rm -rf "$stage"
mv "$build" "$stage"
echo "install: built $stamp (dirty=$dirty) in $stage"

prev=
topo=hybrid
if [ -n "$dry" ]; then
	on_server "preflight (read-only)" preflight.sh "$uname_arch"
else
	facts=$(on_server "preflight (read-only)" preflight.sh "$uname_arch")
	printf '%s\n' "$facts" | sed 's/^/  /'
	prev=$(printf '%s\n' "$facts" | sed -n 's/^prev_release=//p')
	topo=$(printf '%s\n' "$facts" | sed -n 's/^topology=//p')
fi
send_tar "upload stage $stamp" "$stage" "/root/hindsight-df/$stamp"
backup=$(on_server "backup before deploy" backup-now.sh "$stamp")
printf '%s\n' "$backup"
predump=$(printf '%s\n' "$backup" | sed -n 's/^backup \(\/root\/backups\/hindsight\/[^ ]*\.dump\) .*/\1/p')
if ! on_server "activate $stamp" activate.sh "$stamp"; then
	if [ "$topo" = go-only ]; then
		if [ -z "$prev" ] || [ -z "$predump" ]; then
			echo "install: activation of $stamp failed, and there is no previous release or pre-deploy dump to go back to; check the server by hand (deploy/familyclaw/status.sh)" >&2
			exit 1
		fi
		echo "install: activation of $stamp failed; restoring $predump with release $prev" >&2
		on_server_detached "restore the pre-deploy dump with release $prev" restore.sh "$predump" "$prev" ||
			echo "install: THE RESTORE FAILED; check the server by hand (deploy/familyclaw/status.sh)" >&2
	else
		echo "install: activation of $stamp failed; rolling back to pure Python on :8888" >&2
		on_server "rollback" rollback.sh "$prev" || echo "install: ROLLBACK FAILED; check the server by hand (deploy/familyclaw/status.sh)" >&2
	fi
	exit 1
fi
echo "install: $stamp is live in the $topo topology (previous release: ${prev:-none}); next: deploy/familyclaw/status.sh --expect $topo"
