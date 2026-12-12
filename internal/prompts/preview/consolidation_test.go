package preview

import (
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"testing"
)

type goldenBlock struct {
	Text     string   `json:"text"`
	Source   string   `json:"source"`
	Field    string   `json:"field"`
	Section  string   `json:"section"`
	Heading  string   `json:"heading"`
	Active   bool     `json:"active"`
	Value    *string  `json:"value"`
	Kind     string   `json:"kind"`
	Choices  []string `json:"choices"`
	Editable bool     `json:"editable"`
}

// TestConsolidationGolden renders every consolidation preview the reference captured
// (tools/previewcapture; variant lang runs with HINDSIGHT_API_LLM_OUTPUT_LANGUAGE=ru) from the
// settings its setup wrote, and requires the reference's blocks.
func TestConsolidationGolden(t *testing.T) {
	files, err := filepath.Glob("../../../testdata/golden/preview/*/*-consolidation.json")
	if err != nil || len(files) < 10 {
		t.Fatalf("%d golden files (%v)", len(files), err)
	}
	checked := 0
	for _, f := range files {
		data, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		var c struct {
			Setup []struct {
				JSON struct {
					Updates map[string]any `json:"updates"`
				} `json:"json"`
			} `json:"setup"`
			Status   int `json:"status"`
			Response struct {
				Messages []struct {
					Role   string        `json:"role"`
					Blocks []goldenBlock `json:"blocks"`
				} `json:"messages"`
			} `json:"response"`
		}
		if err := json.Unmarshal(data, &c); err != nil {
			t.Fatalf("%s: %v", f, err)
		}
		if c.Status != 200 {
			continue
		}
		settings := map[string]any{"default_timezone": "UTC"}
		for _, s := range c.Setup {
			for k, v := range s.JSON.Updates {
				settings[k] = v
			}
		}
		var lang *string
		if filepath.Base(filepath.Dir(f)) == "lang" {
			ru := "ru"
			lang = &ru
		}
		p, err := renderConsolidation(lang, optString(settings["observations_mission"]), optString(settings["default_timezone"]))
		if err != nil {
			t.Fatalf("%s: %v", f, err)
		}
		finish(p, "consolidation", nil, nil)
		if len(p.Messages) != len(c.Response.Messages) {
			t.Fatalf("%s: %d messages, reference %d", f, len(p.Messages), len(c.Response.Messages))
		}
		for i, m := range p.Messages {
			var got []goldenBlock
			for _, b := range m.Blocks {
				got = append(got, goldenBlock(b))
			}
			want := c.Response.Messages[i]
			if m.Role != want.Role || !reflect.DeepEqual(got, want.Blocks) {
				gj, _ := json.Marshal(got)
				wj, _ := json.Marshal(want.Blocks)
				t.Errorf("%s message %d:\n got %s\nwant %s", filepath.Base(f), i, gj, wj)
			}
		}
		checked++
	}
	if checked < 10 {
		t.Fatalf("only %d consolidation previews checked", checked)
	}
	t.Logf("%d consolidation previews", checked)
}
