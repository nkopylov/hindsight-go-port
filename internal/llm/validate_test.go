package llm_test

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/nkopylov/hindsight-go-port/internal/consolidation/core"
	"github.com/nkopylov/hindsight-go-port/internal/llm"
	cprompts "github.com/nkopylov/hindsight-go-port/internal/prompts/consolidation"
	"github.com/nkopylov/hindsight-go-port/internal/pyjson"
	"github.com/nkopylov/hindsight-go-port/internal/worker/pyerrors"
)

// replyModel is test_validate_reply.py's _Reply: text: str = "", items: list[int] = [].
type replyModel struct{}

type reply struct {
	Text  string
	Items []any
}

func (replyModel) Validate(v any) (any, error) {
	m, ok := v.(*pyjson.OrderedMap)
	if !ok {
		return nil, &pyerrors.ValidationError{Title: "_Reply", Errors: []pyerrors.LineError{{Type: "model_type", Input: v}}}
	}
	var out reply
	var errs []pyerrors.LineError
	if x, ok := m.Get("text"); ok {
		if out.Text, ok = x.(string); !ok {
			errs = append(errs, pyerrors.LineError{Loc: []any{"text"}, Type: "string_type", Input: x})
		}
	}
	if x, ok := m.Get("items"); ok {
		if out.Items, ok = x.([]any); !ok {
			errs = append(errs, pyerrors.LineError{Loc: []any{"items"}, Type: "list_type", Input: x})
		}
	}
	if errs != nil {
		return nil, &pyerrors.ValidationError{Title: "_Reply", Errors: errs}
	}
	return out, nil
}

type batchModel struct{}

func (batchModel) Validate(v any) (any, error) { return cprompts.ValidateReply(v) }

func decoded(t *testing.T, s string) any {
	t.Helper()
	v, err := pyjson.LoadsString(s)
	if err != nil {
		t.Fatal(err)
	}
	return v
}

// test_validate_reply.py: an array or object field the model sent as a JSON string is decoded,
// a real string field never is, and the caller's reply is left as it was.
func TestValidateReply(t *testing.T) {
	r, err := llm.ValidateReply(batchModel{}, decoded(t,
		`{"facts": "[{\"fact_id\":\"F1\",\"about\":\"Eli\",\"new\":[\"Eli lives in Osaka.\"]}],\"deletes\":[{\"observation_id\":\"O2\"}]}"}`))
	if err != nil {
		t.Fatal(err)
	}
	batch := r.(*core.FactBatchResponse)
	if len(batch.Facts) != 1 || batch.Facts[0].FactID != "F1" || len(batch.Facts[0].New) != 1 || batch.Facts[0].New[0] != "Eli lives in Osaka." {
		t.Errorf("facts %+v", batch.Facts)
	}
	if len(batch.Deletes) != 1 || batch.Deletes[0].ObservationID != "O2" {
		t.Errorf("deletes %+v", batch.Deletes)
	}

	for _, in := range []string{`{"items": "[1, 2]\n\n"}`, `{"items": "[1, 2]}"}`} {
		r, err := llm.ValidateReply(replyModel{}, decoded(t, in))
		if err != nil || dumps(t, r.(reply).Items) != "[1, 2]" {
			t.Errorf("%s: %v %v", in, r, err)
		}
	}

	if r, err := llm.ValidateReply(replyModel{}, decoded(t, `{"text": "[1, 2]", "items": []}`)); err != nil || r.(reply).Text != "[1, 2]" {
		t.Errorf("real string field: %v %v", r, err)
	}

	if _, err := llm.ValidateReply(replyModel{}, decoded(t, `{"items": "one, two"}`)); llm.PyClassOf(err) != "ValidationError" {
		t.Errorf("not json: %v", err)
	}

	in := decoded(t, `{"items": "[1, 2]"}`)
	if _, err := llm.ValidateReply(replyModel{}, in); err != nil {
		t.Fatal(err)
	}
	if got := dumps(t, in); got != `{"items": "[1, 2]"}` {
		t.Errorf("caller's reply changed: %s", got)
	}
}

// test_no_provider_validates_a_structured_reply_on_its_own: the providers validate through
// openaicompat.Validated, which goes through ValidateReply.
func TestNoProviderValidatesOnItsOwn(t *testing.T) {
	for _, dir := range []string{"openaicompat", "anthropic", "gemini"} {
		files, err := filepath.Glob(filepath.Join(dir, "*.go"))
		if err != nil || len(files) == 0 {
			t.Fatalf("%s: %v", dir, err)
		}
		for _, f := range files {
			if strings.HasSuffix(f, "_test.go") {
				continue
			}
			src, err := os.ReadFile(f)
			if err != nil {
				t.Fatal(err)
			}
			if strings.Contains(string(src), ".Validate(") {
				t.Errorf("%s validates a reply without llm.ValidateReply", f)
			}
		}
	}
}
