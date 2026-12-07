package main

import (
	"bufio"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"flag"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"

	"github.com/nkopylov/hindsight-go-port/internal/harness/jcs"
	"github.com/nkopylov/hindsight-go-port/internal/harness/replay"
)

// verify: every text a query corpus expects the server to embed has a recorded vector in a fixture
// tree, and all those vectors come from one source (one request-parameter set), plan P3.7.

type verifyReport struct {
	Fixtures      string   `json:"fixtures"`
	Records       int      `json:"records"`
	Params        []string `json:"params"`
	Models        []string `json:"models"`
	Texts         int      `json:"texts"`
	Missing       int      `json:"missing"`
	MissingSample []string `json:"missing_sample,omitempty"`
}

func (r *verifyReport) OK() bool { return r.Missing == 0 && len(r.Params) == 1 }

func verifyCmd(args []string) int {
	fs := flag.NewFlagSet("verify", flag.ExitOnError)
	fixtures := fs.String("fixtures", "", "fixture tree: every */emb/*.json below it counts (required)")
	texts := fs.String("texts", "", "JSONL file whose rows name the embedded text (required)")
	field := fs.String("field", "embed_text", "row field with the text; null or absent means nothing is embedded")
	_ = fs.Parse(args)
	if *fixtures == "" || *texts == "" {
		fmt.Fprintln(os.Stderr, "usage: hsreplay verify --fixtures DIR --texts FILE [--field NAME]")
		return 2
	}
	rep, err := verifyEmbeddings(*fixtures, *texts, *field)
	if err != nil {
		fmt.Fprintln(os.Stderr, "hsreplay verify:", err)
		return 1
	}
	b, _ := json.MarshalIndent(rep, "", "  ")
	fmt.Println(string(b))
	if !rep.OK() {
		fmt.Fprintf(os.Stderr, "hsreplay verify: %d missing embeddings, %d embedding sources\n", rep.Missing, len(rep.Params))
		return 1
	}
	fmt.Printf("verify: %d texts, 0 missing, one embedding source\n", rep.Texts)
	return 0
}

func verifyEmbeddings(fixtures, textsPath, field string) (*verifyReport, error) {
	rep := &verifyReport{Fixtures: fixtures}
	have := map[string]bool{}
	params, models := map[string]bool{}, map[string]bool{}
	err := filepath.WalkDir(fixtures, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() || filepath.Ext(path) != ".json" || filepath.Base(filepath.Dir(path)) != "emb" {
			return nil
		}
		b, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		var rec replay.EmbRecord
		if err := json.Unmarshal(b, &rec); err != nil {
			return fmt.Errorf("%s: %w", path, err)
		}
		canon, err := jcs.Canonicalize(rec.Params)
		if err != nil {
			return fmt.Errorf("%s: params: %w", path, err)
		}
		rep.Records++
		have[rec.TextSHA256] = true
		params[string(canon)] = true
		models[rec.Model] = true
		return nil
	})
	if err != nil {
		return nil, err
	}
	f, err := os.Open(textsPath)
	if err != nil {
		return nil, err
	}
	defer func() { _ = f.Close() }()
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 1<<20), 64<<20)
	seen := map[string]bool{}
	for n := 1; sc.Scan(); n++ {
		var row map[string]json.RawMessage
		if err := json.Unmarshal(sc.Bytes(), &row); err != nil {
			return nil, fmt.Errorf("%s:%d: %w", textsPath, n, err)
		}
		raw, ok := row[field]
		if !ok || string(raw) == "null" {
			continue
		}
		var text string
		if err := json.Unmarshal(raw, &text); err != nil {
			return nil, fmt.Errorf("%s:%d: %s: %w", textsPath, n, field, err)
		}
		sum := sha256.Sum256([]byte(text))
		k := hex.EncodeToString(sum[:])
		if seen[k] {
			continue
		}
		seen[k] = true
		rep.Texts++
		if !have[k] {
			rep.Missing++
			if len(rep.MissingSample) < 10 {
				rep.MissingSample = append(rep.MissingSample, text)
			}
		}
	}
	if err := sc.Err(); err != nil {
		return nil, err
	}
	for p := range params {
		rep.Params = append(rep.Params, p)
	}
	for m := range models {
		rep.Models = append(rep.Models, m)
	}
	slices.Sort(rep.Params)
	slices.Sort(rep.Models)
	return rep, nil
}
