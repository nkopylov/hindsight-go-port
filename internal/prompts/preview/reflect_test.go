package preview

import (
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nkopylov/hindsight-go-port/internal/clock"
	"github.com/nkopylov/hindsight-go-port/internal/config"
	reflectp "github.com/nkopylov/hindsight-go-port/internal/prompts/reflect"
)

type goldenStep struct {
	Method string `json:"method"`
	Path   string `json:"path"`
	JSON   struct {
		Name     *string        `json:"name"`
		Mission  *string        `json:"mission"`
		Updates  map[string]any `json:"updates"`
		Content  string         `json:"content"`
		Priority int            `json:"priority"`
		IsActive *bool          `json:"is_active"`
		Tags     []string       `json:"tags"`
	} `json:"json"`
}

// reflectInputFromSetup is what the reference reads for a reflect preview after the golden's
// setup: the stored profile with the config overlaid (a PUT mission is stored as reflect_mission
// too) and the active untagged directives in list order (priority, then newest first).
func reflectInputFromSetup(bank string, setup []goldenStep, lang *string) reflectInput {
	name := bank
	mission := ""
	settings := map[string]any{"disposition_skepticism": 3.0, "disposition_literalism": 3.0, "disposition_empathy": 3.0}
	type dir struct {
		d        reflectp.Directive
		priority int
	}
	var dirs []dir
	for _, s := range setup {
		switch {
		case s.Method == "PUT":
			if s.JSON.Name != nil {
				name = *s.JSON.Name
			}
			if s.JSON.Mission != nil {
				mission = *s.JSON.Mission
				settings["reflect_mission"] = mission
			}
		case s.Path == "/config":
			for k, v := range s.JSON.Updates {
				settings[k] = v
			}
		case s.Path == "/directives":
			if (s.JSON.IsActive == nil || *s.JSON.IsActive) && len(s.JSON.Tags) == 0 {
				d := reflectp.Directive{Content: s.JSON.Content}
				if s.JSON.Name != nil {
					d.Name = *s.JSON.Name
				}
				dirs = append([]dir{{d, s.JSON.Priority}}, dirs...)
			}
		}
	}
	in := reflectInput{Language: lang, ReflectMission: optString(settings["reflect_mission"]), StoreDocumentText: true}
	if v, ok := settings["store_document_text"].(bool); ok {
		in.StoreDocumentText = v
	}
	if in.ReflectMission != nil && *in.ReflectMission != "" {
		mission = *in.ReflectMission
	}
	in.Profile = reflectp.BankProfile{Name: &name, Mission: mission, Disposition: map[string]int{
		"skepticism": int(settings["disposition_skepticism"].(float64)),
		"literalism": int(settings["disposition_literalism"].(float64)),
		"empathy":    int(settings["disposition_empathy"].(float64)),
	}}
	slices.SortStableFunc(dirs, func(a, b dir) int { return b.priority - a.priority })
	for _, d := range dirs {
		in.Directives = append(in.Directives, d.d)
	}
	in.TZ = time.UTC
	if tz, _ := settings["default_timezone"].(string); tz != "" {
		in.TZ, _ = time.LoadLocation(tz)
	}
	return in
}

// TestReflectGolden renders every reflect preview the reference captured (tools/previewcapture;
// variant lang runs with HINDSIGHT_API_LLM_OUTPUT_LANGUAGE=ru) at the pair's frozen clock and
// requires the reference's blocks.
func TestReflectGolden(t *testing.T) {
	files, err := filepath.Glob("../../../testdata/golden/preview/*/*-reflect.json")
	if err != nil || len(files) < 20 {
		t.Fatalf("%d golden files (%v)", len(files), err)
	}
	clk := clock.NewFixed(time.Date(2026, 3, 1, 9, 0, 0, 0, time.UTC))
	checked := 0
	for _, f := range files {
		data, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		var c struct {
			Bank     string       `json:"bank"`
			Setup    []goldenStep `json:"setup"`
			Status   int          `json:"status"`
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
		var lang *string
		if filepath.Base(filepath.Dir(f)) == "lang" {
			ru := "ru"
			lang = &ru
		}
		p, err := renderReflect(reflectInputFromSetup(c.Bank, c.Setup, lang), clk)
		if err != nil {
			t.Fatalf("%s: %v", f, err)
		}
		finish(p, "reflect", nil, nil)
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
	if checked < 20 {
		t.Fatalf("only %d reflect previews checked", checked)
	}
	t.Logf("%d reflect previews", checked)
}

func TestReflectDecisionOrchestrated(t *testing.T) {
	typesafe, none, empty := "TypeSafe", "none", ""
	cases := []struct {
		use      any
		global   string
		own      *string
		expected bool
	}{
		{true, "none", nil, false},
		{true, "hindsight", nil, true},
		{false, "hindsight", nil, false},
		{nil, "typesafe", nil, false},
		{true, "none", &typesafe, true},
		{true, "hindsight", &none, false},
		{true, "hindsight", &empty, true},
		{true, "openai", nil, true},
		{true, "gemini", nil, true},
		{true, "cloudflare", nil, true},
		{true, "anthropic", nil, false},
	}
	for i, c := range cases {
		st := &config.StaticConfig{DecisionModelProvider: c.global, ReflectDecisionModelProvider: c.own}
		if got := decisionOrchestrated(c.use, st); got != c.expected {
			t.Errorf("case %d: %v, want %v", i, got, c.expected)
		}
	}
	clk := clock.NewFixed(time.Date(2026, 3, 1, 9, 0, 0, 0, time.UTC))
	text := func(orchestrated bool) string {
		p, err := renderReflect(reflectInput{DecisionOrchestrated: orchestrated, TZ: time.UTC, StoreDocumentText: true}, clk)
		if err != nil {
			t.Fatal(err)
		}
		var s strings.Builder
		for _, b := range p.Messages[0].Blocks {
			if b.Active {
				s.WriteString(b.Text)
			}
		}
		return s.String()
	}
	if strings.Contains(text(true), "answer_ready()") || !strings.Contains(text(false), "answer_ready()") {
		t.Error("answer_ready step must follow the decision model")
	}
}
