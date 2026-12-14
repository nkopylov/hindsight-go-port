#!/usr/bin/env bash
# Trims build and scratch caches (INF.6). Dry run by default: prints what it would remove.
#
#   scripts/harness/prune-caches.sh [--apply] [--keep-bins N] [--gocache-max-gb G] [--runs-days D]
#
#   out/bin/<key>   keeps the N (default 5) most recently used, plus any used within 24 h or whose path
#                   a running process names; nocache.* count as old; .tmp-*/.verify-*/.selftest-* go
#                   after 60 min unused
#   go build cache  go clean -cache when it is larger than G GB (default 20) and no go command runs
#   runs/*          top-level entries untouched for D days (default 3) that no running process names
#                   and that hold no file a process has open; runs/cache and runs/<name> paths that
#                   tracked scripts or code name (default binaries such as runs/p019b) are never touched
set -euo pipefail

root=$(cd "$(dirname "$0")/../.." && pwd)
cd "$root"

apply=0
keep_bins=5
gocache_max_gb=20
runs_days=3
while [ $# -gt 0 ]; do
	case "$1" in
	--apply) apply=1 ;;
	--keep-bins) keep_bins=$2; shift ;;
	--gocache-max-gb) gocache_max_gb=$2; shift ;;
	--runs-days) runs_days=$2; shift ;;
	*) echo "prune-caches: unknown argument $1" >&2; exit 2 ;;
	esac
	shift
done

procs=$(ps -axww -o command=)
in_use() { grep -qF -- "$1" <<<"$procs"; }
open_files() { command -v lsof >/dev/null && lsof -t +D "$1" 2>/dev/null | head -1; }

remove() {
	local what=$1 path=$2 size
	size=$(du -sh "$path" 2>/dev/null | cut -f1)
	if [ "$apply" -eq 1 ]; then
		/bin/rm -rf "$path"
		echo "removed  $what $path ($size)"
	else
		echo "would rm $what $path ($size)"
	fi
}

if stat -c %Y . >/dev/null 2>&1; then mtime=(stat -c '%Y %n'); else mtime=(stat -f '%m %N'); fi

bins=$root/out/bin
if [ -d "$bins" ]; then
	n=0
	# newest first by mtime; build.sh touches a key dir on every hit
	while IFS= read -r d; do
		[ -n "$d" ] || continue
		name=$(basename "$d")
		case $name in
		.tmp-* | .verify-* | .selftest-*)
			[ -n "$(find "$d" -maxdepth 0 -mmin +60)" ] && ! in_use "$d" && remove "stale build" "$d"
			continue ;;
		nocache.*) ;;
		*) n=$((n + 1)); if [ "$n" -le "$keep_bins" ]; then echo "keep     recent $d"; continue; fi ;;
		esac
		if in_use "$d"; then echo "keep     in use $d"; continue; fi
		if [ -z "$(find "$d" -maxdepth 0 -mmin +1440)" ]; then echo "keep     used within 24 h $d"; continue; fi
		remove "bin" "$d"
		[ "$apply" -eq 0 ] || /bin/rm -f "$bins/.lock-$name"
	done < <(find "$bins" -mindepth 1 -maxdepth 1 -type d -print0 | xargs -0 "${mtime[@]}" | sort -rn | cut -d' ' -f2-)
fi

gocache=$(go env GOCACHE)
if [ -d "$gocache" ]; then
	kb=$(du -sk "$gocache" | cut -f1)
	if [ "$kb" -gt $((gocache_max_gb * 1024 * 1024)) ]; then
		gobusy=$(grep -E '(^|/)go (build|test|run|vet|install|list)( |$)|/(compile|link|vet|asm|cgo) ' <<<"$procs" | head -1 || true)
		if [ -n "$gobusy" ]; then
			echo "keep     go build cache $gocache ($((kb / 1024 / 1024)) GB > $gocache_max_gb GB) while go runs: $gobusy"
		elif [ "$apply" -eq 1 ]; then
			go clean -cache
			echo "removed  go build cache $gocache ($((kb / 1024 / 1024)) GB > $gocache_max_gb GB)"
		else
			echo "would rm go build cache $gocache ($((kb / 1024 / 1024)) GB > $gocache_max_gb GB): go clean -cache"
		fi
	else
		echo "keep     go build cache $gocache ($((kb / 1024)) MB <= $gocache_max_gb GB)"
	fi
fi

if [ -d runs ]; then
	named=$(git ls-files -z -- scripts harness tools cmd internal Makefile | xargs -0 grep -hoE 'runs/[A-Za-z0-9._-]+' 2>/dev/null | sort -u || true)
	while IFS= read -r -d '' d; do
		case $(basename "$d") in cache | REPRODUCE.md) continue ;; esac
		if grep -qxF -- "${d#./}" <<<"$named"; then echo "keep     named in code $root/${d#./}"; continue; fi
		[ -z "$(find "$d" -mtime "-$runs_days" -print -quit 2>/dev/null)" ] || continue
		abs=$root/${d#./}
		if in_use "$abs" || in_use "${d#./}"; then echo "keep     in use $abs"; continue; fi
		if [ -d "$d" ] && [ -n "$(open_files "$d")" ]; then echo "keep     open files $abs"; continue; fi
		remove "scratch" "$abs"
	done < <(find runs -mindepth 1 -maxdepth 1 -print0)
fi
[ "$apply" -eq 1 ] || echo "prune-caches: dry run; --apply removes the entries above"
