package media

import (
	"context"
	"strings"
	"unicode/utf8"

	"golang.org/x/text/encoding/unicode"

	"github.com/nkopylov/hindsight-go-port/internal/knowledge/kb"
	"github.com/nkopylov/hindsight-go-port/internal/markitdown"
	"github.com/nkopylov/hindsight-go-port/internal/pyfmt"
	"github.com/nkopylov/hindsight-go-port/internal/pyre"
	"github.com/nkopylov/hindsight-go-port/internal/tokenizer"
)

const (
	// TextWindowTokens is the size of the window a text passage is also found by.
	TextWindowTokens  = 2048
	minSentenceWords  = 8
	maxSentenceTokens = 256
	// convertMaxCells is the size from which a legacy workbook is read cell by cell.
	convertMaxCells = 2_000_000
)

// SplitText cuts a text into passages of at most tokens, each with the window of its neighbours.
func SplitText(enc *tokenizer.Encoding, text string, tokens int) []kb.Draft {
	var drafts []kb.Draft
	var window []string
	windowTokens := 0
	closeWindow := func() {
		var joined *string
		if len(window) > 1 {
			s := strings.Join(window, "\n\n")
			joined = &s
		}
		for _, chunk := range window {
			drafts = append(drafts, Clean(kb.Draft{Modality: kb.Text, Text: &chunk, WindowText: joined}))
		}
		window, windowTokens = window[:0], 0
	}
	for _, chunk := range SplitIntoPassages(enc, text, tokens) {
		n := enc.Count(chunk)
		if len(window) > 0 && windowTokens+n > TextWindowTokens {
			closeWindow()
		}
		window = append(window, chunk)
		windowTokens += n
	}
	closeWindow()
	return drafts
}

// lineKey is a line without digits, punctuation and case.
func lineKey(line string) string {
	var b strings.Builder
	gap := false
	for _, r := range line {
		if !pyre.IsWord(r) || pyre.IsDigit(r) || r == '_' {
			gap = true
			continue
		}
		if gap {
			b.WriteByte(' ')
			gap = false
		}
		b.WriteRune(r)
	}
	return pyLower(strip(b.String()))
}

// StripRepeatedLines drops the lines, digits ignored, found on at least 3 pages and 30% of them.
func StripRepeatedLines(pages []*string) []*string {
	seen := map[string]int{}
	for _, p := range pages {
		if p == nil {
			continue
		}
		keys := map[string]bool{}
		for _, l := range pyfmt.SplitLines(*p, false) {
			keys[lineKey(l)] = true
		}
		for k := range keys {
			seen[k]++
		}
	}
	limit := max(3, 0.3*float64(len(pages)))
	out := make([]*string, len(pages))
	for i, p := range pages {
		if p == nil {
			continue
		}
		var kept []string
		for _, l := range pyfmt.SplitLines(*p, false) {
			if float64(seen[lineKey(l)]) < limit {
				kept = append(kept, l)
			}
		}
		if s := strip(strings.Join(kept, "\n")); s != "" {
			out[i] = &s
		}
	}
	return out
}

// joinPrint undoes the line breaks of print: -\n before a-z goes, whitespace around a line break
// becomes one space.
func joinPrint(text string) string {
	var b strings.Builder
	for i := 0; i < len(text); {
		if text[i] == '-' && i+2 < len(text) && text[i+1] == '\n' && text[i+2] >= 'a' && text[i+2] <= 'z' {
			i += 2
			continue
		}
		b.WriteByte(text[i])
		i++
	}
	text = b.String()
	b.Reset()
	for text != "" {
		i := strings.IndexFunc(text, pyre.IsSpace)
		if i < 0 {
			i = len(text)
		}
		b.WriteString(text[:i])
		rest := strings.TrimLeftFunc(text[i:], pyre.IsSpace)
		gap := text[i : len(text)-len(rest)]
		if strings.Contains(gap, "\n") {
			gap = " "
		}
		b.WriteString(gap)
		text = rest
	}
	return b.String()
}

// splitSentences splits at whitespace after . ! ? and before a capital, a digit, a bracket or a quote.
func splitSentences(s string) []string {
	var out []string
	from := 0
	for i := 1; i < len(s); i++ {
		if strings.IndexByte(".!?", s[i-1]) < 0 {
			continue
		}
		next := strings.TrimLeftFunc(s[i:], pyre.IsSpace)
		to := len(s) - len(next)
		if to == i {
			continue
		}
		r, _ := utf8.DecodeRuneInString(next)
		if next != "" && (r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || r == '(' || r == '"' || r == '“') {
			out = append(out, s[from:i])
			from = to
			i = to
		}
	}
	return append(out, s[from:])
}

// Sentences are the sentences of a page's text, short ones merged forward and long ones cut.
func Sentences(enc *tokenizer.Encoding, text string) []string {
	var whole []string
	current := ""
	for _, part := range splitSentences(joinPrint(text)) {
		if current != "" {
			part = current + " " + part
		}
		current = strip(part)
		if len(pyfmt.Split(current)) >= minSentenceWords {
			whole = append(whole, current)
			current = ""
		}
	}
	if current != "" {
		if n := len(whole); n > 0 {
			whole[n-1] += " " + current
		} else {
			whole = append(whole, current)
		}
	}
	var out []string
	for _, s := range whole {
		out = append(out, cutWords(enc, s, maxSentenceTokens)...)
	}
	return out
}

func cutWords(enc *tokenizer.Encoding, text string, tokens int) []string {
	if enc.Count(text) <= tokens {
		return []string{text}
	}
	var pieces, current []string
	size := 0
	for _, word := range pyfmt.Split(text) {
		n := enc.Count(" " + word)
		if len(current) > 0 && size+n > tokens {
			pieces = append(pieces, strings.Join(current, " "))
			current, size = current[:0], 0
		}
		current = append(current, word)
		size += n
	}
	if len(current) > 0 {
		pieces = append(pieces, strings.Join(current, " "))
	}
	return pieces
}

// pack joins pieces with sep as long as they fit in tokens.
func pack(enc *tokenizer.Encoding, pieces []string, sep string, tokens int) []string {
	var out []string
	current := ""
	for i, piece := range pieces {
		if i == 0 {
			current = piece
			continue
		}
		if joined := current + sep + piece; enc.Count(joined) <= tokens {
			current = joined
			continue
		}
		out = append(out, current)
		current = piece
	}
	if len(pieces) > 0 {
		out = append(out, current)
	}
	return out
}

// PackLines cuts a page's text into pieces of whole lines of at most tokens; a longer line is cut by words.
func PackLines(enc *tokenizer.Encoding, text string, tokens int) []string {
	var pieces []string
	for line := range strings.SplitSeq(strings.ReplaceAll(text, "\r", ""), "\n") {
		switch line = strip(line); {
		case line == "":
		case enc.Count(line) <= tokens:
			pieces = append(pieces, line)
		default:
			pieces = append(pieces, pack(enc, pyfmt.Split(line), " ", tokens)...)
		}
	}
	return pack(enc, pieces, "\n", tokens)
}

// converting lets one Office file be converted at a time: a conversion takes many times the size of its file.
var converting = make(chan struct{}, 1)

// ReadText is the text of a text, Office or HTML file.
func ReadText(ctx context.Context, src Source, filename string) (string, error) {
	data, err := src.bytes()
	if err != nil {
		return "", err
	}
	ext := extension(filename)
	if !officeExtensions[ext] {
		return decodeUTF8(data), nil
	}
	select {
	case converting <- struct{}{}:
		defer func() { <-converting }()
	case <-ctx.Done():
		return "", ctx.Err()
	}
	text, err := convertOffice(ctx, data, ext)
	if ctx.Err() != nil {
		return "", ctx.Err()
	}
	if err != nil {
		return "", errorf("unreadable %s file: %s", ext, err)
	}
	if (ext == ".html" || ext == ".htm") && strip(text) == "" {
		// Markdown comes from the first body of a page only, which can be empty.
		if text, err = markitdown.HTMLText(ctx, decodeUTF8(data)); err != nil {
			return "", errorf("unreadable %s file: %s", ext, err)
		}
	}
	return text, nil
}

func convertOffice(ctx context.Context, data []byte, ext string) (string, error) {
	if ext == ".xls" && markitdown.XLSCells(ctx, data) > convertMaxCells {
		return markitdown.OfficeText(ctx, data, ext)
	}
	text, err := markitdown.Convert(ctx, data, "(unknown)"+ext, markitdown.Options{})
	if err == nil && strip(text) != "" {
		return text, nil
	}
	plain, plainErr := markitdown.OfficeText(ctx, data, ext)
	if err != nil {
		if plainErr == nil && plain != "" {
			return plain, nil
		}
		return "", err
	}
	if plainErr == nil {
		return plain, nil
	}
	return text, nil
}

// decodeUTF8 is bytes.decode("utf-8", errors="replace").
func decodeUTF8(data []byte) string {
	if utf8.Valid(data) {
		return string(data)
	}
	s, _ := unicode.UTF8.NewDecoder().Bytes(data)
	return string(s)
}
