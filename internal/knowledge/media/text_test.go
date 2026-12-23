package media

import (
	"bufio"
	"compress/gzip"
	"encoding/hex"
	"encoding/json"
	"os"
	"reflect"
	"testing"

	"github.com/nkopylov/hindsight-go-port/internal/tokenizer"
)

func encoding(t testing.TB) *tokenizer.Encoding {
	t.Helper()
	enc, err := tokenizer.Get(tokenizer.Default)
	if err != nil {
		t.Fatal(err)
	}
	return enc
}

type textCase struct {
	Text      string
	Size      int
	Passages  []string
	Drafts    [][2]*string
	Sentences []string
	Lines     []string
	Pages     []*string
	Stripped  []*string
	Raw       string
	Decoded   string
}

func pretty(v any) string {
	b, _ := json.MarshalIndent(v, "", " ")
	return string(b)
}

// HS_MEDIA_TEXTS names another file of tools/knowledgemedia/texts.py, for a longer run.
func TestTextsAsRecorded(t *testing.T) {
	path := "testdata/texts.jsonl.gz"
	if p := os.Getenv("HS_MEDIA_TEXTS"); p != "" {
		path = p
	}
	f, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = f.Close() }()
	z, err := gzip.NewReader(f)
	if err != nil {
		t.Fatal(err)
	}
	enc := encoding(t)
	lines := bufio.NewScanner(z)
	lines.Buffer(nil, 64<<20)
	n, bad := 0, 0
	for lines.Scan() {
		var c textCase
		if err := json.Unmarshal(lines.Bytes(), &c); err != nil {
			t.Fatal(err)
		}
		n++
		check := func(what string, got, want any) {
			if g, w := pretty(got), pretty(want); g != w {
				if bad++; bad <= 5 {
					t.Errorf("text %d, size %d: %s\ngot  %s\nwant %s\nof %q", n, c.Size, what, g, w, c.Text)
				}
			}
		}
		check("passages", append([]string{}, SplitIntoPassages(enc, c.Text, c.Size)...), c.Passages)
		check("sentences", append([]string{}, Sentences(enc, c.Text)...), c.Sentences)
		check("lines", append([]string{}, PackLines(enc, c.Text, c.Size)...), c.Lines)
		check("stripped", StripRepeatedLines(c.Pages), c.Stripped)
		raw, _ := hex.DecodeString(c.Raw)
		check("decoded", decodeUTF8(raw), c.Decoded)
		if c.Drafts != nil {
			drafts := [][2]*string{}
			for _, d := range SplitText(enc, c.Text, c.Size) {
				drafts = append(drafts, [2]*string{d.Text, d.WindowText})
			}
			if !reflect.DeepEqual(drafts, c.Drafts) {
				check("drafts", drafts, c.Drafts)
			}
		}
	}
	if err := lines.Err(); err != nil {
		t.Fatal(err)
	}
	if n == 0 || bad > 0 {
		t.Errorf("%d of %d texts differ", bad, n)
	}
	t.Logf("%d texts", n)
}
