#!/bin/sh
# Builds the thread-safe libfaketime 0.9.13 (PTHREAD_SINGLETHREADED_TIME, upstream's "MT" library) into
# runs/cache/faketime and prints its path; hsrun prefers it. The plain library races between threads (a
# concurrent read_config_file clears the static timestamp-file name), so a thread can read real time (P0.27).
# Idempotent. Needs curl and a C toolchain.
set -eu
root=$(cd "$(dirname "$0")/../.." && pwd)
out=$root/runs/cache/faketime
case $(uname -s) in
Darwin) lib=libfaketimeMT.1.dylib ;;
*) lib=libfaketimeMT.so.1 ;;
esac
if [ ! -f "$out/$lib" ]; then
	ver=v0.9.13 sha=8e56deeb805682b025107e095f1d94a6ea677472f05824cd475f5c5e6e1a5ddf
	tmp=$(mktemp -d)
	trap '/bin/rm -rf "$tmp"' EXIT
	curl -fsSL -o "$tmp/lft.tgz" "https://github.com/wolfcw/libfaketime/archive/refs/tags/$ver.tar.gz"
	sum=sha256sum
	command -v sha256sum >/dev/null || sum="shasum -a 256"
	echo "$sha  $tmp/lft.tgz" | $sum -c - >/dev/null
	mkdir "$tmp/src"
	tar -xzf "$tmp/lft.tgz" -C "$tmp/src" --strip-components=1
	mkdir -p "$out"
	if [ "$lib" = libfaketimeMT.1.dylib ]; then
		make -s -C "$tmp/src/src" -f Makefile.OSX FAKETIME_COMPILE_CFLAGS=-DPTHREAD_SINGLETHREADED_TIME \
			libfaketime.1.dylib >&2
		cp "$tmp/src/src/libfaketime.1.dylib" "$out/$lib"
	else
		make -s -C "$tmp/src/src" libfaketimeMT.so.1 >&2
		cp "$tmp/src/src/libfaketimeMT.so.1" "$out/$lib"
	fi
fi
echo "$out/$lib"
