package jsonschema

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/nkopylov/hindsight-go-port/internal/entitylabels"
	"github.com/nkopylov/hindsight-go-port/internal/pyjson"
)

const goldenDir = "../../../testdata/schemas"

type indexEntry struct {
	ID     string          `json:"id"`
	Model  string          `json:"model"`
	Config json.RawMessage `json:"config"`
	IDs    []string        `json:"fact_ids"`
}

type retainGoldenConfig struct {
	Mode     string `json:"retain_extraction_mode"`
	Causal   *bool  `json:"retain_extract_causal_links"`
	Pattern  *bool  `json:"llm_supports_string_pattern"`
	OptDims  *bool  `json:"retain_optional_fact_dimensions"`
	FreeForm *bool  `json:"entities_allow_free_form"`
}

// Server defaults for the fields a retain-extra variant leaves out.
func orDefault(b *bool, d bool) bool {
	if b == nil {
		return d
	}
	return *b
}

func retainConfig(t *testing.T, raw json.RawMessage) RetainConfig {
	t.Helper()
	var c retainGoldenConfig
	if err := json.Unmarshal(raw, &c); err != nil {
		t.Fatal(err)
	}
	var obj map[string]json.RawMessage
	if err := json.Unmarshal(raw, &obj); err != nil {
		t.Fatal(err)
	}
	var labels *entitylabels.Config
	if l, ok := obj["entity_labels"]; ok {
		v, err := pyjson.Loads(l)
		if err != nil {
			t.Fatal(err)
		}
		if labels, err = entitylabels.Parse(v); err != nil {
			t.Fatal(err)
		}
	}
	return RetainConfig{
		Mode:                  c.Mode,
		CausalLinks:           orDefault(c.Causal, true),
		StringPattern:         orDefault(c.Pattern, false),
		OptionalDimensions:    orDefault(c.OptDims, false),
		EntityLabels:          labels,
		EntitiesAllowFreeForm: orDefault(c.FreeForm, true),
	}
}

// laterTasks are golden groups whose models other tasks build; only the shared strict
// transform is checked here.
var laterTasks = map[string]string{
	"reflect/":           "P5.3 (tools_via_schema builds the value; strict = FromRaw)",
	"structured-output/": "P5.13 (StructuredResponse from the caller's schema)",
}

func TestGolden(t *testing.T) {
	b, err := os.ReadFile(filepath.Join(goldenDir, "index.json"))
	if err != nil {
		t.Fatal(err)
	}
	var index []indexEntry
	if err := json.Unmarshal(b, &index); err != nil {
		t.Fatal(err)
	}
	built, transformOnly := 0, 0
	for _, e := range index {
		t.Run(e.ID, func(t *testing.T) {
			wantStrict := readGolden(t, e.ID, "strict.json")
			wantProvider := readGolden(t, e.ID, "provider.json")
			var s *Schema
			group := e.ID[:strings.Index(e.ID, "/")+1]
			switch {
			case group == "retain/" || group == "retain-extra/":
				var err error
				if s, err = Retain(retainConfig(t, e.Config)); err != nil {
					t.Fatal(err)
				}
			case e.ID == "consolidation/dedup":
				s = ConsolidationDedup()
			case strings.HasPrefix(e.ID, "consolidation/facts-strict-"):
				s = ConsolidationFactsStrict(e.IDs)
			case strings.HasPrefix(e.ID, "consolidation/facts-"):
				s = ConsolidationFacts(e.IDs)
			case e.ID == "delta/operations":
				s = DeltaOperations()
			case e.ID == "scan/split":
				s = ScanSplit()
			case e.ID == "scan/related":
				s = ScanRelate()
			case laterTasks[group] != "":
				v, err := pyjson.LoadsString(wantProvider)
				if err != nil {
					t.Fatal(err)
				}
				raw := v.(*pyjson.OrderedMap)
				if group == "reflect/" {
					s = FromRaw(e.Model, raw)
				} else {
					s = &Schema{name: e.Model, provider: raw, strict: nil}
				}
				transformOnly++
			default:
				t.Fatalf("no builder for %s", e.ID)
			}
			if s.FormatName() != e.Model {
				t.Errorf("model name %q, want %q", s.FormatName(), e.Model)
			}
			if got := s.ProviderText(); got != wantProvider {
				t.Errorf("provider.json differs:\n%s", firstDiff(got, wantProvider))
			}
			if s.strict != nil {
				if got := s.StrictText(); got != wantStrict {
					t.Errorf("strict.json differs:\n%s", firstDiff(got, wantStrict))
				}
			}
			if laterTasks[group] == "" {
				built++
			}
		})
	}
	t.Logf("%d variants built byte-equal, %d checked by transform only (%v)", built, transformOnly, laterTasks)
}

func readGolden(t *testing.T, id, file string) string {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(goldenDir, id, file))
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func firstDiff(got, want string) string {
	g, w := strings.Split(got, "\n"), strings.Split(want, "\n")
	for i := range max(len(g), len(w)) {
		var gl, wl string
		if i < len(g) {
			gl = g[i]
		}
		if i < len(w) {
			wl = w[i]
		}
		if gl != wl {
			return "line " + itoa(i+1) + ":\n  got:  " + gl + "\n  want: " + wl
		}
	}
	return "(same lines)"
}

func itoa(i int) string { b, _ := json.Marshal(i); return string(b) }
