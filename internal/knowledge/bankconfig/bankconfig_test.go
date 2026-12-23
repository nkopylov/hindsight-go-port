package bankconfig

import (
	"errors"
	"reflect"
	"strings"
	"testing"

	"github.com/nkopylov/hindsight-go-port/internal/config"
	"github.com/nkopylov/hindsight-go-port/internal/knowledge/kb"
	"github.com/nkopylov/hindsight-go-port/internal/pyjson"
	"github.com/nkopylov/hindsight-go-port/internal/worker/pyerrors"
)

func static(t testing.TB, env map[string]string) *config.StaticConfig {
	t.Helper()
	environ := []string{"HINDSIGHT_API_LLM_API_KEY=k"}
	for k, v := range env {
		environ = append(environ, k+"="+v)
	}
	cfg, err := config.Load(environ)
	if err != nil {
		t.Fatal(err)
	}
	return &cfg.Static
}

func updates(t testing.TB, text string) *pyjson.OrderedMap {
	t.Helper()
	v, err := pyjson.LoadsString(text)
	if err != nil {
		t.Fatal(err)
	}
	return v.(*pyjson.OrderedMap)
}

func TestOverridesMergeAndClear(t *testing.T) {
	s := static(t, nil)
	var o Overrides
	for _, step := range [][2]string{
		{`{"text_passage_tokens": 32}`, `{"kb_text_passage_tokens": 32}`},
		{`{"pdf_bands": true, "disabled_media_types": ["video", "audio", "video"]}`, `{"kb_text_passage_tokens": 32, "kb_pdf_bands": true, "kb_disabled_media_types": ["audio", "video"]}`},
		{`{"pdf_bands": null, "disabled_media_types": null}`, `{"kb_text_passage_tokens": 32}`},
	} {
		var err error
		if o, err = Validate(s, o, updates(t, step[0])); err != nil {
			t.Fatal(err)
		}
		if got, _ := pyjson.Dumps(ToStored(o), pyjson.Options{}); got != step[1] {
			t.Errorf("%s: stored %s, want %s", step[0], got, step[1])
		}
	}
	if got := Resolve(s, o).TextPassageTokens; got != 32 {
		t.Error(got)
	}
}

func TestRefusedUpdates(t *testing.T) {
	s := static(t, map[string]string{"HINDSIGHT_API_KB_MAX_PDF_PAGES": "10"})
	for in, want := range map[string]string{
		`{"nope": 1, "kb_x": 2}`:                 "not per-bank knowledge settings: kb_x, nope (a bank may set: " + strings.Join(Fields, ", ") + ")",
		`{"text_passage_tokens": 5}`:             "text_passage_tokens: Input should be greater than or equal to 16",
		`{"text_passage_tokens": "32"}`:          "text_passage_tokens: Input should be a valid integer",
		`{"image_tokens": true, "pdf_bands": 1}`: "pdf_bands: Input should be a valid boolean; image_tokens: Input should be a valid integer",
		`{"disabled_media_types": ["pictures"]}`: "disabled_media_types.0: Input should be 'document', 'image', 'audio', 'video' or 'text'",
		`{"max_pdf_pages": 11}`:                  "max_pdf_pages: may not exceed the server's limit of 10",
		`{"video_window_seconds": 9}`:            "media_overlap_seconds (5) may be at most half the audio and video windows (60s, 9s)",
	} {
		if _, err := Validate(s, Overrides{}, updates(t, in)); err == nil || err.Error() != want {
			t.Errorf("%s: %v\nwant %s", in, err, want)
		}
	}
}

func TestTheServerNarrowsWhatABankStored(t *testing.T) {
	s := static(t, map[string]string{"HINDSIGHT_API_KB_MAX_PDF_PAGES": "10", "HINDSIGHT_API_KB_DISABLED_MEDIA_TYPES": "video"})
	o, err := Stored([]byte(`{"kb_max_pdf_pages": 50, "kb_disabled_media_types": ["audio"], "kb_gone": 1, "recall_budget": "x"}`))
	if err != nil {
		t.Fatal(err)
	}
	got := Resolve(s, o)
	if got.MaxPDFPages != 10 || !reflect.DeepEqual(got.DisabledMediaTypes, []kb.MediaType{"audio", "video"}) {
		t.Errorf("%+v", got)
	}
	var ve *pyerrors.ValidationError
	if _, err := Stored([]byte(`{"kb_max_pdf_pages": 0}`)); !errors.As(err, &ve) || ve.Title != "KnowledgeBankOverrides" {
		t.Error(err)
	}
}
