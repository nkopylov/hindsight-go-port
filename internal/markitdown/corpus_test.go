package markitdown

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

const corpus = "testdata/corpus"

func caption(_ context.Context, mime string, _ []byte) (string, error) {
	return "data:" + mime + " A picture of *something*\nin two lines.\n", nil
}

// Every file of the corpus, written by tools/markitdown/corpus.py, against what markitdown made of
// it, recorded by tools/markitdown/record.py. A file whose text may differ is in inexact with the
// lowest similarity it may have.
func TestCorpus(t *testing.T) {
	entries, err := os.ReadDir(corpus)
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range entries {
		name := e.Name()
		base := strings.TrimSuffix(strings.TrimSuffix(name, ".md"), ".err")
		if _, err := os.Stat(filepath.Join(corpus, base)); base != name && err == nil {
			continue
		}
		t.Run(name, func(t *testing.T) {
			data, err := os.ReadFile(filepath.Join(corpus, name))
			if err != nil {
				t.Fatal(err)
			}
			got, gotErr := Convert(context.Background(), data, name, Options{Caption: caption})
			want, err := os.ReadFile(filepath.Join(corpus, name+".md"))
			if err != nil {
				if gotErr == nil && got != "" {
					t.Fatalf("the reference fails, the port answers\n%s", got)
				}
				t.Logf("fails as the reference does: %v", gotErr)
				return
			}
			if gotErr != nil {
				t.Fatal(gotErr)
			}
			least, ok := inexact[name]
			if !ok {
				least = 1
			}
			s := similarity(got, string(want))
			t.Logf("similarity %.4f", s)
			if s < least {
				t.Errorf("similarity %.4f, want %.4f\n--- got\n%s\n--- want\n%s", s, least, got, want)
			}
		})
	}
}

var inexact = map[string]float64{
	// The reference writes (cid:127) for the bullets.
	"prose.pdf": 0.99,
}

// similarity is the share of words two texts have in common, in order; 1 only for equal texts.
func similarity(a, b string) float64 {
	if a == b {
		return 1
	}
	x, y := strings.Fields(a), strings.Fields(b)
	row := make([]int, len(y)+1)
	for _, w := range x {
		diag := 0
		for j, v := range y {
			up := row[j+1]
			if w == v {
				row[j+1] = diag + 1
			} else {
				row[j+1] = max(up, row[j])
			}
			diag = up
		}
	}
	return min(0.9999, 2*float64(slices.Max(row))/float64(max(1, len(x)+len(y))))
}
