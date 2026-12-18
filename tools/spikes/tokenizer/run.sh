#!/bin/sh
set -u
D=tools/spikes/tokenizer
export GOTOOLCHAIN=auto
cd "$D/go" || exit 1
[ -f go.mod ] || go mod init tokspike >/dev/null 2>&1
go get github.com/tiktoken-go/tokenizer@v0.10.0 >/dev/null 2>&1
go build -o tok . 2>&1 | tail -5
cd "$D" || exit 1
python3 -I gen.py > corpus.jsonl
py/.venv/bin/python -I py.py < corpus.jsonl > py.out
go/tok < corpus.jsonl > go.out
python3 -I cmp.py py.out go.out
