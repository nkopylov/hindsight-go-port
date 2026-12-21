package consolidation

import (
	"encoding/json"
	"errors"
	"maps"
	"os"
	"slices"
	"strings"
	"testing"

	"github.com/nkopylov/hindsight-go-port/internal/pyjson"
	"github.com/nkopylov/hindsight-go-port/internal/worker/pyerrors"
)

func TestPydanticTableMatchesSnapshot(t *testing.T) {
	raw, err := os.ReadFile("../../../testdata/errors/pydantic_consolidation.json")
	if err != nil {
		t.Fatal(err)
	}
	var snap struct {
		Pydantic string            `json:"pydantic"`
		Model    string            `json:"model"`
		Messages map[string]string `json:"messages"`
	}
	if err := json.Unmarshal(raw, &snap); err != nil {
		t.Fatal(err)
	}
	if snap.Pydantic != "2.14.4" || snap.Model != ResponseModelTitle {
		t.Fatalf("snapshot of pydantic %s model %s", snap.Pydantic, snap.Model)
	}
	want := maps.Clone(pydanticMessages)
	for _, title := range []string{ResponseModelTitle, deleteModelTitle} {
		want["model_type:"+title] = "Input should be a valid dictionary or instance of " + title
	}
	if !maps.Equal(want, snap.Messages) {
		t.Fatalf("Go table %v\nsnapshot %v", want, snap.Messages)
	}
}

func validate(t *testing.T, text string) (*pyjson.OrderedMap, error) {
	t.Helper()
	v, err := pyjson.LoadsString(text)
	if err != nil {
		t.Fatal(err)
	}
	resp, err := ValidateReply(v)
	if err != nil {
		return nil, err
	}
	b, _ := json.Marshal(resp)
	out, _ := pyjson.Loads(b)
	return out.(*pyjson.OrderedMap), nil
}

func TestValidateReplyDropsInvalidEntries(t *testing.T) {
	got, err := validate(t, `{"facts": [{"fact_id": 5}, {"fact_id": "F9", "existing": [{"effect": "x"},
		{"observation_id": "O1", "text": null}, 7], "new": ["a", " ", null, 0, "b\u0001"]}], "extra": 1}`)
	if err != nil {
		t.Fatal(err)
	}
	s, _ := pyjson.Dumps(got, pyjson.Options{})
	want := `{"facts": [{"fact_id": "F9", "about": "", "kind": "", "existing": [{"observation_id": "O1", "observation_about": "", "effect": "", "observation_text": "", "text": ""}], "adds": "", "new": ["a", "b"], "same_as_fact": null}], "deletes": []}`
	if s != want {
		t.Fatalf("got  %s\nwant %s", s, want)
	}
}

func TestValidateReplyErrors(t *testing.T) {
	for _, c := range []struct{ reply, want string }{
		{`[]`, "- (top level): Input should be a valid dictionary or instance of _Constrained"},
		{`{"facts": "x", "deletes": null}`, "- facts: Input should be a valid list\n- deletes: Input should be a valid list"},
		{`{"deletes": [{"id": 5}, {"observation_id": null, "id": "x"}, 3, {}]}`,
			"- deletes.0.id: Input should be a valid string\n- deletes.1.observation_id: Input should be a valid string\n" +
				"- deletes.2: Input should be a valid dictionary or instance of _DeleteAction\n- deletes.3.observation_id: Field required"},
	} {
		_, err := validate(t, c.reply)
		var ve *pyerrors.ValidationError
		if !errors.As(err, &ve) {
			t.Fatalf("%s: %v", c.reply, err)
		}
		corr, err := ReaskCorrection(WhySchema, SchemaErrorLines(ve))
		if err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(corr, "schema:\n"+c.want+"\nAnswer again") {
			t.Errorf("%s: correction %q", c.reply, corr)
		}
	}
}

func TestReaskListsTenErrors(t *testing.T) {
	_, err := validate(t, `{"deletes": [1,2,3,4,5,6,7,8,9,10,11,12]}`)
	var ve *pyerrors.ValidationError
	if !errors.As(err, &ve) || len(ve.Errors) != 12 {
		t.Fatalf("err %v", err)
	}
	corr, _ := ReaskCorrection(WhySchema, SchemaErrorLines(ve))
	if n := strings.Count(corr, "\n- "); n != 10 || !strings.Contains(corr, "deletes.9:") || strings.Contains(corr, "deletes.10:") {
		t.Fatalf("correction %q", corr)
	}
}

func TestValidateReplyDropsNonStringText(t *testing.T) {
	for reply, want := range map[string]string{
		`{"facts": [{"fact_id": "F1", "new": ["ok"]}, {"fact_id": "F2", "new": [{"text": "x"}]}]}`:                                                    "F1:ok:",
		`{"facts": [{"fact_id": "F1", "new": ["ok", 5]}, {"fact_id": "F2", "new": ["fine", "", null]}]}`:                                              "F2:fine:",
		`{"facts": [{"fact_id": "F1", "new": ["ok"], "existing": [{"observation_id": "O1", "text": ["a"]}, {"observation_id": "O2", "text": "b"}]}]}`: "F1:ok:O2",
	} {
		v, err := pyjson.LoadsString(reply)
		if err != nil {
			t.Fatal(err)
		}
		got, err := ValidateReply(v)
		if err != nil {
			t.Errorf("%s: %v", reply, err)
			continue
		}
		var parts []string
		for _, f := range got.Facts {
			var changed []string
			for _, c := range f.Existing {
				changed = append(changed, c.ObservationID)
			}
			parts = append(parts, f.FactID+":"+strings.Join(f.New, ",")+":"+strings.Join(changed, ","))
		}
		if s := strings.Join(parts, " "); s != want {
			t.Errorf("%s: kept %q, want %q", reply, s, want)
		}
	}
}

func TestBuildBatchAliases(t *testing.T) {
	b, err := BuildBatch(BatchInput{
		Memories: []Memory{{ID: "late", Text: "b", Times: Times{MentionedAt: "2026-03-06T00:00:00+00:00"}},
			{ID: "none", Text: "a"}, {ID: "early", Text: "c", Times: Times{MentionedAt: "2026-03-05T00:00:00+00:00"}}},
		Observations:    []Observation{{ID: "o", Text: "t"}},
		MaxObservations: -1,
	})
	if err != nil {
		t.Fatal(err)
	}
	var order []string
	for _, m := range b.Ordered {
		order = append(order, m.ID)
	}
	if !slices.Equal(order, []string{"none", "early", "late"}) || !slices.Equal(b.FactIDs, []string{"F1", "F2", "F3"}) {
		t.Fatalf("order %v ids %v", order, b.FactIDs)
	}
	if b.RealID["F3"] != "late" || b.RealID["O1"] != "o" || b.FactTime["late"] == nil || b.FactTime["late"].Day != 6 {
		t.Fatalf("real ids %v times %v", b.RealID, b.FactTime)
	}
}
