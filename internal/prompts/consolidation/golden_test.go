package consolidation

import (
	"bufio"
	"bytes"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/nkopylov/hindsight-go-port/internal/harness/jcs"
	"github.com/nkopylov/hindsight-go-port/internal/llm"
	"github.com/nkopylov/hindsight-go-port/internal/pyfmt"
	"github.com/nkopylov/hindsight-go-port/internal/pyiso"
	"github.com/nkopylov/hindsight-go-port/internal/pyjson"
	"github.com/nkopylov/hindsight-go-port/internal/worker/pyerrors"
)

const goldenDir = "../../../testdata/prompts"

func get(m *pyjson.OrderedMap, k string) any {
	v, _ := m.Get(k)
	return v
}

func str(v any) string {
	s, _ := v.(string)
	return s
}

// decodeTime is a case value: {"$dt": iso} is a datetime, anything else stays as it is.
func decodeTime(t testing.TB, v any) any {
	if m, ok := v.(*pyjson.OrderedMap); ok {
		d, err := pyiso.FromISOFormat(get(m, "$dt").(string))
		if err != nil {
			t.Fatal(err)
		}
		return d
	}
	return v
}

func timesOf(t testing.TB, m *pyjson.OrderedMap) Times {
	return Times{OccurredStart: decodeTime(t, get(m, "occurred_start")), OccurredEnd: decodeTime(t, get(m, "occurred_end")),
		MentionedAt: decodeTime(t, get(m, "mentioned_at"))}
}

func strings_(v any) []string {
	var out []string
	for _, x := range v.([]any) {
		out = append(out, x.(string))
	}
	return out
}

func location(t testing.TB, name any) *time.Location {
	s, _ := name.(string)
	if s == "" {
		return time.UTC
	}
	if s[0] == '+' || s[0] == '-' {
		var h, m int
		if _, err := fmt.Sscanf(s[1:], "%d:%d", &h, &m); err != nil {
			t.Fatal(err)
		}
		off := (h*60 + m) * 60
		if s[0] == '-' {
			off = -off
		}
		return time.FixedZone("", off)
	}
	loc, err := time.LoadLocation(s)
	if err != nil {
		t.Fatal(err)
	}
	return loc
}

func batchInput(t testing.TB, a *pyjson.OrderedMap) BatchInput {
	in := BatchInput{SourceFacts: map[string]SourceFact{}}
	for _, x := range get(a, "memories").([]any) {
		m := x.(*pyjson.OrderedMap)
		in.Memories = append(in.Memories, Memory{ID: str(get(m, "id")), Text: str(get(m, "text")), Times: timesOf(t, m)})
	}
	for _, x := range get(a, "observations").([]any) {
		m := x.(*pyjson.OrderedMap)
		o := Observation{ID: str(get(m, "id")), Text: str(get(m, "text")), Times: timesOf(t, m)}
		if ids, ok := get(m, "source_fact_ids").([]any); ok {
			o.SourceFactIDs = strings_(ids)
		}
		in.Observations = append(in.Observations, o)
	}
	for _, x := range get(a, "source_facts").([]any) {
		m := x.(*pyjson.OrderedMap)
		in.SourceFacts[str(get(m, "id"))] = SourceFact{Text: str(get(m, "text")), Times: timesOf(t, m)}
	}
	c := get(a, "config").(*pyjson.OrderedMap)
	in.Config = BatchConfig{OutputLanguage: str(get(c, "llm_output_language")),
		ObservationsMission: str(get(c, "observations_mission")), DefaultTimezone: str(get(c, "default_timezone"))}
	if r, ok := get(a, "remaining_observation_slots").(int64); ok {
		n := int(r)
		in.RemainingSlots = &n
	}
	in.MaxObservations = int(get(a, "max_observations_per_scope").(int64))
	if cl, ok := get(a, "closest").(*pyjson.OrderedMap); ok {
		in.Closest = map[string][]string{}
		for k, v := range cl.All() {
			in.Closest[k] = strings_(v)
		}
	}
	return in
}

func messagesJSON(t testing.TB, msgs []llm.Message) []byte {
	list := make([]any, len(msgs))
	for i, m := range msgs {
		list[i] = map[string]any{"role": m.Role, "content": m.Content}
	}
	b, err := jcs.Marshal(list)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

// render is the builder's golden form, or the Python class of the error it raised.
func render(t testing.TB, builder string, a *pyjson.OrderedMap) ([]byte, error) {
	switch builder {
	case "consolidation.system":
		s, err := SystemPrompt(str(get(a, "llm_output_language")))
		return []byte(s), err
	case "consolidation.input":
		s, err := Input(str(get(a, "facts_text")), str(get(a, "observations_text")), str(get(a, "observations_mission")),
			str(get(a, "observation_capacity_note")), str(get(a, "timezone_name")))
		return []byte(s), err
	case "consolidation.dedup":
		s, err := DedupPrompt(str(get(a, "new")), str(get(a, "existing")))
		return []byte(s), err
	case "consolidation.prompt_time":
		s, err := PromptTime(decodeTime(t, get(a, "value")), location(t, get(a, "tz")))
		if err != nil {
			return nil, err
		}
		var v any
		if s != "" {
			v = s
		}
		out, err := pyjson.Dumps(v, pyjson.Options{Indent: pyjson.Spaces(1)})
		return []byte(out), err
	case "consolidation.batch", "consolidation.reask":
		b, err := BuildBatch(batchInput(t, a))
		if err != nil {
			return nil, err
		}
		msgs := b.Messages()
		if builder == "consolidation.reask" {
			first := get(a, "first_reply")
			_, err := ValidateReply(first)
			var verr *pyerrors.ValidationError
			if !errors.As(err, &verr) {
				t.Fatalf("first reply accepted or not a validation error: %v", err)
			}
			if msgs, err = ReaskMessages(msgs, first, verr); err != nil {
				return nil, err
			}
		}
		return messagesJSON(t, msgs), nil
	}
	t.Fatalf("unknown builder %s", builder)
	return nil, nil
}

func errorClass(err error) string {
	var fe *pyfmt.Error
	if errors.As(err, &fe) {
		return fe.Class
	}
	return fmt.Sprintf("%T", err)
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
		if !strings.HasPrefix(builder, "consolidation.") {
			continue
		}
		id := get(c, "id").(string)
		want, err := os.ReadFile(filepath.Join(goldenDir, "golden", id+".out"))
		if err != nil {
			t.Fatal(err)
		}
		counts[builder]++
		expectErr, _ := get(c, "expect_error").(string)
		t.Run(id, func(t *testing.T) {
			got, err := render(t, builder, get(c, "args").(*pyjson.OrderedMap))
			if expectErr != "" {
				if err == nil || errorClass(err) != expectErr {
					t.Fatalf("error %v (%s), want %s", err, errorClass(err), expectErr)
				}
				if w := fmt.Sprintf(`{"error_class":"%s"}`, expectErr); string(want) != w {
					t.Fatalf("golden %s, want %s", want, w)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if !bytes.Equal(got, want) {
				t.Errorf("mismatch\n%s", firstDiff(want, got))
			}
		})
	}
	if err := sc.Err(); err != nil {
		t.Fatal(err)
	}
	for _, b := range []string{"consolidation.system", "consolidation.input", "consolidation.batch", "consolidation.reask",
		"consolidation.dedup", "consolidation.prompt_time"} {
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
