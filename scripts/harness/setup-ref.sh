#!/usr/bin/env bash
# Builds the reference environment (plan P0.2): Python 3.12.11 venv from the prod freeze plus
# harness/ref/requirements-added.txt with the PyPI wheel hindsight-api-slim==1.4.1, PG 18.7 / pgvector 0.8.7
# from pg0-embedded 0.18.1, libfaketime.
# Idempotent. Flags: --clean (recreate .venv-ref), --update-lock (rewrite harness/ref/hindsight_api.sha256).
set -euo pipefail

root=$(cd "$(dirname "$0")/../.." && pwd)
cd "$root"

clean=0 update_lock=0
for a in "$@"; do
	case $a in
	--clean) clean=1 ;;
	--update-lock) update_lock=1 ;;
	*) echo "usage: $0 [--clean] [--update-lock]" >&2; exit 2 ;;
	esac
done

PY_VERSION=3.12.11
PIP_VERSION=26.3
API_VERSION=1.4.1
TAG=v$API_VERSION
INDEX=https://pypi.org/simple
venv=.venv-ref
py=$venv/bin/python
scratch=runs/setup-ref
mkdir -p "$scratch"
log() { printf '==> %s\n' "$*" >&2; }

# 1. Python and venv (uv-managed CPython, pip seeded like prod's `python3 -m venv`).
log "python $PY_VERSION"
uv python install "$PY_VERSION"
if [ "$clean" = 1 ] || [ ! -x "$py" ] || [ "$("$py" -I -c 'import platform; print(platform.python_version())')" != "$PY_VERSION" ]; then
	uv venv --no-config --managed-python --python "$PY_VERSION" --seed --clear "$venv"
fi

# 2. Prod freeze without hindsight-api-slim, then the server itself from the PyPI wheel; no resolver.
log "packages (prod freeze, --no-deps)"
uvpip() { uv pip install --no-config --python "$venv" --default-index "$INDEX" --no-deps "$@"; }
uvpip "pip==$PIP_VERSION"
uvpip -r harness/ref/requirements-prod.txt
uvpip -r harness/ref/requirements-added.txt
uvpip --only-binary hindsight-api-slim "hindsight-api-slim==$API_VERSION"

site=$("$py" -I -c 'import sysconfig; print(sysconfig.get_paths()["purelib"])')
lock=harness/ref/hindsight_api.sha256
# The pristine wheel is checked first; reference patches (D5) are applied again in step 2b.
[ -f "$lock" ] && "$py" -I scripts/harness/refenv.py refpatch revert
"$py" -I scripts/harness/refenv.py manifest "$site" > "$scratch/installed.sha256"
if [ "$update_lock" = 1 ] || [ ! -f "$lock" ]; then
	cp "$scratch/installed.sha256" "$lock"
	log "wrote $lock ($(wc -l < "$lock" | tr -d ' ') files)"
elif ! cmp -s "$lock" "$scratch/installed.sha256"; then
	diff "$lock" "$scratch/installed.sha256" >&2 || true
	echo "installed hindsight_api differs from $lock" >&2
	exit 1
fi

# Installed wheel vs the tag source (reference/ stays read-only: export via git archive).
log "wheel vs git archive $TAG"
rm -rf ".ref-$TAG/hindsight-api-slim"
mkdir -p ".ref-$TAG"
git -C reference archive "$TAG" hindsight-api-slim | tar -x -C ".ref-$TAG"
"$py" -I scripts/harness/refenv.py manifest ".ref-$TAG/hindsight-api-slim" > "$scratch/tag-$TAG.sha256"
if diff "$scratch/tag-$TAG.sha256" "$scratch/installed.sha256" > "$scratch/archive-diff.txt"; then
	log "wheel == $TAG tag ($(wc -l < "$scratch/installed.sha256" | tr -d ' ') files)"
else
	log "wheel differs from $TAG tag; see $scratch/archive-diff.txt"
fi

# 2b. Reference patches (D5, P0.21) on the installed copy only; must equal harness/refpatch/applied.lock.
log "reference patches"
scripts/harness/apply-refpatches.sh

# 2c. Bytecode compiled at PYTHONHASHSEED=0: a set literal is marshalled in the compiling process's iteration
# order, and that order decides the set's own order when the module loads (H-69).
log "bytecode (PYTHONHASHSEED=0)"
PYTHONHASHSEED=0 "$py" -s -P -m compileall -q -f -j 0 "$site" >"$scratch/compileall.log" 2>&1 ||
	log "compileall: some files did not compile (see $scratch/compileall.log)"

# 3. Postgres 18.7 + pgvector 0.8.7: let pg0 unpack its bundle once, the harness runs bin/postgres itself.
pgbin=$HOME/.pg0/installation/18.7.0/bin
if [ -n "${HSREF_PG_BIN:-}" ]; then
	log "postgres from HSREF_PG_BIN=$HSREF_PG_BIN (record the version under Harness deviations)"
elif [ ! -x "$pgbin/postgres" ]; then
	log "postgres: unpacking pg0 0.18.1 bundle"
	pg0=$site/pg0/bin/pg0
	name=hsref-unpack-$$
	if "$pg0" start --name "$name" --data-dir "$root/$scratch/$name"; then
		"$pg0" stop --name "$name"
		"$pg0" drop --force --name "$name"
	elif command -v apt-get > /dev/null; then
		log "pg0 failed; fallback PGDG postgresql-18 + pgvector (set HSREF_PG_BIN, record the version in deviations)"
		sudo=$([ "$(id -u)" = 0 ] || echo sudo)
		$sudo apt-get install -y postgresql-18 postgresql-18-pgvector
	else
		echo "pg0 could not unpack PostgreSQL 18.7" >&2
		exit 1
	fi
fi

# 4. libfaketime.
if [ "$(uname)" = Darwin ]; then
	[ -e "$(brew --prefix)/lib/faketime/libfaketime.1.dylib" ] || brew install libfaketime
elif [ -z "${HSRUN_FAKETIME_LIB:-}" ] && ! ls /usr/lib/*/faketime/libfaketime.so.1 > /dev/null 2>&1 \
	&& [ ! -e /usr/lib/faketime/libfaketime.so.1 ]; then
	sudo=$([ "$(id -u)" = 0 ] || echo sudo)
	$sudo apt-get install -y faketime
fi
# hsrun runs only the thread-safe build (H-73).
[ -n "${HSRUN_FAKETIME_LIB:-}" ] || scripts/harness/build-faketime.sh >/dev/null

log "done; run scripts/harness/doctor.sh"
