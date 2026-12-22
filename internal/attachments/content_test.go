package attachments

import (
	"encoding/base64"
	"encoding/json"
	"os"
	"reflect"
	"strings"
	"testing"

	"github.com/nkopylov/hindsight-go-port/internal/pyjson"
)

type goldenBlock struct {
	Type, Text string
	Filename   *string
	Source     struct {
		MediaType string `json:"media_type"`
		Data      string
	}
}

type golden struct {
	Blocks      []goldenBlock
	Allowed     []string
	Count       int
	SizeMB      int `json:"size_mb"`
	Error, Text string
	Attachments [][]*string
	Parts       json.RawMessage
	Cut         int
	Chunks      []string
	Numbers     []int64
	Selected    [][]any
}

// The cases come from tools/goldens/attachments.py.
func TestContentGoldens(t *testing.T) {
	raw, err := os.ReadFile("../../testdata/attachments/content.json")
	if err != nil {
		t.Fatal(err)
	}
	var cases []golden
	if err := json.Unmarshal(raw, &cases); err != nil {
		t.Fatal(err)
	}
	for i, g := range cases {
		var blocks []Block
		for _, b := range g.Blocks {
			blocks = append(blocks, Block{Kind: b.Type, Text: b.Text, MediaType: b.Source.MediaType, Data: b.Source.Data, Filename: b.Filename})
		}
		allowed := map[string]bool{}
		for _, id := range g.Allowed {
			allowed[id] = true
		}
		c, err := Canonicalize(blocks, Limits{Count: g.Count, SizeMB: g.SizeMB}, allowed, "items[2].content", "items[2]")
		if err != nil || g.Error != "" {
			if err == nil || err.Error() != g.Error {
				t.Errorf("case %d: error %v, want %q", i, err, g.Error)
			}
			continue
		}
		if c.Text != g.Text {
			t.Errorf("case %d: text %q, want %q", i, c.Text, g.Text)
			continue
		}
		loaded := map[string]Loaded{}
		var got [][]*string
		for _, a := range c.Attachments {
			got = append(got, []*string{&a.Hash, &a.MediaType, &a.Kind, a.Filename})
			l := Loaded{MediaType: a.MediaType, Data: a.Data, Kind: a.Kind}
			if a.Filename != nil {
				l.Filename = *a.Filename
			}
			loaded[a.ShortID()] = l
		}
		if len(got)+len(g.Attachments) > 0 && !reflect.DeepEqual(got, g.Attachments) {
			t.Errorf("case %d: attachments differ", i)
		}
		var parts any = PromptParts(c.Text, loaded)
		if parts.([]any) == nil {
			parts = c.Text
		}
		want, err := pyjson.Loads(g.Parts)
		if err != nil {
			t.Fatal(err)
		}
		if a, b := dump(t, parts), dump(t, want); a != b {
			t.Errorf("case %d: parts\n%s\nwant\n%s", i, a, b)
		}
		runes := []rune(c.Text)
		chunks := []string{string(runes[:g.Cut]), string(runes[g.Cut:])}
		own := SplitOccurrences(chunks, c.Occurrences)
		for j, text := range chunks {
			if d := DescribeOccurrences(text, own[j]); d != g.Chunks[j] {
				t.Errorf("case %d: chunk %q, want %q", i, d, g.Chunks[j])
			}
		}
		var numbers []any
		for _, n := range g.Numbers {
			numbers = append(numbers, n)
		}
		selected := [][]any{}
		for _, o := range SelectOccurrences(numbers, own[1]) {
			selected = append(selected, []any{float64(o.Block), o.Kind, o.MediaType})
		}
		if !reflect.DeepEqual(selected, g.Selected) {
			t.Errorf("case %d: selected %v, want %v", i, selected, g.Selected)
		}
	}
}

func dump(t *testing.T, v any) string {
	t.Helper()
	s, err := pyjson.Dumps(v, pyjson.Options{})
	if err != nil {
		t.Fatal(err)
	}
	return s
}

func TestAttachmentOverTheSizeLimit(t *testing.T) {
	big := base64.StdEncoding.EncodeToString([]byte(strings.Repeat("x", 1<<20+60000)))
	_, err := Canonicalize([]Block{{Kind: "image", Data: big}}, Limits{Count: 1, SizeMB: 1}, nil, "content", "content")
	if want := "content[0]: attachment is 1.1MB, exceeding the 1MB limit for a single attachment."; err == nil || err.Error() != want {
		t.Errorf("got %v, want %s", err, want)
	}
}
