package preview

import (
	"regexp"
	"slices"
	"strings"
	"unicode/utf8"

	"github.com/nkopylov/hindsight-go-port/internal/pyfmt"
)

var (
	headingRE  = regexp.MustCompile(`(?m)^(?:═+[\t\n\v\f\r \x{1c}-\x{1f}\x{85}\x{a0}\x{1680}\x{2000}-\x{200a}\x{2028}\x{2029}\x{202f}\x{205f}\x{3000}]*\n([^\n═][^\n]*)\n═+[\t\n\v\f\r \x{1c}-\x{1f}\x{85}\x{a0}\x{1680}\x{2000}-\x{200a}\x{2028}\x{2029}\x{202f}\x{205f}\x{3000}]*|#{2,3} +([^\n]+))$`)
	headingCut = regexp.MustCompile(`[\t\n\v\f\r \x{1c}-\x{1f}\x{85}\x{a0}\x{1680}\x{2000}-\x{200a}\x{2028}\x{2029}\x{202f}\x{205f}\x{3000}][-–(]`)
)

// Setting is a block a setting produces, inactive when it contributes no text.
func Setting(field, text string, value *string, kind string, choices []string) Block {
	return Block{Text: text, Source: "config", Field: field, Active: text != "", Value: value, Kind: kind, Choices: choices}
}

type match struct {
	start, end int
	piece      Block
}

type anchored struct {
	anchor int
	piece  Block
}

// Partition cuts text into one block per piece found in it, the gaps kept as built-in blocks; a
// piece without text that names a setting is listed, inactive, after the last piece found before it.
func Partition(text string, pieces []Block) []Block {
	var matches []match
	var pending []anchored
	cursor := 0
	for _, p := range pieces {
		if p.Text == "" {
			if p.Field != "" || p.Section != "" {
				pending = append(pending, anchored{len(matches), p})
			}
			continue
		}
		idx := strings.Index(text[cursor:], p.Text)
		if idx >= 0 {
			idx += cursor
		} else {
			idx = strings.Index(text, p.Text)
			if idx == -1 || slices.ContainsFunc(matches, func(m match) bool { return idx < m.end && m.start < idx+len(p.Text) }) {
				continue
			}
		}
		matches = append(matches, match{idx, idx + len(p.Text), p})
		cursor = idx + len(p.Text)
	}
	var blocks []Block
	addGap := func(gap string) {
		if gap == "" {
			return
		}
		if pyfmt.Strip(gap) == "" && len(blocks) > 0 {
			blocks[len(blocks)-1].Text += gap
			return
		}
		blocks = append(blocks, Block{Text: gap, Source: "builtin", Heading: Heading(gap), Active: true, Kind: "text"})
	}
	slices.SortStableFunc(matches, func(a, b match) int { return a.start - b.start })
	cursor = 0
	for i, m := range matches {
		addGap(text[cursor:m.start])
		blocks = append(blocks, m.piece)
		cursor = m.end
		for _, p := range pending {
			if p.anchor == i+1 {
				blocks = append(blocks, p.piece)
			}
		}
	}
	addGap(text[cursor:])
	var out []Block
	for _, p := range pending {
		if p.anchor == 0 {
			out = append(out, p.piece)
		}
	}
	return append(out, blocks...)
}

// Heading is the section heading a block of prompt text carries, cut at the first dash or
// bracket and capitalized, or "".
func Heading(text string) string {
	sm := headingRE.FindStringSubmatch(text)
	if sm == nil {
		return ""
	}
	raw := sm[1]
	if raw == "" {
		raw = sm[2]
	}
	h := pyfmt.Strip(raw)
	if loc := headingCut.FindStringIndex(h); loc != nil {
		h = h[:loc[0]]
	}
	h = pyfmt.Strip(h)
	if h == "" {
		return ""
	}
	_, n := utf8.DecodeRuneInString(h)
	return pyfmt.Upper(h[:n]) + pyfmt.Lower(h[n:])
}
