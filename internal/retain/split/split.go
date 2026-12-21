// Package split cuts a retain submission into sub-batches of at most a token budget: packed
// items, or runs of whole native chunks of an oversized item, each carrying the screened body of
// its document. It also packs async child operations, which never split an item.
package split

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"iter"
	"slices"
	"strings"

	"github.com/nkopylov/hindsight-go-port/internal/llm"
	"github.com/nkopylov/hindsight-go-port/internal/memorydefense"
	"github.com/nkopylov/hindsight-go-port/internal/pyjson"
	"github.com/nkopylov/hindsight-go-port/internal/retain/chunking"
)

// Item is one retain content dict.
type Item = *pyjson.OrderedMap

// Counter counts tokens under the configured encoding.
type Counter func(string) int

// Chunking is everything that decides where a document's chunk boundaries fall.
type Chunking struct {
	ChunkSize              int
	StructuredChunkSize    *int
	MaxAttachmentsPerChunk int
}

func (c Chunking) chunks(text string) iter.Seq[string] {
	n := c.MaxAttachmentsPerChunk
	return chunking.IterChunks(text, c.ChunkSize, chunking.Options{StructuredChunkSize: c.StructuredChunkSize, MaxAttachmentsPerChunk: &n})
}

func (c Chunking) chunkText(text string) []string {
	return slices.Collect(c.chunks(text))
}

// RawSubBatch is a sub-batch before its body is screened. ItemBody is the whole item an oversized
// item's slice was cut from (nil for packed items); for an append it is only the new tail, and
// AppendBase is the stored document it extends, joined on after screening.
type RawSubBatch struct {
	Contents   []Item
	Origins    []int
	ItemBody   *string
	ChunkCount int
	AppendBase *string
}

// ScreenedDocumentBody is a Memory Defense redacted body and the sha256 of its sanitized text.
type ScreenedDocumentBody struct {
	Text        string
	ContentHash string
}

// SubBatch is one sub-batch of the retain loop; Index is 1-based.
type SubBatch struct {
	Contents     []Item
	Origins      []int
	DocumentBody *ScreenedDocumentBody
	ChunkCount   int
	Index        int
	IsLast       bool
}

func contentOf(item Item) string {
	v, _ := item.Get("content")
	s, _ := v.(string)
	return s
}

func documentKey(item Item) string {
	v, _ := item.Get("document_id")
	s, _ := v.(string)
	return s
}

func isAppend(item Item) bool {
	v, _ := item.Get("update_mode")
	return v == "append"
}

func withContent(item Item, content string) Item {
	out := pyjson.NewOrderedMap()
	for k, v := range item.All() {
		out.Set(k, v)
	}
	out.Set("content", content)
	return out
}

// PackNativeChunks groups consecutive chunks into runs of at most tokensPerBatch tokens; a single
// chunk over the budget is a run of its own.
func PackNativeChunks(chunks iter.Seq[string], tokensPerBatch int, count Counter) iter.Seq[[]string] {
	return func(yield func([]string) bool) {
		var current []string
		tokens := 0
		for c := range chunks {
			t := count(c)
			if len(current) > 0 && tokens+t > tokensPerBatch {
				if !yield(current) {
					return
				}
				current, tokens = nil, 0
			}
			current = append(current, c)
			tokens += t
		}
		if len(current) > 0 {
			yield(current)
		}
	}
}

func find(s, sub string, start int) int {
	if start > len(s) {
		return -1
	}
	i := strings.Index(s[start:], sub)
	if i < 0 {
		return -1
	}
	return start + i
}

// SpanOfNativeChunks locates a non-empty run of consecutive chunks in source from cursor (a byte
// offset) and returns the covering slice and the cursor after it; ok is false, with cursor
// unchanged, when any chunk is not found.
func SpanOfNativeChunks(source string, chunks []string, cursor int) (text string, ok bool, next int) {
	start := find(source, chunks[0], cursor)
	if start < 0 {
		return "", false, cursor
	}
	end := start
	for _, c := range chunks {
		found := find(source, c, end)
		if found < 0 {
			return "", false, cursor
		}
		end = found + len(c)
	}
	return source[start:end], true, end
}

// RejoinNativeChunks rebuilds the text of a run of chunks: a merged JSON array, a "\n\n" join or
// a "\n" join, the first that re-chunks to exactly the run. ok is false when none does.
func RejoinNativeChunks(chunks []string, c Chunking) (string, bool) {
	if len(chunks) == 1 {
		return chunks[0], true
	}
	var candidates []string
	if merged, ok := mergeArrays(chunks); ok {
		candidates = append(candidates, merged)
	}
	candidates = append(candidates, strings.Join(chunks, "\n\n"), strings.Join(chunks, "\n"))
	for _, text := range candidates {
		if slices.Equal(c.chunkText(text), chunks) {
			return text, true
		}
	}
	return "", false
}

func mergeArrays(chunks []string) (string, bool) {
	merged := []any{}
	for _, c := range chunks {
		v, err := pyjson.LoadsString(c)
		if err != nil {
			return "", false
		}
		l, ok := v.([]any)
		if !ok {
			return "", false
		}
		merged = append(merged, l...)
	}
	s, err := pyjson.Dumps(merged, pyjson.Options{})
	if err != nil {
		return "", false
	}
	return s, true
}

// AppendDocumentBody is the body an append produces: the stored document with the new tail on it.
func AppendDocumentBody(existing, incoming string) string {
	return JoinDocumentParts([]string{existing, incoming})
}

// JoinDocumentParts is how a document's content parts become its stored body: one merged JSON
// array when every part is an array of objects, else a "\n" join.
func JoinDocumentParts(texts []string) string {
	if merged, ok := MergeJSONArrayParts(texts); ok {
		return merged
	}
	return strings.Join(texts, "\n")
}

// MergeJSONArrayParts is the parts as one JSON array when every part is a JSON array of objects.
func MergeJSONArrayParts(texts []string) (string, bool) {
	merged := []any{}
	for _, t := range texts {
		v, err := pyjson.LoadsString(t)
		if err != nil {
			return "", false
		}
		l, ok := v.([]any)
		if !ok {
			return "", false
		}
		for _, e := range l {
			if _, ok := e.(*pyjson.OrderedMap); !ok {
				return "", false
			}
		}
		merged = append(merged, l...)
	}
	s, err := pyjson.Dumps(merged, pyjson.Options{})
	if err != nil {
		return "", false
	}
	return s, true
}

// IterRawSubBatches streams the sub-batches of contents. Items are packed greedily up to
// tokensPerBatch; an item over the budget becomes single-item sub-batches over runs of its whole
// native chunks. appendBaseText maps a document id to its stored body for append items.
func IterRawSubBatches(contents []Item, tokensPerBatch int, c Chunking, appendBaseText map[string]string, count Counter) iter.Seq[RawSubBatch] {
	return func(yield func(RawSubBatch) bool) {
		var cur RawSubBatch
		tokens := 0
		flush := func() bool {
			if len(cur.Contents) == 0 {
				return true
			}
			b := cur
			cur, tokens = RawSubBatch{}, 0
			return yield(b)
		}
		for idx, item := range contents {
			content := contentOf(item)
			toks := count(content)
			if toks > tokensPerBatch {
				if !flush() {
					return
				}
				if !oversized(idx, item, content, tokensPerBatch, c, appendBaseText, count, yield) {
					return
				}
				continue
			}
			if len(cur.Contents) > 0 && tokens+toks > tokensPerBatch {
				if !flush() {
					return
				}
			}
			cur.Contents = append(cur.Contents, item)
			cur.Origins = append(cur.Origins, idx)
			tokens += toks
			for range c.chunks(content) {
				cur.ChunkCount++
			}
		}
		flush()
	}
}

func oversized(idx int, item Item, content string, tokensPerBatch int, c Chunking, appendBaseText map[string]string, count Counter, yield func(RawSubBatch) bool) bool {
	body := content
	var appendBase *string
	if base, ok := appendBaseText[documentKey(item)]; ok && isAppend(item) {
		appendBase = &base
	}
	cursor := 0
	locatable := true
	for run := range PackNativeChunks(c.chunks(content), tokensPerBatch, count) {
		joined, ok := "", false
		if locatable {
			joined, ok, cursor = SpanOfNativeChunks(content, run, cursor)
			if !ok {
				locatable = false
			} else if len(run) > 1 && !slices.Equal(c.chunkText(joined), run) {
				ok = false
			}
		}
		if !ok {
			joined, ok = RejoinNativeChunks(run, c)
		}
		emit := func(text string, n int) bool {
			return yield(RawSubBatch{Contents: []Item{withContent(item, text)}, Origins: []int{idx}, ItemBody: &body, ChunkCount: n, AppendBase: appendBase})
		}
		if ok {
			if !emit(joined, len(run)) {
				return false
			}
			continue
		}
		for _, chunk := range run {
			if !emit(chunk, 1) {
				return false
			}
		}
	}
	return true
}

// Screen is the Memory Defense configuration a document body is screened under: the bank's raw
// memory_defense value and the regex redactor.
type Screen struct {
	MemoryDefense  any
	ApplyRedaction func(content string, exclude []string) string
}

// ErrNoRedactor is returned when a policy asks for redaction and Screen has no redactor.
var ErrNoRedactor = errors.New("split: memory defense redaction requested without a redactor")

// RedactDocumentBody applies the policy's first sensitive_data rule to body when the policy is
// enabled. A policy that does not parse is an error.
func RedactDocumentBody(body string, s Screen) (string, error) {
	policy, err := memorydefense.ParsePolicy(s.MemoryDefense)
	if err != nil {
		return "", err
	}
	if !policy.Enabled {
		return body, nil
	}
	for _, r := range policy.Rules {
		if r.On == "sensitive_data" {
			if s.ApplyRedaction == nil {
				return "", ErrNoRedactor
			}
			return s.ApplyRedaction(body, r.Exclude), nil
		}
	}
	return body, nil
}

// ScreenDocumentBody redacts body and hashes the sanitized redacted text. For an append, body is
// the new tail and appendBase the stored document: only the tail is redacted, then joined on.
func ScreenDocumentBody(body string, appendBase *string, s Screen) (ScreenedDocumentBody, error) {
	redacted, err := RedactDocumentBody(body, s)
	if err != nil {
		return ScreenedDocumentBody{}, err
	}
	if appendBase != nil && *appendBase != "" {
		redacted = AppendDocumentBody(*appendBase, redacted)
	}
	sum := sha256.Sum256([]byte(llm.SanitizeText(redacted)))
	return ScreenedDocumentBody{Text: redacted, ContentHash: hex.EncodeToString(sum[:])}, nil
}

// IterSubBatches is IterRawSubBatches with each distinct body screened once, 1-based indices
// and IsLast on the final sub-batch. A screening error ends the sequence after the sub-batches
// already produced.
func IterSubBatches(contents []Item, tokensPerBatch int, c Chunking, s Screen, appendBaseText map[string]string, count Counter) iter.Seq2[SubBatch, error] {
	return func(yield func(SubBatch, error) bool) {
		type key struct {
			hasBase    bool
			base, body string
		}
		screened := map[key]*ScreenedDocumentBody{}
		screen := func(raw RawSubBatch) (*ScreenedDocumentBody, error) {
			if raw.ItemBody == nil {
				return nil, nil
			}
			k := key{body: *raw.ItemBody}
			if raw.AppendBase != nil {
				k.hasBase, k.base = true, *raw.AppendBase
			}
			if sb, ok := screened[k]; ok {
				return sb, nil
			}
			sb, err := ScreenDocumentBody(*raw.ItemBody, raw.AppendBase, s)
			if err != nil {
				return nil, err
			}
			screened[k] = &sb
			return &sb, nil
		}
		index := 0
		emit := func(raw RawSubBatch, last bool) bool {
			body, err := screen(raw)
			if err != nil {
				yield(SubBatch{}, err)
				return false
			}
			index++
			return yield(SubBatch{Contents: raw.Contents, Origins: raw.Origins, DocumentBody: body, ChunkCount: raw.ChunkCount, Index: index, IsLast: last}, nil)
		}
		var held *RawSubBatch
		for raw := range IterRawSubBatches(contents, tokensPerBatch, c, appendBaseText, count) {
			if held != nil && !emit(*held, false) {
				return
			}
			held = &raw
		}
		if held != nil {
			emit(*held, true)
		}
	}
}

// SplitContentsIntoAsyncChildren packs items into child operations of at most tokensPerBatch
// tokens; an item over the budget is a child of its own, whole.
func SplitContentsIntoAsyncChildren(contents []Item, tokensPerBatch int, count Counter) [][]Item {
	children := [][]Item{}
	var current []Item
	tokens := 0
	flush := func() {
		if len(current) > 0 {
			children = append(children, current)
			current, tokens = nil, 0
		}
	}
	for _, item := range contents {
		t := count(contentOf(item))
		if t > tokensPerBatch {
			flush()
			children = append(children, []Item{item})
			continue
		}
		if len(current) > 0 && tokens+t > tokensPerBatch {
			flush()
		}
		current = append(current, item)
		tokens += t
	}
	flush()
	return children
}
