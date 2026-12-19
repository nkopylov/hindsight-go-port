// Package text2date is a Go port of the text2date 0.1.3 library (MIT, Vectorize AI): a byte-level
// encoder-decoder model (hs-date-1) that writes a meaning code for a question, and the calendar
// code that turns it into date ranges. Recall uses it as its default query analyzer.
package text2date

import (
	_ "embed"
	"encoding/json"
	"fmt"
	"os"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
)

// DefaultMinConfidence is runtime.MIN_CONFIDENCE without TEXT2DATE_MIN_CONFIDENCE.
const DefaultMinConfidence = 0.5

//go:embed weights/model.safetensors
var weights []byte

//go:embed southern.json
var southernJSON []byte

var southern = func() map[string]bool {
	var names []string
	if err := json.Unmarshal(southernJSON, &names); err != nil {
		panic(err)
	}
	m := make(map[string]bool, len(names))
	for _, n := range names {
		m[n] = true
	}
	return m
}()

// isSouthern is resolve._is_southern: whether the zone's main city is south of the equator.
func isSouthern(tz string) bool { return southern[tz] }

// Default is the parser on the weights shipped with text2date 0.1.3, loaded once.
var Default = sync.OnceValues(func() (*Parser, error) { return NewParser(weights) })

// MinConfidence is runtime.MIN_CONFIDENCE: TEXT2DATE_MIN_CONFIDENCE as a float, else 0.5.
func MinConfidence() (float64, error) {
	raw, ok := os.LookupEnv("TEXT2DATE_MIN_CONFIDENCE")
	if !ok {
		return DefaultMinConfidence, nil
	}
	v, err := strconv.ParseFloat(strings.TrimSpace(raw), 64)
	if err != nil {
		return 0, fmt.Errorf("TEXT2DATE_MIN_CONFIDENCE=%q: not a number", raw)
	}
	return v, nil
}

// Parse is Parser.parse: the date ranges in text, read on the calendar day of anchor in tz, each
// once, in the order the text names them. A code whose lowest token probability is under
// minConfidence counts as no date. An unknown tz is an error.
func (p *Parser) Parse(text string, anchor time.Time, tz string, minConfidence float64) ([]DateRange, error) {
	loc, err := loadZone(tz)
	if err != nil {
		return nil, err
	}
	y := anchor.In(loc).Year()
	if y < 1 || y > 9999 {
		return nil, fmt.Errorf("text2date: anchor year %d out of range", y)
	}
	today, south := FromTime(anchor.In(loc)), isSouthern(tz)
	var out []DateRange
	for _, part := range Chunks(string(utf8Replace(text))) {
		code, confidence, ok := p.safeCode(part)
		if !ok || code == "none" || confidence < minConfidence {
			continue
		}
		for _, r := range resolveOn(code, today, south) {
			if !slices.Contains(out, r) {
				out = append(out, r)
			}
		}
	}
	return out, nil
}

// safeCode is Code where a panic counts as no answer, as Parser.parse skips a model exception.
func (p *Parser) safeCode(text string) (code string, confidence float64, ok bool) {
	defer func() {
		if recover() != nil {
			ok = false
		}
	}()
	code, confidence = p.Code(text)
	return code, confidence, true
}
