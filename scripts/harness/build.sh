#!/usr/bin/env bash
# Shared per-source builds of the harness binaries (INF.6). Builds every ./cmd/* plus ./tools/httpdiff
# once per key into out/bin/<key>/ and prints that directory. The key hashes every file of every
# main-module package those binaries import (Go, cgo and embedded files, from go list -deps; tracked
# or not, committed or not) plus go.mod and go.sum, the go version, the whole go env, the C compiler,
# SDK and C toolchain env vars, the build tags and the repository path. go.work workspaces are
# refused. Concurrent callers with the same key wait for one build (lock, taken under heavy.sh), the
# build lands atomically (temp dir, then rename) and is retried up to 3 times when sources change
# during it. A cached directory is reused only while its binaries keep the stat signature recorded
# at build time.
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
	local src=$1 files sums goenv sdk
	goenv=$(cd "$src" && go env) || return 1
	grep -qxE "GOWORK='(off)?'" <<<"$goenv" || { echo "build.sh: go.work workspaces are not covered by the key; set GOWORK=off or HS_BIN_DIR" >&2; return 1; }
	! grep -qE -- '-(modfile|overlay)' <<<"$(grep -E '^GOFLAGS=' <<<"$goenv")" || { echo "build.sh: GOFLAGS -modfile/-overlay are not covered by the key; unset them or set HS_BIN_DIR" >&2; return 1; }
	[ ! -e "$src/vendor" ] || { echo "build.sh: vendor/ is not covered by the key; remove it or set HS_BIN_DIR" >&2; return 1; }
	[ "$(cd "$src" && go mod edit -json | jq -r '[.Replace[]?.New.Path | select(startswith(".") or startswith("/"))] | length')" = 0 ] || { echo "build.sh: local replace directives in go.mod are not covered by the key; set HS_BIN_DIR" >&2; return 1; }
	files=$(srcfiles "$src") || return 1
	sums=$(cd "$src" && printf '%s\n' "$files" go.mod go.sum | LC_ALL=C sort -u | tr '\n' '\0' | xargs -0 shasum -a 256) || return 1
	{
		echo "build.sh v3"
		echo "root $root"
		echo "tags $tags"
		echo "flags -buildvcs=false"
		go version
		sed -E -e '/^GOMOD=/d' -e '/^GOGCCFLAGS=/s/go-build[0-9]+/go-build/' <<<"$goenv"
		env | grep -E '^(MACOSX_DEPLOYMENT_TARGET|SDKROOT|DEVELOPER_DIR|CPATH|C_INCLUDE_PATH|CPLUS_INCLUDE_PATH|LIBRARY_PATH|PKG_CONFIG_PATH|PKG_CONFIG_LIBDIR|PKG_CONFIG_SYSROOT_DIR)=' | LC_ALL=C sort || true
		(cd "$src" && $(go env CC) --version 2>&1)
		if command -v xcrun >/dev/null && sdk=$(xcrun --show-sdk-path 2>/dev/null); then
			echo "sdk $sdk"
			[ ! -f "$sdk/SDKSettings.json" ] || shasum -a 256 "$sdk/SDKSettings.json"
		fi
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

binsig() {
	if stat -c %s . >/dev/null 2>&1; then
		(cd "$1" && stat -c '%n %s %Y %Z %i' -- *)
	else
		(cd "$1" && stat -f '%N %z %m %c %i' -- *)
	fi
}

# state <dir>: hit (complete, binaries unchanged since the build), changed, or miss.
state() {
	if [ -f "$1/.complete" ] && [ -f "$1/.stat" ]; then
		if [ "$(binsig "$1")" = "$(cat "$1/.stat")" ]; then echo hit; else echo changed; fi
	else
		echo miss
	fi
}

changed_msg() { echo "build.sh: binaries in $1 changed after the build; build.sh --verify shows which, remove the directory to rebuild" >&2; }

build_locked() {
	case $(state "$dir") in
	hit) touch "$dir"; return 0 ;;
	changed) changed_msg "$dir"; return 1 ;;
	esac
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
		echo "build.sh: sources changed during the build (key $k -> $(cat "$tmp/.key"))" >&2
		/bin/rm -rf "$tmp"
		return 75
	fi
	binsig "$tmp" >"$tmp/.stat"
	touch "$tmp/.complete"
	/bin/rm -rf "$dir"
	mv "$tmp" "$dir"
}

# build_key: sets k and dir to the current key and builds it unless cached.
build_key() {
	local attempt rc
	export -f build_locked gobuild key pkgs srcfiles lockrun binsig state changed_msg
	export root tags bins filelists
	for attempt in 1 2 3; do
		k=$(key "$root")
		dir=$bins/$k
		export k dir
		case $(state "$dir") in
		hit) touch "$dir"; return 0 ;;
		changed) changed_msg "$dir"; return 1 ;;
		esac
		rc=0
		# shellcheck disable=SC2016
		"$root/scripts/harness/heavy.sh" bash -c 'lockrun "$bins/.lock-$k" bash -c build_locked' || rc=$?
		[ "$rc" -eq 75 ] || return "$rc"
		echo "build.sh: retrying with the new sources ($attempt/3)" >&2
	done
	return 1
}

verify_dir() {
	local cached=$1 tmp st=0
	(cd "$cached" && shasum -a 256 -c --status .sha256) || { echo "build.sh: verify: $cached does not match its .sha256" >&2; st=1; }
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
	build_key
	echo "$dir"
	;;
verify)
	build_key
	verify_dir "$dir"
	;;
selftest)
	k=$(key "$root")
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
	envcheck() {
		local k1
		k1=$(env "$1" bash -c 'key "$0"' "$copy")
		if [ "$k1" = "$k0" ]; then echo "build.sh: selftest: $1 does not change the key" >&2; fail=1; fi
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
	export -f build_locked gobuild key pkgs srcfiles lockrun binsig state changed_msg
	export root tags bins filelists
	for e in GOFIPS140=v1.0.0 CGO_CPPFLAGS=-DX=1 CGO_CXXFLAGS=-O1 CGO_FFLAGS=-O1 "GOARM64=v8.0,lse" MACOSX_DEPLOYMENT_TARGET=13.0 PKG_CONFIG_PATH=/x; do envcheck "$e"; done
	(cd "$copy" && GOWORK='' go work init . 2>/dev/null)
	if key "$copy" >/dev/null 2>&1; then echo "build.sh: selftest: a go.work workspace is not refused" >&2; fail=1; fi
	/bin/rm -f "$copy/go.work"
	rc=0
	(k=0; dir=$copy/never; build_locked) 2>/dev/null || rc=$?
	[ "$rc" -eq 75 ] || { echo "build.sh: selftest: sources changed during a build returned $rc, not 75" >&2; fail=1; }
	[ "$fail" -eq 0 ] || exit 1
	echo "build.sh: selftest: key covers edits, untracked, deleted and renamed files, embedded prompts/ and internal/ files, go.sum, tools/, tags, go env (GOFIPS140, CGO_*FLAGS, GOARM64), C toolchain env; refuses go.work; a build whose sources change returns 75 (copied: $tops)" >&2
	build_key
	mkdir "$copy/bin"
	cp -c -pR "$dir"/. "$copy/bin/" 2>/dev/null || cp -pR "$dir"/. "$copy/bin/"
	binsig "$copy/bin" >"$copy/bin/.stat"
	[ "$(state "$copy/bin")" = hit ] || { echo "build.sh: selftest: an untouched copy of $dir is not a hit" >&2; exit 1; }
	printf x >>"$copy/bin/hsrun"
	[ "$(state "$copy/bin")" = changed ] || { echo "build.sh: selftest: a binary changed in place is not detected" >&2; exit 1; }
	echo "build.sh: selftest: a binary changed in place after the build is detected" >&2
	verify_dir "$dir"
	;;
esac
