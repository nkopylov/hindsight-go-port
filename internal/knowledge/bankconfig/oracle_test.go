//go:build oracle

package bankconfig

import (
	"context"
	"encoding/json"
	"fmt"
	"math/rand/v2"
	"reflect"
	"strings"
	"testing"

	"github.com/nkopylov/hindsight-go-port/internal/harness/oracle"
	"github.com/nkopylov/hindsight-go-port/internal/harness/oracle/oracletest"
	"github.com/nkopylov/hindsight-go-port/internal/pyjson"
	"github.com/nkopylov/hindsight-go-port/internal/worker/pyerrors"
)

func value(r *rand.Rand, name string) string {
	switch {
	case r.IntN(12) == 0:
		return "null"
	case r.IntN(8) == 0:
		return []string{`"5"`, `true`, `false`, `1.0`, `1e3`, `[]`, `{}`, `["text"]`, `{"a": [1, "x"]}`, `99999999999999999999`, `-99999999999999999999`, `""`, `9223372036854775807`, `2147483648`, `"ü\n'"`}[r.IntN(15)]
	case name == bandsField:
		return []string{"true", "false"}[r.IntN(2)]
	case name == disabledField:
		out := make([]string, r.IntN(5))
		for i := range out {
			out[i] = []string{`"document"`, `"image"`, `"audio"`, `"video"`, `"text"`, `"text"`, `"image"`, `"pictures"`, `5`, `null`}[r.IntN(8+2*r.IntN(2))]
		}
		return "[" + strings.Join(out, ", ") + "]"
	}
	return fmt.Sprint([]int{-1, 0, 1, 2, 4, 5, 9, 10, 11, 15, 16, 60, 69, 70, 256, 1120, 1121, 3599, 3600, 3601, 7200, 8192, 8193, 1 + r.IntN(100), 100 + r.IntN(3000)}[r.IntN(25)])
}

func dict(r *rand.Rand, prefix string) string {
	var out []string
	for range r.IntN(5) {
		name := Fields[r.IntN(len(Fields))]
		key := prefix + name
		if r.IntN(25) == 0 {
			key = []string{"nope", "kb_nope", "Größe", name, "kb_" + name, "recall_budget"}[r.IntN(6)]
		}
		out = append(out, fmt.Sprintf("%q: %s", key, value(r, name)))
	}
	return "{" + strings.Join(out, ", ") + "}"
}

type side struct {
	Error    []string       `json:"error"`
	Stored   string         `json:"stored"`
	Settings map[string]any `json:"settings"`
}

func TestOracleBankConfig(t *testing.T) {
	pool := oracletest.Pool(t, oracle.Options{Procs: 3})
	r := oracletest.Rand(t)
	envs := make([]map[string]string, 12)
	for i := range envs {
		e := map[string]string{"HINDSIGHT_API_LLM_API_KEY": "k"}
		for name, values := range map[string][]string{"MAX_PDF_PAGES": {"5", "300"}, "MAX_MEDIA_SECONDS": {"10", "3600"}, "AUDIO_WINDOW_SECONDS": {"8", "20"},
			"VIDEO_WINDOW_SECONDS": {"9"}, "MEDIA_OVERLAP_SECONDS": {"0", "10"}, "PDF_BANDS": {"true"}, "DISABLED_MEDIA_TYPES": {"video", "text, AUDIO"}} {
			if i > 0 && r.IntN(3) == 0 {
				e["HINDSIGHT_API_KB_"+name] = values[r.IntN(len(values))]
			}
		}
		envs[i] = e
	}
	var refused, wrong int
	for i := range oracletest.N() {
		env := envs[r.IntN(len(envs))]
		stored, ups := any(dict(r, StoredPrefix)), dict(r, "")
		if r.IntN(3) == 0 || strings.Contains(stored.(string), " 99999999999999999999") {
			stored = "{}" // a limit beyond int64 cannot be set, and the port reads one as int64's largest
		}
		if r.IntN(30) == 0 {
			stored = []any{nil, "null", "[]", "[1]", `"x"`, "5", "0", `""`}[r.IntN(8)]
		}
		raw, err := pool.Call(context.Background(), "knowledge.bank_config", map[string]any{"env": env, "stored": stored, "updates": ups})
		if err != nil {
			t.Fatalf("%v %v %v: %v", env, stored, ups, err)
		}
		var py map[string]side
		if err := json.Unmarshal(raw, &py); err != nil {
			t.Fatal(err)
		}
		s := static(t, env)
		show := func(o Overrides, err error) side {
			if err != nil {
				refused++
				return side{Error: []string{pyerrors.Class(err), pyerrors.Str(err)}}
			}
			text, _ := pyjson.Dumps(ToStored(o), pyjson.Options{EnsureASCII: true})
			set := Resolve(s, o)
			b, _ := json.Marshal(map[string]any{"text_passage_tokens": set.TextPassageTokens, "pdf_page_pixels": set.PDFPagePixels, "pdf_bands": set.PDFBands,
				"image_tokens": set.ImageTokens, "audio_window_seconds": set.AudioWindowSeconds, "video_window_seconds": set.VideoWindowSeconds,
				"media_overlap_seconds": set.MediaOverlapSeconds, "max_media_seconds": set.MaxMediaSeconds, "max_pdf_pages": set.MaxPDFPages,
				"disabled_media_types": set.DisabledMediaTypes})
			out := side{Stored: text}
			_ = json.Unmarshal(b, &out.Settings)
			return out
		}
		var text []byte
		if v, ok := stored.(string); ok {
			text = []byte(v)
		}
		got := map[string]side{}
		current, err := Stored(text)
		got["current"] = show(current, err)
		if err == nil {
			got["updated"] = show(Validate(s, current, updates(t, ups)))
		}
		if !reflect.DeepEqual(got, py) {
			t.Errorf("case %d env %v stored %v updates %s\npython %+v\ngo     %+v", i, env, stored, ups, py, got)
			if wrong++; wrong > 5 {
				t.FailNow()
			}
		}
	}
	t.Logf("%d cases, %d refusals, %d mismatches", oracletest.N(), refused, wrong)
}
