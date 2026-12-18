#!/bin/sh
set -u
D=tools/spikes/tokenizer
export GOTOOLCHAIN=auto
cd "$D/go2" || exit 1
[ -f go.mod ] || go mod init tokspike2 >/dev/null 2>&1
go get github.com/pkoukk/tiktoken-go@v0.1.8 github.com/pkoukk/tiktoken-go-loader@v0.0.2 >/dev/null 2>&1
go build -o tok . 2>&1 | tail -5
cd "$D" || exit 1
go2/tok < corpus.jsonl > go2.out
python3 -I cmp.py py.out go2.out
