// Package bankconfig is a knowledge bank's own ingest settings (hindsight_api/knowledge/bank_config.py). They are kept
// in banks.config under the name of the server's setting, kb_<field>.
package bankconfig

import (
	"fmt"
	"math"
	"math/big"
	"slices"
	"strings"

	"github.com/nkopylov/hindsight-go-port/internal/config"
	"github.com/nkopylov/hindsight-go-port/internal/httpapi/apiresp"
	"github.com/nkopylov/hindsight-go-port/internal/knowledge/kb"
	"github.com/nkopylov/hindsight-go-port/internal/pyjson"
	"github.com/nkopylov/hindsight-go-port/internal/pyval"
	"github.com/nkopylov/hindsight-go-port/internal/worker/pyerrors"
)

// StoredPrefix is put before a field's name in banks.config.
const StoredPrefix = "kb_"

// Overrides is what a bank sets itself; a nil field follows the server.
type Overrides = apiresp.KnowledgeBankOverrides

type intField struct {
	name     string
	min, max int64 // max 0 is none
	own      func(*Overrides) **int
	setting  func(*kb.Settings) *int
	limit    bool // the server's value is the most a bank may set
}

const (
	bandsField    = "pdf_bands"
	disabledField = "disabled_media_types"
)

// Fields are the settings a bank may override, in the order of the original's model.
var Fields = []string{"text_passage_tokens", "pdf_page_pixels", bandsField, "image_tokens", "audio_window_seconds", "video_window_seconds",
	"media_overlap_seconds", "max_media_seconds", "max_pdf_pages", disabledField}

var intFields = []intField{
	{"text_passage_tokens", 16, 8192, func(o *Overrides) **int { return &o.TextPassageTokens }, func(s *kb.Settings) *int { return &s.TextPassageTokens }, false},
	{"pdf_page_pixels", 256, 8192, func(o *Overrides) **int { return &o.PdfPagePixels }, func(s *kb.Settings) *int { return &s.PDFPagePixels }, false},
	{"image_tokens", 70, 1120, func(o *Overrides) **int { return &o.ImageTokens }, func(s *kb.Settings) *int { return &s.ImageTokens }, false},
	{"audio_window_seconds", 1, 3600, func(o *Overrides) **int { return &o.AudioWindowSeconds }, func(s *kb.Settings) *int { return &s.AudioWindowSeconds }, false},
	{"video_window_seconds", 1, 3600, func(o *Overrides) **int { return &o.VideoWindowSeconds }, func(s *kb.Settings) *int { return &s.VideoWindowSeconds }, false},
	{"media_overlap_seconds", 0, 3599, func(o *Overrides) **int { return &o.MediaOverlapSeconds }, func(s *kb.Settings) *int { return &s.MediaOverlapSeconds }, false},
	{"max_media_seconds", 1, 0, func(o *Overrides) **int { return &o.MaxMediaSeconds }, func(s *kb.Settings) *int { return &s.MaxMediaSeconds }, true},
	{"max_pdf_pages", 1, 0, func(o *Overrides) **int { return &o.MaxPdfPages }, func(s *kb.Settings) *int { return &s.MaxPDFPages }, true},
}

var mediaTypes = []string{"document", "image", "audio", "video", "text"}

// ServerSettings are the settings of a bank without overrides.
func ServerSettings(s *config.StaticConfig) kb.Settings {
	out := kb.Settings{
		TextPassageTokens: s.KBTextPassageTokens, PDFPagePixels: s.KBPdfPagePixels, PDFBands: s.KBPdfBands, ImageTokens: s.KBImageTokens,
		AudioWindowSeconds: s.KBAudioWindowSeconds, VideoWindowSeconds: s.KBVideoWindowSeconds, MediaOverlapSeconds: s.KBMediaOverlapSeconds,
		MaxMediaSeconds: s.KBMaxMediaSeconds, MaxPDFPages: s.KBMaxPdfPages, DisabledMediaTypes: []kb.MediaType{},
	}
	for _, t := range s.KBDisabledMediaTypes {
		out.DisabledMediaTypes = append(out.DisabledMediaTypes, kb.MediaType(t))
	}
	return out
}

// Resolve is the settings a bank splits its files with. The server's limits and disabled media types stay in force
// whatever the bank stored.
func Resolve(s *config.StaticConfig, o Overrides) kb.Settings {
	out := ServerSettings(s)
	for _, f := range intFields {
		if v := *f.own(&o); v != nil {
			at := f.setting(&out)
			if f.limit {
				*at = min(*v, *at)
			} else {
				*at = *v
			}
		}
	}
	if o.PdfBands != nil {
		out.PDFBands = *o.PdfBands
	}
	if o.DisabledMediaTypes != nil {
		for _, t := range *o.DisabledMediaTypes {
			out.DisabledMediaTypes = append(out.DisabledMediaTypes, kb.MediaType(t))
		}
		slices.Sort(out.DisabledMediaTypes)
		out.DisabledMediaTypes = slices.Compact(out.DisabledMediaTypes)
	}
	return out
}

// Stored reads a bank's overrides from banks.config, nil for NULL. A value the model refuses is a
// *pyerrors.ValidationError.
func Stored(raw []byte) (Overrides, error) {
	if raw == nil {
		return Overrides{}, nil
	}
	v, err := pyjson.Loads(raw)
	if err != nil {
		return Overrides{}, err
	}
	if !pyval.Truthy(v) {
		return Overrides{}, nil
	}
	all, ok := v.(*pyjson.OrderedMap)
	if !ok {
		return Overrides{}, &pyerrors.Error{Class: "AttributeError", Msg: fmt.Sprintf("'%s' object has no attribute 'get'", pyval.TypeName(v))}
	}
	mine := pyjson.NewOrderedMap()
	for _, name := range Fields {
		if v, _ := all.Get(StoredPrefix + name); v != nil {
			mine.Set(name, v)
		}
	}
	o, errs := parse(mine)
	if len(errs) > 0 {
		return Overrides{}, &pyerrors.ValidationError{Title: "KnowledgeBankOverrides", Errors: errs}
	}
	return o, nil
}

// Validate is the bank's overrides once updates apply; a null clears one. An error is a ValueError with the text for
// the caller.
func Validate(s *config.StaticConfig, current Overrides, updates *pyjson.OrderedMap) (Overrides, error) {
	unknown := slices.DeleteFunc(updates.Keys(), func(k string) bool { return slices.Contains(Fields, k) })
	if len(unknown) > 0 {
		slices.Sort(unknown)
		return Overrides{}, valueError("not per-bank knowledge settings: %s (a bank may set: %s)", strings.Join(unknown, ", "), strings.Join(Fields, ", "))
	}
	merged := dump(current, "")
	for k, v := range updates.All() {
		merged.Set(k, v)
	}
	o, errs := parse(merged)
	if len(errs) > 0 {
		lines := make([]string, len(errs))
		for i, e := range errs {
			loc := make([]string, len(e.Loc))
			for j, p := range e.Loc {
				loc[j] = fmt.Sprint(p)
			}
			lines[i] = strings.Join(loc, ".") + ": " + e.Msg
		}
		return Overrides{}, valueError("%s", strings.Join(lines, "; "))
	}
	server := ServerSettings(s)
	for _, f := range intFields {
		if v, most := *f.own(&o), *f.setting(&server); f.limit && v != nil && *v > most {
			return Overrides{}, valueError("%s: may not exceed the server's limit of %d", f.name, most)
		}
	}
	set := Resolve(s, o)
	setsMedia := o.AudioWindowSeconds != nil || o.VideoWindowSeconds != nil || o.MediaOverlapSeconds != nil
	if setsMedia && set.MediaOverlapSeconds > min(set.AudioWindowSeconds, set.VideoWindowSeconds)>>1 {
		return Overrides{}, valueError("media_overlap_seconds (%d) may be at most half the audio and video windows (%ds, %ds)",
			set.MediaOverlapSeconds, set.AudioWindowSeconds, set.VideoWindowSeconds)
	}
	return o, nil
}

// ToStored is the part of banks.config that holds o; the caller first removes every StoredPrefix + Fields key.
func ToStored(o Overrides) *pyjson.OrderedMap { return dump(o, StoredPrefix) }

func dump(o Overrides, prefix string) *pyjson.OrderedMap {
	m := pyjson.NewOrderedMap()
	for _, name := range Fields {
		switch name {
		case bandsField:
			if o.PdfBands != nil {
				m.Set(prefix+name, *o.PdfBands)
			}
		case disabledField:
			if o.DisabledMediaTypes != nil {
				l := make([]any, len(*o.DisabledMediaTypes))
				for i, t := range *o.DisabledMediaTypes {
					l[i] = t
				}
				m.Set(prefix+name, l)
			}
		default:
			if v := *field(name).own(&o); v != nil {
				m.Set(prefix+name, int64(*v))
			}
		}
	}
	return m
}

func field(name string) intField {
	return intFields[slices.IndexFunc(intFields, func(f intField) bool { return f.name == name })]
}

// parse is KnowledgeBankOverrides.model_validate, strict; a null is not set.
func parse(m *pyjson.OrderedMap) (o Overrides, errs []pyerrors.LineError) {
	for _, name := range Fields {
		v, _ := m.Get(name)
		if v == nil {
			continue
		}
		fail := func(typ, msg string, input any, loc ...any) {
			errs = append(errs, pyerrors.LineError{Loc: append([]any{name}, loc...), Type: typ, Msg: msg, Input: pyval.ToFmt(input)})
		}
		switch name {
		case bandsField:
			b, ok := v.(bool)
			if !ok {
				fail("bool_type", "Input should be a valid boolean", v)
				continue
			}
			o.PdfBands = &b
		case disabledField:
			l, ok := v.([]any)
			if !ok {
				fail("list_type", "Input should be a valid list", v)
				continue
			}
			types := []string{}
			for i, e := range l {
				t, _ := e.(string)
				if !slices.Contains(mediaTypes, t) {
					fail("literal_error", "Input should be 'document', 'image', 'audio', 'video' or 'text'", e, i)
					continue
				}
				types = append(types, t)
			}
			slices.Sort(types)
			types = slices.Compact(types)
			o.DisabledMediaTypes = &types
		default:
			f := field(name)
			n, ok := integer(v)
			switch {
			case !ok:
				fail("int_type", "Input should be a valid integer", v)
			case n < f.min:
				fail("greater_than_equal", fmt.Sprintf("Input should be greater than or equal to %d", f.min), v)
			case f.max != 0 && n > f.max:
				fail("less_than_equal", fmt.Sprintf("Input should be less than or equal to %d", f.max), v)
			default:
				i := int(n)
				*f.own(&o) = &i
			}
		}
	}
	return o, errs
}

// integer clamps a number beyond int64, which is out of every range.
func integer(v any) (int64, bool) {
	switch n := v.(type) {
	case int64:
		return n, true
	case *big.Int:
		if n.Sign() < 0 {
			return math.MinInt64, true
		}
		return math.MaxInt64, true
	}
	return 0, false
}

func valueError(format string, args ...any) error {
	return &pyerrors.Error{Class: "ValueError", Msg: fmt.Sprintf(format, args...)}
}
