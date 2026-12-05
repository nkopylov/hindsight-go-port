#!/bin/sh
# Proves the forbidigo rules in .golangci.yml: time.Now/Since/Until (also via an import
# alias) fail in a server package and pass in internal/clock, internal/harness/**, cmd/hs*;
# uuid.New/NewString fail outside internal/ids.
# Works on a throwaway module under runs/ so the real tree is never touched.
set -eu

root=$(cd "$(dirname "$0")/../.." && pwd)
lint=${GOLANGCI_LINT:-$root/bin/golangci-lint}
[ -x "$lint" ] || lint=golangci-lint

mkdir -p "$root/runs"
tmp=$(mktemp -d "$root/runs/lint-selftest.XXXXXX")
trap 'rm -rf "$tmp"' EXIT

sed -e '/^ignore (/,/^)/d' -e '/^ignore /d' "$root/go.mod" > "$tmp/go.mod"
cp "$root/.golangci.yml" "$tmp/"

# A stand-in github.com/google/uuid keeps the self-test offline.
mkdir -p "$tmp/fakeuuid"
printf 'module github.com/google/uuid\n\ngo 1.21\n' > "$tmp/fakeuuid/go.mod"
cat > "$tmp/fakeuuid/uuid.go" <<'EOF'
package uuid

type UUID [16]byte

func New() UUID { return UUID{} }

func NewString() string { return "" }
EOF
(cd "$tmp" && go mod edit -require=github.com/google/uuid@v1.6.0 -replace=github.com/google/uuid=./fakeuuid)

put() { # dir package
	mkdir -p "$tmp/$1"
	cat > "$tmp/$1/clock.go" <<EOF
package $2

import "time"

func Now() time.Time { return time.Now() }

func Left(t time.Time) time.Duration { return time.Until(t) }
EOF
	cat > "$tmp/$1/alias.go" <<EOF
package $2

import tm "time"

func Age(t tm.Time) tm.Duration { return tm.Since(t) }
EOF
}
put internal/linttest linttest
put internal/harness/linttest linttest
put internal/clock clock
put cmd/hslinttest main
printf 'func main() {}\n' >> "$tmp/cmd/hslinttest/clock.go"

putuuid() { # dir package
	mkdir -p "$tmp/$1"
	cat > "$tmp/$1/ids.go" <<EOF
package $2

import "github.com/google/uuid"

func ID() uuid.UUID { return uuid.New() }
EOF
	cat > "$tmp/$1/idsalias.go" <<EOF
package $2

import u "github.com/google/uuid"

func IDString() string { return u.NewString() }
EOF
}
putuuid internal/x x
putuuid internal/ids ids

fail=0
out=$(cd "$tmp" && "$lint" run ./internal/linttest/... 2>&1) && rc=0 || rc=$?
n=$(printf '%s\n' "$out" | grep -c '(forbidigo)$' || true)
if [ "$rc" -ne 0 ] && [ "$n" -eq 3 ]; then
	echo "ok   internal/linttest: refused ($n forbidigo findings: Now, aliased Since, Until)"
else
	echo "FAIL internal/linttest: rc=$rc forbidigo=$n"; printf '%s\n' "$out"; fail=1
fi

out=$(cd "$tmp" && "$lint" run ./internal/x/... 2>&1) && rc=0 || rc=$?
n=$(printf '%s\n' "$out" | grep -c '(forbidigo)$' || true)
if [ "$rc" -ne 0 ] && [ "$n" -eq 2 ]; then
	echo "ok   internal/x: refused ($n forbidigo findings: uuid.New, aliased NewString)"
else
	echo "FAIL internal/x: rc=$rc forbidigo=$n"; printf '%s\n' "$out"; fail=1
fi

for pkg in internal/harness/linttest internal/clock cmd/hslinttest internal/ids; do
	if out=$(cd "$tmp" && "$lint" run "./$pkg/..." 2>&1); then
		echo "ok   $pkg: allowed"
	else
		echo "FAIL $pkg: refused"; printf '%s\n' "$out"; fail=1
	fi
done

[ "$fail" -eq 0 ] && echo "lint self-test: ok"
exit "$fail"
