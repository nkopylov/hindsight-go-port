package handlers

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"github.com/nkopylov/hindsight-go-port/internal/httpapi/apiresp"
	"github.com/nkopylov/hindsight-go-port/internal/prompts/preview"
	"github.com/nkopylov/hindsight-go-port/internal/pyjson"
)

// TestPreviewResponseGolden feeds every 200 preview the reference captured (tools/previewcapture)
// through previewResponse and requires the reference's response bytes.
func TestPreviewResponseGolden(t *testing.T) {
	files, err := filepath.Glob("../../../testdata/golden/preview/*/*.json")
	if err != nil || len(files) < 50 {
		t.Fatalf("%d golden files (%v)", len(files), err)
	}
	n := 0
	for _, f := range files {
		data, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		var c struct {
			Status   int             `json:"status"`
			Response json.RawMessage `json:"response"`
		}
		if err := json.Unmarshal(data, &c); err != nil {
			t.Fatal(err)
		}
		if c.Status != 200 {
			continue
		}
		var want bytes.Buffer
		if err := json.Compact(&want, c.Response); err != nil {
			t.Fatal(err)
		}
		p, err := previewFrom(c.Response)
		if err != nil {
			t.Fatalf("%s: %v", f, err)
		}
		got, err := apiresp.Marshal(previewResponse(p))
		if err != nil {
			t.Fatal(err)
		}
		if !bytes.Equal(got, want.Bytes()) {
			t.Errorf("%s:\n go  %.300s\n ref %.300s", filepath.Base(f), got, want.Bytes())
		}
		n++
	}
	t.Logf("%d responses byte-equal", n)
}

func previewFrom(raw json.RawMessage) (*preview.Preview, error) {
	var r apiresp.PromptPreviewResponse
	if err := json.Unmarshal(raw, &r); err != nil {
		return nil, err
	}
	p := &preview.Preview{Strategy: r.Strategy, Strategies: r.Strategies, SkippedReason: r.SkippedReason}
	for _, m := range r.Messages {
		pm := preview.Message{Role: m.Role}
		for _, b := range m.Blocks {
			pb := preview.Block{Text: b.Text, Source: b.Source, Field: b.Field, Section: b.Section, Heading: b.Heading,
				Active: b.Active, Value: b.Value, Kind: b.Kind, Editable: b.Editable}
			if b.Choices != nil {
				pb.Choices = *b.Choices
			}
			pm.Blocks = append(pm.Blocks, pb)
		}
		p.Messages = append(p.Messages, pm)
	}
	for _, s := range r.RunSettings {
		p.RunSettings = append(p.RunSettings, preview.RunSetting{Field: s.Field, Value: s.Value, Kind: s.Kind, Editable: s.Editable})
	}
	var outer struct {
		ResponseSchema json.RawMessage `json:"response_schema"`
	}
	if err := json.Unmarshal(raw, &outer); err != nil {
		return nil, err
	}
	if s := string(outer.ResponseSchema); s != "" && s != "null" {
		v, err := pyjson.LoadsString(s)
		if err != nil {
			return nil, err
		}
		p.ResponseSchema = v.(*pyjson.OrderedMap)
	}
	return p, nil
}
