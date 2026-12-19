package retain

import (
	"bufio"
	"bytes"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/nkopylov/hindsight-go-port/internal/harness/jcs"
	"github.com/nkopylov/hindsight-go-port/internal/pyiso"
	"github.com/nkopylov/hindsight-go-port/internal/pyjson"
)

const goldenDir = "../../../testdata/prompts"

func defaultConfig() Config {
	return Config{ExtractionMode: "concise", ExtractCausalLinks: true, EntitiesAllowFreeForm: true}
}

func optString(v any) string {
	s, _ := v.(string)
	return s
}

func configFrom(t testing.TB, raw any) Config {
	c := defaultConfig()
	m, _ := raw.(*pyjson.OrderedMap)
	if m == nil {
		return c
	}
	for k, v := range m.All() {
		switch k {
		case "retain_extraction_mode":
			c.ExtractionMode = optString(v)
		case "retain_extract_causal_links":
			c.ExtractCausalLinks = v.(bool)
		case "llm_supports_string_pattern":
			c.SupportsStringPattern = v.(bool)
		case "retain_optional_fact_dimensions":
			c.OptionalFactDimensions = v.(bool)
		case "entity_labels":
			c.EntityLabels = v
		case "entities_allow_free_form":
			c.EntitiesAllowFreeForm = v.(bool)
		case "llm_output_language":
			c.OutputLanguage = optString(v)
		case "retain_custom_instructions":
			c.CustomInstructions = optString(v)
		case "retain_mission":
			c.Mission = optString(v)
		default:
			t.Fatalf("unknown config key %q", k)
		}
	}
	return c
}

func get(m *pyjson.OrderedMap, k string) any {
	v, _ := m.Get(k)
	return v
}

func toInt(v any) int {
	switch x := v.(type) {
	case int64:
		return int(x)
	case float64:
		return int(x)
	}
	panic(fmt.Sprintf("not an int: %T", v))
}

func chunkFrom(t testing.TB, a *pyjson.OrderedMap) Chunk {
	ch := Chunk{
		Text:      optString(get(a, "chunk")),
		Index:     toInt(get(a, "chunk_index")),
		Total:     toInt(get(a, "total_chunks")),
		Context:   optString(get(a, "context")),
		AgentName: optString(get(a, "agent_name")),
	}
	if ed, ok := get(a, "event_date").(*pyjson.OrderedMap); ok {
		d, err := pyiso.FromISOFormat(get(ed, "$dt").(string))
		if err != nil {
			t.Fatal(err)
		}
		ch.EventDate = &d
	}
	if md, ok := get(a, "metadata").(*pyjson.OrderedMap); ok {
		for k, v := range md.All() {
			ch.Metadata = append(ch.Metadata, MetadataItem{Key: k, Value: v.(string)})
		}
	}
	return ch
}

func render(t testing.TB, builder string, a *pyjson.OrderedMap) []byte {
	c := configFrom(t, get(a, "config"))
	switch builder {
	case "retain.extraction_prompt":
		ep, err := BuildExtractionPrompt(c)
		if err != nil {
			t.Fatal(err)
		}
		return []byte(ep.SystemPrompt)
	case "retain.chunk_parts":
		parts, err := BuildChunkPromptParts(c, chunkFrom(t, a), nil)
		if err != nil {
			t.Fatal(err)
		}
		b, err := jcs.Marshal([]any{
			map[string]any{"role": "system", "content": parts.SystemPrompt},
			map[string]any{"role": "user", "content": parts.UserMessage},
		})
		if err != nil {
			t.Fatal(err)
		}
		return b
	case "retain.shape_repair":
		ep, err := BuildExtractionPrompt(c)
		if err != nil {
			t.Fatal(err)
		}
		var foreign []string
		for _, k := range get(a, "foreign_keys").([]any) {
			foreign = append(foreign, k.(string))
		}
		var v any
		if msg, ok := ShapeRepairMessage(toInt(get(a, "unreadable")), toInt(get(a, "total")), foreign, ep.Schema.FactKeys()); ok {
			v = msg
		}
		s, err := pyjson.Dumps(v, pyjson.Options{Indent: pyjson.Spaces(1)})
		if err != nil {
			t.Fatal(err)
		}
		return []byte(s)
	}
	t.Fatalf("unknown builder %s", builder)
	return nil
}

func TestGolden(t *testing.T) {
	f, err := os.Open(filepath.Join(goldenDir, "cases.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = f.Close() }()
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 1<<20), 1<<24)
	counts := map[string]int{}
	for sc.Scan() {
		v, err := pyjson.Loads(sc.Bytes())
		if err != nil {
			t.Fatal(err)
		}
		c := v.(*pyjson.OrderedMap)
		builder := get(c, "builder").(string)
		if !strings.HasPrefix(builder, "retain.") {
			continue
		}
		id := get(c, "id").(string)
		if _, ok := c.Get("expect_error"); ok {
			t.Fatalf("%s: error cases are not handled", id)
		}
		want, err := os.ReadFile(filepath.Join(goldenDir, "golden", id+".out"))
		if err != nil {
			t.Fatal(err)
		}
		counts[builder]++
		t.Run(id, func(t *testing.T) {
			got := render(t, builder, get(c, "args").(*pyjson.OrderedMap))
			if !bytes.Equal(got, want) {
				t.Errorf("mismatch\n%s", firstDiff(want, got))
			}
		})
	}
	if err := sc.Err(); err != nil {
		t.Fatal(err)
	}
	for _, b := range []string{"retain.extraction_prompt", "retain.chunk_parts", "retain.shape_repair"} {
		if counts[b] == 0 {
			t.Errorf("no %s cases", b)
		}
	}
	t.Logf("cases: %v", counts)
}

func firstDiff(want, got []byte) string {
	i := 0
	for i < len(want) && i < len(got) && want[i] == got[i] {
		i++
	}
	lo := max(0, i-80)
	return fmt.Sprintf("first difference at byte %d (want %d bytes, got %d)\nwant: %q\n got: %q",
		i, len(want), len(got), want[lo:min(len(want), i+80)], got[lo:min(len(got), i+80)])
}

func TestShapeRepairNeedsUnreadableFactsAndExpectedKeys(t *testing.T) {
	if _, ok := ShapeRepairMessage(0, 3, []string{"x"}, []string{"what"}); ok {
		t.Error("no unreadable fact gave a message")
	}
	if _, ok := ShapeRepairMessage(2, 3, []string{"x"}, nil); ok {
		t.Error("empty expected keys gave a message")
	}
	if msg, ok := ShapeRepairMessage(2, 3, nil, []string{"what"}); !ok || strings.Contains(msg, "not in the schema") {
		t.Errorf("no foreign keys: %q, %v", msg, ok)
	}
}

func TestEventDateYearUnpaddedLikeGlibc(t *testing.T) {
	got, err := FormatEventDate(pyiso.DateTime{Year: 999, Month: 3, Day: 7})
	if want := "Thursday, March 07, 999 (0999-03-07T00:00:00+00:00)"; err != nil || got != want {
		t.Fatalf("got %q, %v; want %q", got, err, want)
	}
}

func TestPlaceholderEventDateIsValueError(t *testing.T) {
	_, err := BuildUserMessage(Chunk{Text: "x", Total: 1, EventDate: &pyiso.DateTime{Year: 9999, Month: 1, Day: 1}}, "", "", false)
	if err == nil || err.Error() != "Date year 9999 is a placeholder, not a date." {
		t.Fatalf("err = %v", err)
	}
}
