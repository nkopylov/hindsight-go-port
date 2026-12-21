// Package chunking splits retain documents into extraction chunks, splits a chunk whose
// extraction overflowed the output cap, and derives chunk hashes and ids. Every length is
// counted in code points. Input text is valid UTF-8 (the retain ingress sanitizes it).
package chunking

import (
	"iter"
	"regexp"
	"strings"
	"unicode/utf8"

	"github.com/nkopylov/hindsight-go-port/internal/llm"
	"github.com/nkopylov/hindsight-go-port/internal/pyfmt"
	"github.com/nkopylov/hindsight-go-port/internal/pyjson"
)

// Options are the optional chunker limits. StructuredChunkSize nil means max_chars;
// MaxAttachmentsPerChunk nil disables image-placeholder handling.
type Options struct {
	StructuredChunkSize    *int
	MaxAttachmentsPerChunk *int
}

var separators = []string{"\n\n", "\n", ". ", "! ", "? ", "; ", ", ", " ", ""}

var placeholderRE = regexp.MustCompile(`⟦hs-att:[0-9a-f]{12}⟧`)

func runeLen(s string) int { return utf8.RuneCountInString(s) }

func floorDiv(a, b int) int {
	q := a / b
	if (a%b != 0) && ((a < 0) != (b < 0)) {
		q--
	}
	return q
}

func dumps(v any, ensureASCII bool) string {
	s, err := pyjson.Dumps(v, pyjson.Options{EnsureASCII: ensureASCII})
	if err != nil {
		panic("chunking: " + err.Error())
	}
	return s
}

// ChunkText is IterChunks collected into a slice.
func ChunkText(text string, maxChars int, opt Options) []string {
	out := []string{}
	for c := range IterChunks(text, maxChars, opt) {
		out = append(out, c)
	}
	return out
}

// IterChunks streams the chunks of text in order: JSON conversation arrays split at turn
// boundaries, a lone JSON object kept whole up to the structured limit, JSONL at line
// boundaries, and anything else by the sentence-aware recursive splitter.
func IterChunks(text string, maxChars int, opt Options) iter.Seq[string] {
	return func(yield func(string) bool) {
		iterChunks(text, maxChars, opt, yield)
	}
}

func iterChunks(text string, maxChars int, opt Options, yield func(string) bool) bool {
	if opt.MaxAttachmentsPerChunk != nil && placeholderRE.MatchString(text) {
		return imageAwareChunks(text, maxChars, *opt.MaxAttachmentsPerChunk, yield)
	}
	if runeLen(text) <= maxChars {
		return yield(text)
	}
	structuredLimit := maxChars
	if opt.StructuredChunkSize != nil {
		structuredLimit = *opt.StructuredChunkSize
	}
	var parsed any
	if v, err := pyjson.LoadsString(text); err == nil {
		parsed = llm.SanitizeValue(v)
	}
	switch x := parsed.(type) {
	case []any:
		if allDicts(x) {
			return conversationChunks(x, maxChars, structuredLimit, yield)
		}
	case *pyjson.OrderedMap:
		if runeLen(text) <= structuredLimit {
			return yield(text)
		}
		return oversizedObjectChunks(text, maxChars, yield)
	}
	if looksLikeJSONL(text) {
		return jsonlChunks(text, maxChars, structuredLimit, yield)
	}
	return recursiveSplits(text, maxChars, separators, yield)
}

func allDicts(list []any) bool {
	for _, v := range list {
		if _, ok := v.(*pyjson.OrderedMap); !ok {
			return false
		}
	}
	return true
}

// separatorSplits cuts text before every non-overlapping occurrence of sep (the separator
// starts the next piece) and drops empty pieces; an empty sep yields single code points.
func separatorSplits(text, sep string, yield func(string) bool) bool {
	if sep == "" {
		for i := 0; i < len(text); {
			_, n := utf8.DecodeRuneInString(text[i:])
			if !yield(text[i : i+n]) {
				return false
			}
			i += n
		}
		return true
	}
	prev, from := 0, 0
	for {
		j := strings.Index(text[from:], sep)
		if j < 0 {
			break
		}
		start := from + j
		if start > prev && !yield(text[prev:start]) {
			return false
		}
		prev, from = start, start+len(sep)
	}
	if prev < len(text) {
		return yield(text[prev:])
	}
	return true
}

// recursiveSplits is the langchain RecursiveCharacterTextSplitter algorithm with
// chunk_overlap=0, keep_separator=True and strip_whitespace=True, packed greedily as pieces arrive.
func recursiveSplits(text string, maxChars int, seps []string, yield func(string) bool) bool {
	sep := seps[len(seps)-1]
	var remaining []string
	for i, c := range seps {
		if c == "" {
			sep = c
			break
		}
		if strings.Contains(text, c) {
			sep = c
			remaining = seps[i+1:]
			break
		}
	}
	var buf []string
	bufLen := 0
	flush := func() bool {
		if len(buf) == 0 {
			return true
		}
		packed := pyfmt.Strip(strings.Join(buf, ""))
		buf, bufLen = buf[:0], 0
		return packed == "" || yield(packed)
	}
	ok := separatorSplits(text, sep, func(piece string) bool {
		n := runeLen(piece)
		if n < maxChars {
			if len(buf) > 0 && bufLen+n > maxChars && !flush() {
				return false
			}
			buf = append(buf, piece)
			bufLen += n
			return true
		}
		if !flush() {
			return false
		}
		if len(remaining) > 0 {
			return recursiveSplits(piece, maxChars, remaining, yield)
		}
		return yield(piece)
	})
	return ok && flush()
}

// imageAwareChunks packs prose and image placeholders left to right: max_chars bounds the text
// (a placeholder costs its own characters), maxAttachments bounds the images per chunk.
func imageAwareChunks(text string, maxChars, maxAttachments int, yield func(string) bool) bool {
	minimumUsefulRoom := max(floorDiv(maxChars, 4), 1)
	var buf []string
	used, images := 0, 0
	flush := func() bool {
		if len(buf) == 0 {
			return true
		}
		packed := pyfmt.Strip(strings.Join(buf, ""))
		buf, used, images = buf[:0], 0, 0
		return packed == "" || yield(packed)
	}
	add := func(piece string, isImage bool) {
		buf = append(buf, piece)
		used += runeLen(piece)
		if isImage {
			images++
		}
	}
	prose := func(segment string) bool {
		if used+runeLen(segment) <= maxChars {
			add(segment, false)
			return true
		}
		room := maxChars - used
		keepOpen := len(buf) > 0 && room >= minimumUsefulRoom
		budget := room
		if !keepOpen {
			if !flush() {
				return false
			}
			budget = maxChars
		}
		return recursiveSplits(segment, budget, separators, func(piece string) bool {
			if len(buf) > 0 && used+runeLen(piece) > maxChars && !flush() {
				return false
			}
			add(piece, false)
			return true
		})
	}
	cursor := 0
	for _, m := range placeholderRE.FindAllStringIndex(text, -1) {
		if m[0] > cursor && !prose(text[cursor:m[0]]) {
			return false
		}
		image := text[m[0]:m[1]]
		if len(buf) > 0 && (used+runeLen(image) > maxChars || images+1 > maxAttachments) && !flush() {
			return false
		}
		add(image, true)
		cursor = m[1]
	}
	if cursor < len(text) && !prose(text[cursor:]) {
		return false
	}
	return flush()
}

func conversationChunks(turns []any, maxChars, structuredLimit int, yield func(string) bool) bool {
	var current []any
	size := 2
	emitted := false
	flush := func() bool {
		if len(current) == 0 {
			return true
		}
		emitted = true
		s := dumps(current, false)
		current, size = nil, 2
		return yield(s)
	}
	for _, turn := range turns {
		turnJSON := dumps(turn, false)
		unit := runeLen(turnJSON)
		if unit > structuredLimit {
			if !flush() {
				return false
			}
			limit := min(structuredLimit, maxChars)
			emit := func(f string) bool {
				emitted = true
				return yield(f)
			}
			if pieces, ok := splitStructuredEntry(turn, limit-2); ok {
				for _, p := range pieces {
					if !emit(dumpsRaw([]any{p})) {
						return false
					}
				}
			} else if !recursiveSplits(turnJSON, limit, separators, emit) {
				return false
			}
			continue
		}
		if size+unit+1 > maxChars && len(current) > 0 && !flush() {
			return false
		}
		current = append(current, turn)
		size += unit + 1
	}
	if !flush() {
		return false
	}
	if !emitted {
		return yield(dumps(turns, false))
	}
	return true
}

// nonblankLines yields the lines of text split on "\n", one trailing "\r" removed, skipping
// empty and all-whitespace lines.
func nonblankLines(text string, yield func(string) bool) bool {
	for start := 0; start < len(text); {
		end := strings.IndexByte(text[start:], '\n')
		if end < 0 {
			end = len(text)
		} else {
			end += start
		}
		line := strings.TrimSuffix(text[start:end], "\r")
		if line != "" && !pyfmt.IsSpace(line) && !yield(line) {
			return false
		}
		start = end + 1
	}
	return true
}

func looksLikeJSONL(text string) bool {
	seen := 0
	ok := nonblankLines(text, func(line string) bool {
		v, err := pyjson.LoadsString(line)
		if err != nil {
			return false
		}
		if _, isDict := v.(*pyjson.OrderedMap); !isDict {
			return false
		}
		seen++
		return true
	})
	return ok && seen >= 2
}

func jsonlChunks(text string, maxChars, structuredLimit int, yield func(string) bool) bool {
	var current []string
	size := 0
	flush := func() bool {
		if len(current) == 0 {
			return true
		}
		s := strings.Join(current, "\n")
		current, size = current[:0], 0
		return yield(s)
	}
	ok := nonblankLines(text, func(line string) bool {
		unit := runeLen(line)
		if unit > structuredLimit {
			return flush() && oversizedObjectChunks(line, min(structuredLimit, maxChars), yield)
		}
		if size+unit+1 > maxChars && len(current) > 0 && !flush() {
			return false
		}
		current = append(current, line)
		size += unit + 1
		return true
	})
	return ok && flush()
}
