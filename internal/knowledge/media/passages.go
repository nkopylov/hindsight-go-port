package media

import (
	"strings"
	"sync"
	"unicode"
	"unicode/utf8"

	"github.com/nkopylov/hindsight-go-port/internal/pyfmt"
	"github.com/nkopylov/hindsight-go-port/internal/pyre"
	"github.com/nkopylov/hindsight-go-port/internal/tokenizer"
)

var separators = []string{"\n\n", "\n", ". ", "? ", "! ", "; ", ", ", " ", ""}

const minSentenceTokens = 6

func strip(s string) string   { return pyfmt.Strip(s) }
func pyLower(s string) string { return pyfmt.Lower(s) }

type span struct{ start, end int }

func (s span) empty() bool { return s.end <= s.start }

type splitter struct {
	enc  *tokenizer.Encoding
	text string
}

func (p splitter) count(s span) int { return p.enc.Count(p.text[s.start:s.end]) }

func (p splitter) strip(start, end int) span {
	for start < end {
		r, n := utf8.DecodeRuneInString(p.text[start:end])
		if !pyre.IsSpace(r) {
			break
		}
		start += n
	}
	for end > start {
		r, n := utf8.DecodeLastRuneInString(p.text[start:end])
		if !pyre.IsSpace(r) {
			break
		}
		end -= n
	}
	return span{start, end}
}

func splitRecursive(enc *tokenizer.Encoding, text string, maxTokens int, seps []string) []string {
	if text == "" {
		return nil
	}
	if enc.Count(text) <= maxTokens {
		return []string{text}
	}
	for i, sep := range seps {
		var pieces []string
		if sep == "" {
			pieces = strings.Split(text, "")
		} else {
			pieces = strings.SplitAfter(text, sep)
			if pieces[len(pieces)-1] == "" {
				pieces = pieces[:len(pieces)-1]
			}
		}
		if len(pieces) < 2 {
			continue
		}
		var out []string
		for _, piece := range pieces {
			out = append(out, splitRecursive(enc, piece, maxTokens, seps[i+1:])...)
		}
		return out
	}
	return []string{text}
}

// recursiveSpans cuts a span to fit maxTokens, merged greedily.
func (p splitter) recursiveSpans(s span, maxTokens int) []span {
	var out []span
	add := func(start, end int) {
		if s := p.strip(start, end); !s.empty() {
			out = append(out, s)
		}
	}
	run, cursor := s.start, s.start
	for _, piece := range splitRecursive(p.enc, p.text[s.start:s.end], maxTokens, separators) {
		if cursor > run && p.count(span{run, cursor + len(piece)}) > maxTokens {
			add(run, cursor)
			run = cursor
		}
		cursor += len(piece)
	}
	if cursor > run {
		add(run, cursor)
	}
	return out
}

var noBreak = pyre.MustCompile(`(?:\b(?:No|Nos|Sec|Secs|Art|Inc|Ltd|Co|Corp|Mr|Mrs|Ms|Dr|U\.S|e\.g|i\.e|etc|vs|v|St|Jr|Sr)\.|` +
	`(?:^|\s)\(?[0-9ivxlcA-Za-z]{1,4}[.)]|\d\.)$`)

// nextEnd finds the next match of (?<=[.?!;:])["')\]]*\s+|\n+ in text[from:end].
func (p splitter) nextEnd(from, end int) (start, stop int, ok bool) {
	for i := from; i < end; i++ {
		if i > 0 && strings.IndexByte(".?!;:", p.text[i-1]) >= 0 {
			j := i
			for j < end && strings.IndexByte(`"')]`, p.text[j]) >= 0 {
				j++
			}
			if k := p.skipSpace(j, end); k > j {
				return i, k, true
			}
		}
		if p.text[i] == '\n' {
			j := i
			for j < end && p.text[j] == '\n' {
				j++
			}
			return i, j, true
		}
	}
	return 0, 0, false
}

func (p splitter) skipSpace(i, end int) int {
	for i < end {
		r, n := utf8.DecodeRuneInString(p.text[i:end])
		if !pyre.IsSpace(r) {
			break
		}
		i += n
	}
	return i
}

// sentences are the sentence spans of a span; tiny fragments merge forward, overlong ones are cut.
func (p splitter) sentences(s span, maxTokens int) []span {
	var raw []span
	cursor := s.start
	for at := s.start; ; {
		start, stop, ok := p.nextEnd(at, s.end)
		if !ok {
			break
		}
		at = stop
		if !strings.Contains(p.text[start:stop], "\n") {
			from := start
			for n := 0; n < 12 && from > cursor; n++ {
				_, w := utf8.DecodeLastRuneInString(p.text[cursor:from])
				from -= w
			}
			if noBreak.Search(p.text[from:start], 0) != nil {
				continue
			}
		}
		raw = append(raw, span{cursor, stop})
		cursor = stop
	}
	if cursor < s.end {
		raw = append(raw, span{cursor, s.end})
	}
	var out []span
	pending := span{-1, -1}
	for _, r := range raw {
		if pending.start >= 0 {
			r.start = pending.start
		}
		r = p.strip(r.start, r.end)
		if r.empty() {
			continue
		}
		tokens := p.count(r)
		if tokens < minSentenceTokens {
			pending = r
			continue
		}
		pending.start = -1
		if tokens > maxTokens {
			out = append(out, p.recursiveSpans(r, maxTokens)...)
		} else {
			out = append(out, r)
		}
	}
	if pending.start >= 0 {
		if len(out) > 0 {
			out[len(out)-1].end = pending.end
		} else {
			out = append(out, pending)
		}
	}
	return out
}

var (
	mdHeading = pyre.MustCompile(`^(#{1,6})[ \t]+(.+?)[ \t#]*$`)
	article   = pyre.MustCompile(`^(?:ARTICLE|Article|PART|Part|SCHEDULE|Schedule|EXHIBIT|Exhibit)\s+[0-9IVXLC]+\b`)
	section   = pyre.MustCompile(`^(?:Section|SECTION|§)\s*(\d+(?:\.\d+)*)\.?\s*([^.\n]{0,80})`)
	numbered  = pyre.MustCompile(`^(\(?\d+(?:\.\d+)*\)?)\.?\s+([A-Z][^.\n:]{0,80})(?:[.:]|$)`)
	joiners   = map[string]bool{"of": true, "and": true, "the": true, "to": true, "in": true, "for": true, "on": true,
		"or": true, "a": true, "an": true, "by": true, "with": true, "&": true}
	upper = sync.OnceValue(func() []*unicode.RangeTable {
		return []*unicode.RangeTable{unicode.Lu, unicode.Other_Uppercase}
	})
)

func isUpper(r rune) bool { return unicode.IsOneOf(upper(), r) }

func titleLike(s string) bool {
	words := pyfmt.Split(s)
	if len(words) == 0 || len(words) > 8 {
		return false
	}
	for _, w := range words {
		if r, _ := utf8.DecodeRuneInString(w); !isUpper(r) && !joiners[pyLower(w)] && unicode.IsLetter(r) {
			return false
		}
	}
	return true
}

// opensSection tells a heading: Markdown, an article, a section, a numbered title or a short line in capitals.
func opensSection(line string) bool {
	s := strip(line)
	if s == "" {
		return false
	}
	if mdHeading.Search(s, 0) != nil || article.Search(s, 0) != nil || section.Search(s, 0) != nil {
		return true
	}
	if m := numbered.Search(s, 0); m != nil {
		if title, _ := m.Group(2); titleLike(title) {
			return true
		}
	}
	if utf8.RuneCountInString(s) > 120 {
		return false
	}
	letters := 0
	for _, r := range s {
		if unicode.IsLetter(r) {
			if !isUpper(r) {
				return false
			}
			letters++
		}
	}
	return letters >= 4 && len(pyfmt.Split(s)) <= 12
}

type block struct {
	span
	opens bool
}

// blocks are the paragraphs: blank lines part them, or line breaks in a text with almost no blank line.
func (p splitter) blocks() []block {
	blank := strings.Count(p.text, "\n\n")*20 >= strings.Count(p.text, "\n")
	next := func(from int) (int, int) {
		for i := from; i < len(p.text); i++ {
			if p.text[i] != '\n' {
				k := strings.IndexByte(p.text[i:], '\n')
				if k < 0 {
					break
				}
				i += k
			}
			j := i + 1
			if blank {
				for j < len(p.text) && (p.text[j] == ' ' || p.text[j] == '\t') {
					j++
				}
				if j == len(p.text) || p.text[j] != '\n' {
					continue
				}
			}
			for j < len(p.text) && p.text[j] == '\n' {
				j++
			}
			return i, j
		}
		return len(p.text), len(p.text)
	}
	var out []block
	for start := 0; start < len(p.text); {
		end, after := next(start)
		s := p.strip(start, end)
		start = after
		if s.empty() {
			continue
		}
		line, _, _ := strings.Cut(p.text[s.start:s.end], "\n")
		out = append(out, block{s, opensSection(line)})
	}
	return out
}

// SplitIntoPassages cuts a text into passages of at most size tokens, structure first: a heading starts
// a passage and waits for its content, paragraphs merge, a larger paragraph is cut by sentences.
func SplitIntoPassages(enc *tokenizer.Encoding, text string, size int) []string {
	p := splitter{enc, text}
	var spans []span
	var run span
	runTokens := 0
	open, bare := false, false // bare: the run holds only headings so far
	flush := func() {
		if open {
			spans = append(spans, run)
		}
		open, runTokens, bare = false, 0, false
	}
	for _, b := range p.blocks() {
		tokens := p.count(b.span)
		heading := b.opens && !strings.Contains(text[b.start:b.end], "\n")
		if b.opens && !bare || bare && heading && runTokens+tokens > size {
			flush()
		}
		if tokens > size || bare && !heading && runTokens+tokens > size {
			if !bare {
				flush()
			}
			piece, pieceTokens := run, runTokens
			has, lead := open, open // lead: the piece is still only the waiting headings
			open, runTokens, bare = false, 0, false
			for _, s := range p.sentences(b.span, max(1, size-pieceTokens-1)) {
				n := p.count(s)
				if lead {
					n++
				}
				if has && !lead && pieceTokens+n > size {
					spans = append(spans, piece)
					has, pieceTokens = false, 0
				}
				if !has {
					piece.start = s.start
				}
				piece.end = s.end
				has, lead = true, false
				pieceTokens += n
			}
			if has {
				spans = append(spans, piece)
			}
			continue
		}
		if open && !bare && runTokens+tokens > size {
			flush()
		}
		if !open {
			run, open, bare = b.span, true, heading
		} else {
			run.end = b.end
			bare = bare && heading
		}
		runTokens += tokens
	}
	flush()
	out := make([]string, len(spans))
	for i, s := range spans {
		out[i] = text[s.start:s.end]
	}
	return out
}
