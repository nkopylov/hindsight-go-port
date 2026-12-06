package preview

import (
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"testing"

	"github.com/nkopylov/hindsight-go-port/internal/pyjson"
)

type fakeConfig map[string]any

func (f fakeConfig) Get(name string) any { return f[name] }

func sp(s string) *string { return &s }

func rendered() *Preview {
	return &Preview{
		Messages: []Message{
			{Role: "system", Blocks: []Block{{Field: "retain_mission"}, {Field: "llm_output_language"}, {Section: "directives"}}},
			{Role: "user", Blocks: []Block{{Field: "entity_labels", Editable: true}, {Field: "retain_extract_causal_links", Editable: true}}},
		},
		RunSettings: []RunSetting{{Field: "retain_chunk_size"}, {Field: "x", Editable: true}},
		Strategy:    sp("stale"),
		Strategies:  []string{"stale"},
	}
}

func TestFinishEditable(t *testing.T) {
	p := rendered()
	finish(p, "consolidation", sp("deep"), fakeConfig{})
	var got []bool
	for _, m := range p.Messages {
		for _, b := range m.Blocks {
			got = append(got, b.Editable)
		}
	}
	for _, r := range p.RunSettings {
		got = append(got, r.Editable)
	}
	if want := []bool{true, false, false, true, false, true, false}; !slices.Equal(got, want) {
		t.Fatalf("editable %v, want %v", got, want)
	}
	if p.Strategy != nil || p.Strategies != nil {
		t.Fatalf("non-retain strategy fields %v %v", p.Strategy, p.Strategies)
	}
}

func TestFinishRetainStrategy(t *testing.T) {
	strategies := pyjson.NewOrderedMap()
	for _, k := range []string{"zeta", "Beta", "alpha", "épée", "_x"} {
		strategies.Set(k, pyjson.NewOrderedMap())
	}
	for _, c := range []struct {
		name     string
		strategy *string
		cfg      fakeConfig
		want     *string
	}{
		{"named", sp("zeta"), fakeConfig{"retain_default_strategy": "alpha"}, sp("zeta")},
		{"default", nil, fakeConfig{"retain_default_strategy": "alpha"}, sp("alpha")},
		{"empty-falls-back", sp(""), fakeConfig{"retain_default_strategy": "alpha"}, sp("alpha")},
		{"empty-empty", sp(""), fakeConfig{"retain_default_strategy": ""}, sp("")},
		{"empty-none", sp(""), fakeConfig{}, nil},
		{"none", nil, fakeConfig{}, nil},
		{"unknown-kept", sp("nope"), fakeConfig{}, sp("nope")},
	} {
		c.cfg["retain_strategies"] = strategies
		p := rendered()
		finish(p, "retain", c.strategy, c.cfg)
		if (p.Strategy == nil) != (c.want == nil) || (p.Strategy != nil && *p.Strategy != *c.want) {
			t.Errorf("%s: strategy %v, want %v", c.name, p.Strategy, c.want)
		}
		if want := []string{"Beta", "_x", "alpha", "zeta", "épée"}; !slices.Equal(p.Strategies, want) {
			t.Errorf("%s: strategies %q, want %q", c.name, p.Strategies, want)
		}
	}
	p := rendered()
	finish(p, "retain", nil, fakeConfig{})
	if p.Strategies == nil || len(p.Strategies) != 0 {
		t.Fatalf("no strategies: %#v", p.Strategies)
	}
}

func TestRegisterUnknownOperation(t *testing.T) {
	defer func() {
		if recover() == nil {
			t.Fatal("no panic")
		}
	}()
	Register("recall", nil)
}

// TestGoldenEditable checks the editable marking against every block and run setting of the
// reference's captured previews (tools/previewcapture).
func TestGoldenEditable(t *testing.T) {
	files, err := filepath.Glob("../../../testdata/golden/preview/*/*.json")
	if err != nil || len(files) < 50 {
		t.Fatalf("%d golden files (%v)", len(files), err)
	}
	type item struct {
		Field    string `json:"field"`
		Editable bool   `json:"editable"`
	}
	checked := 0
	for _, f := range files {
		data, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		var c struct {
			Status   int `json:"status"`
			Response struct {
				Messages []struct {
					Blocks []item `json:"blocks"`
				} `json:"messages"`
				RunSettings []item `json:"run_settings"`
			} `json:"response"`
		}
		if err := json.Unmarshal(data, &c); err != nil {
			t.Fatalf("%s: %v", f, err)
		}
		items := c.Response.RunSettings
		for _, m := range c.Response.Messages {
			items = append(items, m.Blocks...)
		}
		p := &Preview{}
		for _, it := range items {
			p.RunSettings = append(p.RunSettings, RunSetting{Field: it.Field})
		}
		finish(p, "consolidation", nil, fakeConfig{})
		for i, it := range items {
			if p.RunSettings[i].Editable != it.Editable {
				t.Errorf("%s: field %q editable %v, reference %v", filepath.Base(f), it.Field, p.RunSettings[i].Editable, it.Editable)
			}
			checked++
		}
	}
	t.Logf("%d files, %d blocks and run settings", len(files), checked)
}
