package main

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/nkopylov/hindsight-go-port/internal/harness/replay"
)

func writeEmb(t *testing.T, dir, key, text, params string) {
	t.Helper()
	sum := sha256.Sum256([]byte(text))
	rec := &replay.EmbRecord{Key: key, Params: json.RawMessage(params), TextSHA256: hex.EncodeToString(sum[:]),
		Model: "openai/text-embedding-3-small", Embedding: json.RawMessage(`"AAAAAA=="`)}
	if err := replay.SaveEmb(dir, rec); err != nil {
		t.Fatal(err)
	}
}

func writeTexts(t *testing.T, path string, texts ...any) {
	t.Helper()
	var b strings.Builder
	for _, x := range texts {
		line, err := json.Marshal(map[string]any{"id": "r", "embed_text": x})
		if err != nil {
			t.Fatal(err)
		}
		b.Write(line)
		b.WriteByte('\n')
	}
	if err := os.WriteFile(path, []byte(b.String()), 0o644); err != nil {
		t.Fatal(err)
	}
}

func TestVerifyEmbeddings(t *testing.T) {
	root := t.TempDir()
	fx := filepath.Join(root, "public")
	params := `{"encoding_format":"base64","model":"openai/text-embedding-3-small"}`
	writeEmb(t, filepath.Join(fx, "queries"), "k1", "alpha", params)
	writeEmb(t, filepath.Join(fx, "_startup"), "k2", "beta", params)
	texts := filepath.Join(root, "q.jsonl")

	writeTexts(t, texts, "alpha", "beta", nil, "alpha")
	rep, err := verifyEmbeddings(fx, texts, "embed_text")
	if err != nil {
		t.Fatal(err)
	}
	if rep.Missing != 0 || rep.Texts != 2 || rep.Records != 2 || len(rep.Params) != 1 || !rep.OK() {
		t.Fatalf("all present: %+v", rep)
	}

	writeTexts(t, texts, "alpha", "gamma")
	if rep, err = verifyEmbeddings(fx, texts, "embed_text"); err != nil {
		t.Fatal(err)
	}
	if rep.Missing != 1 || rep.OK() || len(rep.MissingSample) != 1 || rep.MissingSample[0] != "gamma" {
		t.Fatalf("one missing: %+v", rep)
	}

	writeEmb(t, filepath.Join(fx, "queries"), "k3", "gamma", `{"encoding_format":"float","model":"openai/text-embedding-3-small"}`)
	if rep, err = verifyEmbeddings(fx, texts, "embed_text"); err != nil {
		t.Fatal(err)
	}
	if rep.Missing != 0 || len(rep.Params) != 2 || rep.OK() {
		t.Fatalf("two embedding sources must fail: %+v", rep)
	}
}
