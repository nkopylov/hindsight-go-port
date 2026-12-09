package doc

import (
	"strings"
	"unicode/utf8"

	"github.com/nkopylov/hindsight-go-port/internal/pyfmt"
)

func blank(line string) bool { return pyfmt.Strip(line) == "" }

// NormalizeBlockText drops blank lines around a fragment and keeps its interior byte for byte.
func NormalizeBlockText(text string) string {
	lines := strings.Split(text, "\n")
	for len(lines) > 0 && blank(lines[0]) {
		lines = lines[1:]
	}
	for len(lines) > 0 && blank(lines[len(lines)-1]) {
		lines = lines[:len(lines)-1]
	}
	return strings.Join(lines, "\n")
}

// RenderSection is the heading line (when there is a heading) and the non-blank blocks,
// separated by blank lines.
func RenderSection(s Section) string {
	var parts []string
	if h := pyfmt.Strip(s.Heading); h != "" {
		parts = append(parts, strings.Repeat("#", max(s.Level, 0))+" "+h)
	}
	for _, b := range s.Blocks {
		if !blank(b.Text) {
			parts = append(parts, b.Text)
		}
	}
	return strings.Join(parts, "\n\n")
}

// RenderDocument joins the non-empty section renders with blank lines and ends with a newline;
// an empty document renders to "".
func RenderDocument(d Document) string {
	var parts []string
	for _, s := range d.Sections {
		if r := RenderSection(s); r != "" {
			parts = append(parts, r)
		}
	}
	if len(parts) == 0 {
		return ""
	}
	return strings.Join(parts, "\n\n") + "\n"
}

// fenceMarker is "```" or "~~~" when the line opens or closes a fence: optional whitespace, then
// three or more backticks or tildes.
func fenceMarker(line string) (string, bool) {
	rest := pyfmt.LStrip(line)
	if strings.HasPrefix(rest, "```") || strings.HasPrefix(rest, "~~~") {
		return rest[:3], true
	}
	return "", false
}

// atxHeading matches ^(#{1,6})\s+(.*\S)\s*$ on a line without line breaks.
func atxHeading(line string) (level int, text string, ok bool) {
	n := 0
	for n < len(line) && line[n] == '#' {
		n++
	}
	if n == 0 || n > 6 || n == len(line) {
		return 0, "", false
	}
	r, _ := utf8.DecodeRuneInString(line[n:])
	if !pyfmt.IsSpace(string(r)) {
		return 0, "", false
	}
	text = pyfmt.Strip(line[n:])
	if text == "" {
		return 0, "", false
	}
	return n, text, true
}

type fenceState struct{ open string }

// step reports whether line is a fence line, toggling the state.
func (f *fenceState) step(line string) bool {
	m, ok := fenceMarker(line)
	if !ok {
		return false
	}
	if f.open == "" {
		f.open = m
	} else if m == f.open {
		f.open = ""
	}
	return true
}

func splitIntoBlocks(lines []string, existing map[string]bool) []Block {
	blocks := []Block{}
	var current []string
	var fence fenceState
	flush := func() {
		text := NormalizeBlockText(strings.Join(current, "\n"))
		current = current[:0]
		if blank(text) {
			return
		}
		id := MakeBlockID(text, existing)
		existing[id] = true
		blocks = append(blocks, Block{ID: id, Text: text})
	}
	for _, line := range lines {
		if fence.step(line) {
			current = append(current, line)
			continue
		}
		if fence.open == "" && blank(line) {
			flush()
			continue
		}
		current = append(current, line)
	}
	flush()
	return blocks
}

// SplitMarkdown splits markdown into sections at ATX headings outside fences and into blocks at
// blank lines outside fences; content before the first heading becomes the "preamble" section.
func SplitMarkdown(markdown string) Document {
	sections := []Section{}
	usedIDs := map[string]bool{}
	blockIDs := map[string]bool{}
	var pending []string
	var current *Section
	var fence fenceState

	closeSection := func(s Section) {
		s.Blocks = splitIntoBlocks(pending, blockIDs)
		pending = pending[:0]
		sections = append(sections, s)
	}
	anyContent := func() bool {
		for _, l := range pending {
			if !blank(l) {
				return true
			}
		}
		return false
	}
	preamble := func() {
		id := MakeUniqueID(PreambleSectionID, usedIDs)
		usedIDs[id] = true
		closeSection(Section{ID: id, Level: 2})
	}

	for _, line := range pyfmt.SplitLines(markdown, false) {
		if fence.step(line) {
			pending = append(pending, line)
			continue
		}
		level, heading, ok := 0, "", false
		if fence.open == "" {
			level, heading, ok = atxHeading(line)
		}
		if !ok {
			pending = append(pending, line)
			continue
		}
		switch {
		case current != nil:
			closeSection(*current)
		case anyContent():
			preamble()
		default:
			pending = pending[:0]
		}
		id := MakeUniqueID(SlugifyHeading(heading), usedIDs)
		usedIDs[id] = true
		current = &Section{ID: id, Heading: heading, Level: level}
	}
	if current != nil {
		closeSection(*current)
	} else if anyContent() {
		preamble()
	}
	return NewDocument(sections)
}

func hasHeading(text string) bool {
	for _, s := range SplitMarkdown(text).Sections {
		if s.Heading != "" {
			return true
		}
	}
	return false
}

// PromoteEmbeddedHeadings turns headings written inside block text into real sections, moving
// the blocks after each one under it. Blocks without a heading keep their id; new blocks get ids
// not in reserved, which is updated in place.
func PromoteEmbeddedHeadings(d Document, reserved map[string]bool) Document {
	found := false
	for _, s := range d.Sections {
		for _, b := range s.Blocks {
			if hasHeading(b.Text) {
				found = true
				break
			}
		}
	}
	if !found {
		return d
	}
	used := map[string]bool{}
	for _, s := range d.Sections {
		used[s.ID] = true
	}
	var sections []Section
	for _, s := range d.Sections {
		sections = append(sections, Section{ID: s.ID, Heading: s.Heading, Level: s.Level, Blocks: []Block{}})
		cur := len(sections) - 1
		for _, b := range s.Blocks {
			if !hasHeading(b.Text) {
				sections[cur].Blocks = append(sections[cur].Blocks, b)
				continue
			}
			for _, part := range SplitMarkdown(b.Text).Sections {
				if part.Heading != "" {
					id := MakeUniqueID(part.ID, used)
					used[id] = true
					sections = append(sections, Section{ID: id, Heading: part.Heading, Level: part.Level, Blocks: []Block{}})
					cur = len(sections) - 1
				}
				for _, piece := range part.Blocks {
					id := MakeBlockID(piece.Text, reserved)
					reserved[id] = true
					sections[cur].Blocks = append(sections[cur].Blocks, Block{ID: id, Text: piece.Text})
				}
			}
		}
	}
	return Document{Version: d.Version, Sections: sections}
}

// CanonicalDocument splits authored markdown and renders it back.
func CanonicalDocument(markdown string) Canonical {
	s := SplitMarkdown(markdown)
	return Canonical{Markdown: RenderDocument(s), Structure: s}
}
