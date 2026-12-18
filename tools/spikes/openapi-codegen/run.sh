#!/bin/sh
# Spike: can oapi-codegen v2.9.0 / ogen v1.27.0 generate + compile types from Hindsight's openapi.json (3.1.0)?
set -u
SPEC=/Users/dev/joy/hindsight-go-port/.claude/worktrees/plan-initial/reference/hindsight-docs/static/openapi.json
W=tools/spikes/openapi-codegen/work
rm -rf "$W"; mkdir -p "$W/oapi" "$W/ogen"
export GOTOOLCHAIN=auto GOFLAGS=-mod=mod
cd "$W/oapi" || exit 1
go mod init spike/oapi >/dev/null 2>&1
cat > cfg.yaml <<EOF
package: api
generate:
  models: true
  std-http-server: true
output: api.gen.go
EOF
echo "== oapi-codegen generate"
go run github.com/oapi-codegen/oapi-codegen/v2/cmd/oapi-codegen@v2.9.0 -config cfg.yaml "$SPEC" > gen.log 2>&1; echo "exit=$?"; tail -20 gen.log
if [ -f api.gen.go ]; then
  wc -l api.gen.go
  go get github.com/oapi-codegen/runtime@v1.9.1 >/dev/null 2>&1
  go mod tidy >/dev/null 2>&1
  echo "== oapi build"; go build ./... 2>&1 | head -20; echo "build exit=$?"
  echo "== sample RecallRequest"; awk '/^type RecallRequest struct/,/^}/' api.gen.go | head -60
fi
cd "$W/ogen" || exit 1
go mod init spike/ogen >/dev/null 2>&1
echo "== ogen generate"
go run github.com/ogen-go/ogen/cmd/ogen@v1.27.0 --target api --package api --clean "$SPEC" > gen.log 2>&1; echo "exit=$?"; tail -25 gen.log
if [ -d api ]; then
  go mod tidy >/dev/null 2>&1
  echo "== ogen build"; go build ./... 2>&1 | head -20; echo "build exit=$?"
  ls api | head; cat api/*.go | wc -l
fi
