package pipeline

import (
	"context"
	"strings"
	"time"
	"unicode"

	"github.com/nkopylov/hindsight-go-port/internal/pyfmt"
	"github.com/nkopylov/hindsight-go-port/internal/pyjson"
	"github.com/nkopylov/hindsight-go-port/internal/retain/chunking"
	"github.com/nkopylov/hindsight-go-port/internal/retain/extract"
	"github.com/nkopylov/hindsight-go-port/internal/retain/scan"
	"github.com/nkopylov/hindsight-go-port/internal/retain/split"
	"github.com/nkopylov/hindsight-go-port/internal/store/pg"
)

// AppendSplit is an append's two halves: the body stored before it and the text it adds.
type AppendSplit struct {
	StoredBody string
	Tail       string
}

func alnum(s string) []rune {
	var out []rune
	for _, r := range s {
		if unicode.IsLetter(r) || unicode.IsNumber(r) {
			out = append(out, r)
		}
	}
	return out
}

func lastRunes(r []rune, n int) []rune {
	if len(r) > n {
		return r[len(r)-n:]
	}
	return r
}

func lastChars(s string, n int) string { return string(lastRunes([]rune(s), n)) }

// jsonTailOf reports whether the parsed chunk is the end of the parsed body: a cut keeps the other
// fields of an entry it splits and cuts its largest field.
func jsonTailOf(chunk, body any) bool {
	switch c := chunk.(type) {
	case string:
		if b, ok := body.(string); ok {
			return c != "" && strings.HasSuffix(b, c)
		}
	case []any:
		if b, ok := body.([]any); ok {
			return len(c) > 0 && len(b) > 0 && jsonTailOf(c[len(c)-1], b[len(b)-1])
		}
	case *pyjson.OrderedMap:
		if b, ok := body.(*pyjson.OrderedMap); ok {
			for k, v := range c.All() {
				bv, has := b.Get(k)
				if !has || !pyEqual(v, bv) && !jsonTailOf(v, bv) {
					return false
				}
			}
			return true
		}
	}
	return pyEqual(chunk, body)
}

// jsonEntries are the entries of a JSON array, a lone JSON object or JSONL text; nil when text is none.
func jsonEntries(text string) []any {
	parsed, err := pyjson.LoadsString(text)
	if err != nil {
		var lines []any
		for _, line := range pyfmt.SplitLines(text, false) {
			if pyfmt.Strip(line) == "" {
				continue
			}
			v, err := pyjson.LoadsString(line)
			if err != nil {
				return nil
			}
			lines = append(lines, v)
		}
		parsed = lines
	}
	switch p := parsed.(type) {
	case *pyjson.OrderedMap:
		return []any{p}
	case []any:
		if len(p) > 0 {
			return p
		}
	}
	return nil
}

func entriesEnd(chunk, body []any) bool {
	if len(body) < len(chunk) {
		return false
	}
	tail := body[len(body)-len(chunk):]
	first := pyEqual(chunk[0], tail[0]) || jsonTailOf(chunk[0], tail[0])
	last := pyEqual(chunk[len(chunk)-1], tail[len(tail)-1]) || jsonTailOf(chunk[len(chunk)-1], tail[len(tail)-1])
	if !first || !last {
		return false
	}
	for i := 1; i < len(chunk)-1; i++ {
		if !pyEqual(chunk[i], tail[i]) {
			return false
		}
	}
	return true
}

// ChunkEndsBody reports whether the stored chunk ends where the stored body ends; previous, when
// not nil, is the chunk before it.
func ChunkEndsBody(body, chunk string, previous *string) bool {
	if ce := jsonEntries(chunk); ce != nil {
		be := jsonEntries(body)
		if be == nil || !entriesEnd(ce, be) {
			return false
		}
		startsWhole := pyEqual(ce[0], be[len(be)-len(ce)])
		var pe []any
		if previous != nil {
			pe = jsonEntries(*previous)
		}
		if startsWhole && pe != nil {
			return entriesEnd(pe, be[:len(be)-len(ce)])
		}
		return true
	}
	tail := string(lastRunes(alnum(lastChars(chunk, 4000)), 200))
	if tail == "" {
		return false
	}
	for _, b := range []string{body, split.JoinDocumentParts([]string{body})} {
		if strings.HasSuffix(string(alnum(lastChars(b, 4000))), tail) {
			return true
		}
	}
	return false
}

// frozenAppend is an append's chunks with the stored ones kept as they are: every chunk's hash, the
// text of the chunks it extracts and their neighbours ("" for the others), and the re-cut pieces
// that hold text stored before the append.
type frozenAppend struct {
	hashes   []string
	texts    []string
	oldTexts []int
}

// chunkForDelta chunks each text the way the streaming path does, in one index sequence.
func chunkForDelta(x *extract.Extractor, texts ...string) []string {
	var out []string
	for _, t := range texts {
		size, opt := contentChunking(x, t)
		out = append(out, chunking.ChunkText(t, size, opt)...)
	}
	return out
}

// frozenAppendChunks keeps the stored chunks and re-cuts only the last one with the new text; nil
// re-cuts the whole body. Only the last two stored chunks are read.
// On a scan bank the new turns join the last chunk only while it is small.
func (p *Pipeline) frozenAppendChunks(ctx context.Context, bankID, docID string, existing []pg.ExistingChunk,
	a *AppendSplit, x *extract.Extractor) (*frozenAppend, error) {
	count := len(existing)
	for i, c := range existing {
		if c.ChunkIndex != i {
			return nil, nil
		}
	}
	first := max(count-2, 0)
	c, err := p.Store.Acquire(ctx)
	if err != nil {
		return nil, err
	}
	page, err := p.Store.PG.ListDocumentChunks(ctx, c.Conn, bankID, docID, int64(count-first), int64(first), false)
	c.Release()
	if err != nil {
		return nil, err
	}
	read := map[int]string{}
	if page != nil {
		for _, r := range page.Rows {
			idx, _ := r.Get("chunk_index").(int64)
			s, _ := r.Get("chunk_text").(string)
			read[int(idx)] = s
		}
	}
	if len(read) != count-first {
		return nil, nil
	}
	for i := first; i < count; i++ {
		s, ok := read[i]
		if !ok || s == "" || existing[i].ContentHash == nil || chunking.ComputeChunkHash(s) != *existing[i].ContentHash {
			return nil, nil
		}
	}
	last := count - 1
	var prev *string
	if s, ok := read[last-1]; ok {
		prev = &s
	}
	if !ChunkEndsBody(a.StoredBody, read[last], prev) {
		return nil, nil
	}
	f := &frozenAppend{}
	for _, c := range existing {
		f.hashes = append(f.hashes, deref(c.ContentHash))
	}
	f.texts = make([]string, count)
	for i, s := range read {
		f.texts[i] = s
	}
	if a.Tail == "" {
		return f, nil
	}
	var recut []string
	old := 1
	joined := split.JoinDocumentParts([]string{read[last], a.Tail})
	switch {
	case !readsWhole(x, a.StoredBody):
		recut = chunkForDelta(x, joined)
		old = min(len(chunkForDelta(x, read[last])), len(recut))
	case pyfmt.Len(read[last])+pyfmt.Len(a.Tail) <= scan.AppendChunkChars:
		recut = []string{joined}
	default:
		recut = []string{read[last], a.Tail}
	}
	f.hashes, f.texts = f.hashes[:last], f.texts[:last]
	for _, piece := range recut {
		f.texts = append(f.texts, piece)
		f.hashes = append(f.hashes, chunking.ComputeChunkHash(piece))
	}
	for i := range old {
		f.oldTexts = append(f.oldTexts, last+i)
	}
	return f, nil
}

func deref(s *string) string {
	if s == nil {
		return ""
	}
	return *s
}

// firstRetainedDate is the earliest mentioned_at of the world and experience facts one stored chunk produced.
func (p *Pipeline) firstRetainedDate(ctx context.Context, bankID, chunkID string) (*time.Time, error) {
	c, err := p.Store.Acquire(ctx)
	if err != nil {
		return nil, err
	}
	defer c.Release()
	ids, err := p.Store.PG.MemoryIDsForChunks(ctx, c.Conn, bankID, []string{chunkID})
	if err != nil || len(ids) == 0 {
		return nil, err
	}
	mems, err := p.Store.PG.GetMemories(ctx, c.Conn, bankID, ids)
	if err != nil {
		return nil, err
	}
	var first *time.Time
	for _, m := range mems {
		if m.MentionedAt == nil || (m.FactType != "world" && m.FactType != "experience") {
			continue
		}
		if first == nil || m.MentionedAt.Before(*first) {
			t := *m.MentionedAt
			first = &t
		}
	}
	return first, nil
}
