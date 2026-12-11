#!/usr/bin/env bash
# Lists the gates a diff can affect (INF.4), for partial runs in fix rounds; the wave-end gate still runs
# every gate in full.
#
#   scripts/harness/affected.sh [--committed] <base-ref>
#
# The diff is <base-ref> against the working tree plus untracked source files (--committed: <base-ref>
# against HEAD). Each changed path is classed:
#   binary   in the package closure (go list -deps) of a ./cmd/* binary (hindsight-api also with
#            -tags hsstress), or go.mod/go.sum: the scripts that name the binary
#   test     a _test.go file, testdata, or Go code no binary links: go test of its package, and the
#            scripts that name the path or the package directory
#   harness  named by a script (by path, by file name from a script in its directory, or below the data
#            trees by a parent directory); harness/** is read by hsrun itself, tla/** by tools/tla/run.sh
#   tool     scripts/** or tools/** that no script names: no gate runs it
#   docs     a .md file or docs/** that no script names: nothing
#   other    none of these: every gate (conservative)
# A script that names an affected script is affected too (phase4.sh runs phase2-mock.sh, heavy.sh runs
# heavy.py); the gates among them are listed.
set -euo pipefail

root=$(cd "$(dirname "$0")/../.." && pwd)
cd "$root"

committed=0
if [ "${1:-}" = --committed ]; then
	committed=1
	shift
fi
[ $# -eq 1 ] || { echo "usage: scripts/harness/affected.sh [--committed] <base-ref>" >&2; exit 2; }
base=$1
git rev-parse --verify -q "$base^{commit}" >/dev/null || { echo "affected: unknown ref $base" >&2; exit 2; }

if [ "$committed" = 1 ]; then
	changed=$(git diff --name-only "$base" HEAD)
else
	changed=$({
		git diff --name-only "$base"
		git ls-files --others --exclude-standard -- cmd internal tools scripts harness corpus recordings tla testdata prompts third_party go.mod go.sum
	} | sort -u)
fi
if [ -z "$changed" ]; then
	echo "affected: no changes since $base"
	exit 0
fi

gates=()
for f in scripts/gate/*.sh scripts/gates/*.sh scripts/p3/gate.sh scripts/p3/sdk-recall.sh tools/tla/run.sh; do
	[ -f "$f" ] && gates+=("$f")
done
scripts=()
while IFS= read -r f; do scripts+=("$f"); done < <(git ls-files -- 'scripts/*.sh' 'scripts/*.py' 'tools/tla/*' | sort)

# "<binary>\t<package dir relative to root>" for every main-module package a ./cmd/* binary links
golist() { go list -deps -f '{{if .Module}}{{if .Module.Main}}{{.Dir}}{{end}}{{end}}' "$@"; }
deps=$({
	for c in cmd/*/; do
		c=${c%/}
		golist "./$c" | sed "s|^|${c#cmd/}	|"
	done
	golist -tags hsstress ./cmd/hindsight-api | sed "s|^|hindsight-api	|"
} | sed "s|	$root/|	|; s|	$root\$|	.|" | sort -u)

marks=$(mktemp)
trap '/bin/rm -f "$marks"' EXIT
tests=''
binaries=''
mark() { printf '%s\t%s\n' "$1" "$2" >>"$marks"; }
# names <string>: the scripts whose text contains it, the script itself aside
names() { grep -lF -- "$1" "${scripts[@]}" 2>/dev/null | grep -vxF -- "$1" || true; }
# siblings <path>: the scripts in its directory that name its file name ("$(dirname "$0")/heavy.py")
siblings() {
	local f
	for f in "${scripts[@]}"; do
		[ "${f%/*}" = "${1%/*}" ] && [ "$f" != "$1" ] && grep -qF -- "${1##*/}" "$f" && echo "$f"
	done
	return 0
}
# by_name <path>: marks the scripts naming the path (scripts/**, tools/**: or its file name; data trees:
# or a parent directory of two or more components; recordings/**: or "--recordings recordings");
# 0 when there was one
by_name() {
	local a=$1 g found=1 pats=("$1")
	for g in $(siblings "$1"); do
		mark "$g" "$1"
		found=0
	done
	case $1 in
	corpus/* | recordings/* | testdata/* | harness/* | tla/* | tools/* | prompts/*)
		a=$(dirname "$1")
		while [[ $a == */* ]]; do
			pats+=("$a")
			a=$(dirname "$a")
		done
		;;
	esac
	[[ $1 == recordings/* ]] && pats+=("--recordings recordings")
	for a in "${pats[@]}"; do
		for g in $(names "$a"); do
			[ "$g" = "$1" ] && continue
			mark "$g" "$1"
			found=0
		done
	done
	return $found
}

printf 'affected: changes since %s (%s)%s\n' "$base" "$(git rev-parse --short "$base")" "$([ "$committed" = 1 ] && echo ', committed only')"
while IFS= read -r p; do
	[ -n "$p" ] || continue
	pkgdir=$(dirname "$p")
	case $p in */testdata/*) pkgdir=${p%%/testdata/*} ;; esac
	bins=$(awk -F'\t' -v d="$pkgdir" '$2 == d {print $1}' <<<"$deps" | sort -u | tr '\n' ' ')
	class=''
	detail=''
	if [ "$p" = go.mod ] || [ "$p" = go.sum ]; then
		class=binary
		bins=$(cut -f1 <<<"$deps" | sort -u | tr '\n' ' ')
	elif [[ $p == *_test.go || $p == */testdata/* || ($p == *.go && -z $bins) ]]; then
		class='test'
		detail="go test ./$pkgdir"
		tests="$tests ./$pkgdir"
		by_name "$p" || true
		for g in $(names "$pkgdir"); do mark "$g" "$p"; done
	elif [ -n "$bins" ]; then
		class=binary
	fi
	if [ "$class" = binary ]; then
		for b in $bins; do
			binaries="$binaries $b "
			for g in $(names "$b"); do mark "$g" "$b"; done
		done
		detail="-> $bins"
	elif [ -z "$class" ]; then
		found=1
		by_name "$p" && found=0
		case $p in
		harness/systest/*) ;;
		harness/*)
			for g in $(names hsrun); do mark "$g" "$p"; done
			found=0
			;;
		tla/* | tools/tla/*)
			mark tools/tla/run.sh "$p"
			found=0
			;;
		esac
		for g in "${scripts[@]}"; do
			if [ "$g" = "$p" ]; then
				mark "$p" "$p"
				found=0
			fi
		done
		if [ "$found" = 0 ]; then
			class=harness
		elif [[ $p == scripts/* || $p == tools/* ]]; then
			class=tool
		elif [[ $p == *.md || $p == docs/* ]]; then
			class=docs
		else
			class=other
			for g in "${gates[@]}"; do mark "$g" "unclassified:$p"; done
		fi
	fi
	printf '  %-8s %s %s\n' "$class" "$p" "$detail"
done <<<"$changed"

grow=1
while [ "$grow" = 1 ] && [ -s "$marks" ]; do
	grow=0
	hit=$(cut -f1 "$marks" | sort -u)
	for g in $hit; do
		for h in $(names "$g") $(siblings "$g"); do
			if ! grep -qxF -- "$h" <<<"$hit"; then
				mark "$h" "via:$g"
				hit=$(printf '%s\n%s\n' "$hit" "$h")
				grow=1
			fi
		done
	done
done

echo "gates:"
listed=0
if [ -s "$marks" ]; then
	for g in "${gates[@]}"; do
		r=$(awk -F'\t' -v g="$g" '$1 == g {print $2}' "$marks" | sort -u | tr '\n' ' ')
		if [ -n "$r" ]; then
			printf '  %-34s %s\n' "$g" "$r"
			listed=1
		fi
	done
fi
[ "$listed" = 1 ] || echo "  none"
[ -z "$tests" ] || echo "go test: $(tr ' ' '\n' <<<"$tests" | sed '/^$/d' | sort -u | tr '\n' ' ')"
echo "result caches:"
case $binaries in
*" hsrun "*) echo "  hsrun changes: every Python and Go result-cache entry (INF.2, INF.4) misses" ;;
*" hindsight-api "* | *" hsfront "*) echo "  the Go server or hsfront changes: Go and hybrid entries miss, Python entries hit" ;;
*) echo "  no binary of a cached run changes: entries hit unless their own inputs (scenario, recordings, harness files) changed" ;;
esac
if grep -q '^tools/tla/run.sh	' "$marks"; then
	echo "  TLC: cfgs whose spec, cfg or runner changed rerun, the rest come from the TLC cache"
fi
echo "note: partial runs are for fix rounds; the wave-end gate runs every gate in full."
