#!/usr/bin/env bash
# Evidence bundle (docs/process/validation.md): runs a command and records what ran, on which commit, and how it ended.
# Usage: scripts/harness/evidence.sh <task-id> -- <command...>
# Writes <repo>/out/evidence/<task-id>/<head>[-dirty-<diff12>]-<start>-<argv8>[-<n>].json (-dirty- when tracked files
# differ from HEAD; argv8 = sha256 of the NUL-joined argv; -<n> only on a name clash, so no run replaces another),
# <repo> being the git work tree of the current directory, and prints the path on stderr. Exit code is the command's.
# summary.json files written during the run are embedded: under the command's --out DIR when it has one, else under
# out/ and runs/ (depth 4, out/evidence excluded).
set -u

die() { echo "evidence: $*" >&2; exit 2; }
fail() { # after the command: keep a failing command's code
	echo "evidence: $*" >&2
	[ "$code" -ne 0 ] && exit "$code"
	exit 2
}

[ $# -ge 3 ] && [ "$2" = -- ] || die "usage: evidence.sh <task-id> -- <command...>"
task=$1
shift 2
case $task in
'' | *[!A-Za-z0-9._-]* | .*) die "task id must match [A-Za-z0-9._-]+ and not start with '.': $task" ;;
esac
command -v jq >/dev/null || die "jq not found"
root=$(git rev-parse --show-toplevel 2>/dev/null) || die "not inside a git work tree: $PWD"

if command -v sha256sum >/dev/null; then sha256() { sha256sum | cut -d' ' -f1; }; else sha256() { shasum -a 256 | cut -d' ' -f1; }; fi
git_state() { # prints: head dirty diff_sha256|-
	local head diff
	head=$(git -C "$root" rev-parse HEAD) || return 1
	if git -C "$root" diff --quiet HEAD --; then
		echo "$head false -"
	else
		diff=$(git -C "$root" diff --binary HEAD -- | sha256)
		echo "$head true $diff"
	fi
}
now() { date -u +%Y-%m-%dT%H:%M:%SZ; }

read -r head dirty diff < <(git_state) || die "cannot read git state of $root"
tmp=$(mktemp -d "${TMPDIR:-/tmp}/evidence.XXXXXX") || die "mktemp failed"
trap '/bin/rm -rf "$tmp"' EXIT
list_paths() { # suffix: writes $tmp/changed<suffix> and $tmp/untracked<suffix>
	git -C "$root" diff --name-only HEAD -- >"$tmp/changed$1" &&
		git -C "$root" ls-files --others --exclude-standard --directory --no-empty-directory >"$tmp/untracked$1"
}
list_paths "" || die "cannot list changed or untracked files"
dir=$root/out/evidence/$task
mkdir -p "$dir" || die "cannot create $dir"
name=$head
[ "$dirty" = true ] && name=$head-dirty-${diff:0:12}

out_dir=
prev=
for a in "$@"; do
	case $a in --out=*) out_dir=${a#--out=} ;; esac
	[ "$prev" = --out ] && out_dir=$a
	prev=$a
done

log=$tmp/output.log
touch "$tmp/marker"
start=$(now)
name=$name-${start//[-:]/}-$(printf '%s\0' "$@" | sha256 | cut -c1-8)
t0=$(date +%s)

"$@" 2>&1 | tee "$log"
code=${PIPESTATUS[0]}

t1=$(date +%s)
end=$(now)
read -r head_end dirty_end diff_end < <(git_state) || fail "cannot read git state of $root"
list_paths _end || fail "cannot list changed or untracked files"

if [ -n "$out_dir" ]; then
	search=("$out_dir")
	[ -d "$out_dir" ] && search=("$(cd "$out_dir" && pwd -P)")
else
	search=()
	for d in "$root/out" "$root/runs"; do [ -d "$d" ] && search+=("$d"); done
fi
: >"$tmp/summaries.jsonl"
if [ ${#search[@]} -gt 0 ]; then
	find "${search[@]}" -maxdepth 4 -path "$root/out/evidence" -prune -o -name summary.json -type f -newer "$tmp/marker" -print 2>/dev/null |
		LC_ALL=C sort | head -n 50 | while IFS= read -r f; do
		rel=${f#"$root"/}
		jq -c --arg p "$rel" '{path: $p, content: .}' "$f" 2>/dev/null ||
			jq -nc --arg p "$rel" '{path: $p, content: null, error: "not valid JSON"}'
	done >"$tmp/summaries.jsonl"
fi

null_dash() { if [ "$1" = - ]; then echo null; else jq -n --arg v "$1" '$v'; fi; }
cwd=$(pwd -P)
cwd=${cwd#"$root"}
cwd=${cwd#/}
tail -n 200 "$log" >"$tmp/tail"
for a in "$@"; do jq -n --arg a "$a" '$a'; done >"$tmp/argv.jsonl"
jq -n \
	--arg task "$task" --arg cwd "${cwd:-.}" \
	--arg head "$head" --argjson dirty "$dirty" --argjson diff "$(null_dash "$diff")" \
	--arg head_end "$head_end" --argjson dirty_end "$dirty_end" --argjson diff_end "$(null_dash "$diff_end")" \
	--arg start "$start" --arg end "$end" --argjson duration "$((t1 - t0))" --argjson code "$code" \
	--argjson lines "$(wc -l <"$log" | tr -d ' ')" --rawfile tail "$tmp/tail" \
	--slurpfile summaries "$tmp/summaries.jsonl" --slurpfile argv "$tmp/argv.jsonl" \
	--rawfile changed "$tmp/changed" --rawfile untracked "$tmp/untracked" \
	--rawfile changed_end "$tmp/changed_end" --rawfile untracked_end "$tmp/untracked_end" \
	'def lines: split("\n") | map(select(. != ""));
	 {schema: "evidence/1", task: $task, command: $argv, cwd: $cwd,
	  head: $head, dirty: $dirty, diff_sha256: $diff,
	  changed_paths: ($changed | lines), untracked_paths: ($untracked | lines),
	  head_end: $head_end, dirty_end: $dirty_end, diff_sha256_end: $diff_end,
	  changed_paths_end: ($changed_end | lines), untracked_paths_end: ($untracked_end | lines),
	  start: $start, end: $end, duration_s: $duration, exit_code: $code,
	  output_lines: $lines, output_tail: $tail, summaries: $summaries}' >"$tmp/bundle.json" || fail "cannot build the bundle"
part=$(mktemp "$dir/.partial.XXXXXX") || fail "cannot write into $dir"
cat "$tmp/bundle.json" >"$part" || { /bin/rm -f "$part"; fail "cannot write $part"; }
bundle=$dir/$name.json
n=1
until ln "$part" "$bundle" 2>/dev/null; do
	[ "$n" -ge 100 ] && { /bin/rm -f "$part"; fail "cannot write $bundle"; }
	n=$((n + 1))
	bundle=$dir/$name-$n.json
done
/bin/rm -f "$part"
echo "evidence: $bundle" >&2
exit "$code"
