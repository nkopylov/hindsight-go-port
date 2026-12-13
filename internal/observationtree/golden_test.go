package observationtree

import (
	"compress/gzip"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

type goldenObs struct {
	ID            string   `json:"id"`
	Text          string   `json:"text"`
	ProofCount    int      `json:"proof_count"`
	Entities      []string `json:"entities"`
	Tags          []string `json:"tags"`
	OccurredStart *string  `json:"occurred_start"`
	OccurredEnd   *string  `json:"occurred_end"`
	MentionedAt   *string  `json:"mentioned_at"`
	UpdatedAt     *string  `json:"updated_at"`
}

type goldenInput struct {
	Observations []goldenObs `json:"observations"`
	BankTitle    string      `json:"bank_title"`
	TZ           *string     `json:"tz"`
}

func parseTime(t testing.TB, s *string) *time.Time {
	if s == nil {
		return nil
	}
	v, err := time.Parse("2006-01-02T15:04:05.999999-07:00", *s)
	if err != nil {
		t.Fatal(err)
	}
	return &v
}

func (in goldenInput) observations(t testing.TB) ([]Observation, *time.Location) {
	out := make([]Observation, len(in.Observations))
	for i, o := range in.Observations {
		out[i] = Observation{ID: o.ID, Text: o.Text, ProofCount: o.ProofCount, Entities: o.Entities, Tags: o.Tags,
			OccurredStart: parseTime(t, o.OccurredStart), OccurredEnd: parseTime(t, o.OccurredEnd),
			MentionedAt: parseTime(t, o.MentionedAt), UpdatedAt: parseTime(t, o.UpdatedAt)}
	}
	tz := time.UTC
	if in.TZ != nil {
		var err error
		if tz, err = time.LoadLocation(*in.TZ); err != nil {
			t.Fatal(err)
		}
	}
	return out, tz
}

func body(t testing.TB, obs []Observation, title string, tz *time.Location) string {
	b, err := Response(Build(obs, title, tz)).AppendJSON(nil)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func firstDiff(a, b string) string {
	i := 0
	for i < len(a) && i < len(b) && a[i] == b[i] {
		i++
	}
	lo := max(0, i-200)
	return "go:     ..." + a[lo:min(len(a), i+200)] + "\npython: ..." + b[lo:min(len(b), i+200)]
}

// TestGolden builds every corpus bank of testdata/obstree (written by
// tools/pyoracle/obstree_goldens.py) and compares the response body with the reference's, byte for byte.
func TestGolden(t *testing.T) {
	files, err := filepath.Glob("../../testdata/obstree/*.json.gz")
	if err != nil || len(files) == 0 {
		t.Fatalf("no golden files: %v", err)
	}
	for _, path := range files {
		name := strings.TrimSuffix(filepath.Base(path), ".json.gz")
		t.Run(name, func(t *testing.T) {
			f, err := os.Open(path)
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = f.Close() }()
			zr, err := gzip.NewReader(f)
			if err != nil {
				t.Fatal(err)
			}
			raw, err := io.ReadAll(zr)
			if err != nil {
				t.Fatal(err)
			}
			var doc struct {
				Input  goldenInput `json:"input"`
				Output string      `json:"output"`
			}
			if err := json.Unmarshal(raw, &doc); err != nil {
				t.Fatal(err)
			}
			obs, tz := doc.Input.observations(t)
			if got := body(t, obs, doc.Input.BankTitle, tz); got != doc.Output {
				t.Errorf("body differs (%d vs %d bytes)\n%s", len(got), len(doc.Output), firstDiff(got, doc.Output))
			}
		})
	}
}
