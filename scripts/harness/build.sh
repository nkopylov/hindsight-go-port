#!/usr/bin/env bash
# Shared per-source builds of the harness binaries (INF.6). Builds every ./cmd/* plus ./tools/httpdiff
# once per key into out/bin/<key>/ and prints that directory. The key hashes every file of every
# main-module package those binaries import (Go, cgo and embedded files, from go list -deps; tracked
# or not, committed or not) plus go.mod and go.sum, the go version, the go env and C compiler that
# change output, the build tags and the repository path. Concurrent callers with the same
# key wait for one build (lock), and the build lands atomically (temp dir, then rename).
#
#   scripts/harness/build.sh [--tags T] [--no-cache] [--key] [--verify] [--selftest]
#
#   --tags T      go build -tags T (part of the key)
#   --no-cache    build into a fresh out/bin/nocache.* directory (also HS_NO_CACHE=1)
#   --key         print the key only
#   --verify      rebuild into a temp dir and fail unless every binary equals the cached one
#   --selftest    key sensitivity on a copy of the sources, then --verify
#
# HS_BIN_DIR=<dir> passes explicit binaries: the script prints <dir> and builds nothing.
set -euo pipefail

root=$(cd "$(dirname "$0")/../.." && pwd)
cd "$root"

tags=''
mode=build
nocache=${HS_NO_CACHE:-0}
while [ $# -gt 0 ]; do
	case "$1" in
	--tags) tags=$2; shift ;;
	--no-cache) nocache=1 ;;
	--key) mode=key ;;
	--verify) mode=verify ;;
	--selftest) mode=selftest ;;
	*) echo "build.sh: unknown argument $1" >&2; exit 2 ;;
	esac
	shift
done

if [ -n "${HS_BIN_DIR:-}" ] && [ "$mode" = build ]; then
	[ -x "$HS_BIN_DIR/hsrun" ] || { echo "build.sh: HS_BIN_DIR=$HS_BIN_DIR has no hsrun" >&2; exit 1; }
	(cd "$HS_BIN_DIR" && pwd)
	exit 0
fi

pkgs() {
	for d in cmd/*/; do echo "./${d%/}"; done
	echo ./tools/httpdiff
}

filelists='GoFiles CgoFiles CFiles CXXFiles MFiles HFiles FFiles SFiles SwigFiles SwigCXXFiles SysoFiles EmbedFiles IgnoredGoFiles IgnoredOtherFiles'

# srcfiles <src-root>: every main-module file the build of pkgs reads, relative to <src-root>.
srcfiles() {
	# shellcheck disable=SC2016
	local src=$1 mod list fmt='{{if and .Module .Module.Main}}{{$p := .ImportPath}}' l
	for l in $filelists; do fmt+="{{range .$l}}{{\$p}}/{{.}}
{{end}}"; done
	fmt+='{{end}}'
	mod=$(cd "$src" && go list -m) || return 1
	# shellcheck disable=SC2046
	list=$(cd "$src" && go list -e -deps ${tags:+-tags "$tags"} -f "$fmt" $(pkgs)) || return 1
	printf '%s\n' "$list" | sed -n "s|^$mod/||p"
}

# key <src-root>: the build key of the sources under <src-root>.
key() {
	local src=$1 files sums
	files=$(srcfiles "$src") || return 1
	sums=$(cd "$src" && printf '%s\n' "$files" go.mod go.sum | LC_ALL=C sort -u | tr '\n' '\0' | xargs -0 shasum -a 256) || return 1
	{
		echo "build.sh v2"
		echo "root $root"
		echo "tags $tags"
		echo "flags -buildvcs=false"
		go version
		(cd "$src" && go env GOOS GOARCH GOARM64 GOAMD64 CGO_ENABLED GOFLAGS GOEXPERIMENT GOTOOLCHAIN GOWORK CC CXX CGO_CFLAGS CGO_LDFLAGS)
		(cd "$src" && $(go env CC) --version 2>&1)
		pkgs
		echo "$sums"
	} | shasum -a 256 | cut -c1-24
}

gobuild() {
	local dst=$1
	# shellcheck disable=SC2046
	go build -buildvcs=false ${tags:+-tags "$tags"} -o "$dst/" $(pkgs)
}

lockrun() {
	local lock=$1
	shift
	if command -v flock >/dev/null; then
		flock "$lock" "$@"
	else
		lockf -k "$lock" "$@"
	fi
}

bins=$root/out/bin
mkdir -p "$bins"

if [ "$mode" = key ]; then
	key "$root"
	exit 0
fi

k=$(key "$root")
dir=$bins/$k

build_locked() {
	if [ -x "$dir/hsrun" ] && [ -f "$dir/.complete" ]; then
		touch "$dir"
		return 0
	fi
	local tmp
	tmp=$(mktemp -d "$bins/.tmp-$k-XXXXXX")
	if ! gobuild "$tmp" >"$tmp/.build.log" 2>&1; then
		cat "$tmp/.build.log" >&2
		/bin/rm -rf "$tmp"
		return 1
	fi
	shasum -a 256 "$tmp"/* | sed "s|$tmp/||" >"$tmp/.sha256"
	key "$root" >"$tmp/.key"
	if [ "$(cat "$tmp/.key")" != "$k" ]; then
		echo "build.sh: sources changed during the build (key $k -> $(cat "$tmp/.key")); run again" >&2
		/bin/rm -rf "$tmp"
		return 1
	fi
	touch "$tmp/.complete"
	/bin/rm -rf "$dir"
	mv "$tmp" "$dir"
}

verify_dir() {
	local cached=$1 tmp st=0
	tmp=$(mktemp -d "$bins/.verify-XXXXXX")
	gobuild "$tmp" >"$tmp/.build.log" 2>&1 || { cat "$tmp/.build.log" >&2; /bin/rm -rf "$tmp"; return 1; }
	for f in "$tmp"/*; do
		b=$(basename "$f")
		if ! cmp -s "$f" "$cached/$b"; then
			echo "build.sh: verify: $b differs from $cached/$b" >&2
			st=1
		fi
	done
	[ "$(ls "$tmp" | wc -l)" = "$(ls "$cached" | wc -l)" ] || { echo "build.sh: verify: binary sets differ" >&2; st=1; }
	/bin/rm -rf "$tmp"
	[ "$st" -eq 0 ] && echo "build.sh: verify: $cached equals a fresh build ($(ls "$cached" | wc -l | tr -d ' ') binaries)" >&2
	return $st
}

case $mode in
build)
	if [ "$nocache" = 1 ]; then
		dir=$(mktemp -d "$bins/nocache.$(date +%Y%m%d%H%M%S).XXXXXX")
		gobuild "$dir" >"$dir/.build.log" 2>&1 || { cat "$dir/.build.log" >&2; exit 1; }
		echo "$dir"
		exit 0
	fi
	export -f build_locked gobuild key pkgs srcfiles
	export root tags k dir bins filelists
	lockrun "$bins/.lock-$k" bash -c build_locked
	echo "$dir"
	;;
verify)
	export -f build_locked gobuild key pkgs srcfiles
	export root tags k dir bins filelists
	lockrun "$bins/.lock-$k" bash -c build_locked
	verify_dir "$dir"
	;;
selftest)
	copy=$(mktemp -d "$bins/.selftest-XXXXXX")
	trap '/bin/rm -rf "$copy"' EXIT
	tops=$(srcfiles "$root" | cut -d/ -f1 | sort -u | tr '\n' ' ')
	fillcopy() {
		local p
		for p in $tops go.mod go.sum; do cp -c -pR "$p" "$copy/" 2>/dev/null || cp -pR "$p" "$copy/"; done
	}
	fillcopy
	k0=$(key "$copy")
	[ "$k0" = "$k" ] || { echo "build.sh: selftest: key of a copy $k0 != $k" >&2; exit 1; }
	fail=0
	check() {
		local what=$1 k1
		k1=$(key "$copy")
		if [ "$k1" = "$k0" ]; then echo "build.sh: selftest: $what does not change the key" >&2; fail=1; fi
		/bin/rm -rf "${copy:?}"/*
		fillcopy
	}
	echo '// x' >>"$copy/internal/harness/pgctl/pgctl.go"; check "an uncommitted edit under internal/"
	echo 'package main' >"$copy/cmd/hsrun/zz_untracked.go"; check "an untracked file under cmd/"
	prompt=$(cd "$copy" && set -- prompts/retain/*.txt && echo "$1")
	echo x >>"$copy/$prompt"; check "an embedded prompt ($prompt)"
	echo x >>"$copy/internal/db/schema/expected.fingerprint"; check "an embedded file under internal/"
	echo 'example.com/zz v0.0.1/go.mod h1:47DEQpj8HBSa+/TImW+5JCeuQeRkm5NMpJWZG3hSuFU=' >>"$copy/go.sum"; check "go.sum"
	echo '// x' >>"$copy/tools/httpdiff/main.go"; check "tools/httpdiff"
	/bin/rm "$copy/internal/harness/pgctl/template.go"; check "a deleted file"
	mv "$copy/cmd/hsdump/main.go" "$copy/cmd/hsdump/main2.go"; check "a renamed file"
	kt=$(tags=hsstress key "$copy")
	[ "$kt" != "$k0" ] || { echo "build.sh: selftest: --tags does not change the key" >&2; fail=1; }
	[ "$fail" -eq 0 ] || exit 1
	echo "build.sh: selftest: key covers edits, untracked, deleted and renamed files, embedded prompts/ and internal/ files, go.sum, tools/, tags (copied: $tops)" >&2
	export -f build_locked gobuild key pkgs srcfiles
	export root tags k dir bins filelists
	lockrun "$bins/.lock-$k" bash -c build_locked
	verify_dir "$dir"
	;;
esac
