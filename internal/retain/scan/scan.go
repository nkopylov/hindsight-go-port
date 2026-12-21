// Package scan is retain's scan chunking (experimental): a conversation is cut into whole pieces of
// work from a one-line-per-turn outline before fact extraction (engine/retain/scan.py).
package scan

import (
	"context"
	"fmt"
	"math"
	"math/big"
	"regexp"
	"slices"
	"strings"
	"sync"

	"github.com/nkopylov/hindsight-go-port/internal/llm/jsonschema"
	"github.com/nkopylov/hindsight-go-port/internal/pyfmt"
	"github.com/nkopylov/hindsight-go-port/internal/pyjson"
	"github.com/nkopylov/hindsight-go-port/internal/pyval"
	"github.com/nkopylov/hindsight-go-port/internal/worker/pyerrors"
	"github.com/nkopylov/hindsight-go-port/prompts"
)

const (
	// PieceCharCap is the most one extract call reads; a longer piece is cut.
	PieceCharCap       = 40_000
	OutlineHeadChars   = 160
	RepeatedLineTurns  = 5
	MinPieceTurns      = 3
	OutlineWindowTurns = 1000
	// AppendChunkChars bounds what an append re-reads: past it the new turns start a chunk of their own.
	AppendChunkChars = 4_000
	// RelatedContextChars bounds the earlier turns an append shows extraction.
	RelatedContextChars = 8_000
	// RelateWindowTurns is how many earlier turns the relate call sees the outline of.
	RelateWindowTurns = 80
	RelateNewChars    = 12_000
	// Scope is the split call's LLM scope, RelateScope the relate call's.
	Scope         = "retain_scan_split"
	RelateScope   = "retain_scan_relate"
	relatedHeader = "(Earlier turns of this conversation that the Content goes back to; not contiguous, by turn id.)"
)

var (
	splitPrompt  = prompts.Text("retain/scan_split")
	relatePrompt = prompts.Text("retain/scan_relate")
)

// Turn is one turn of a conversation: its role, its text and its timestamp ("" when absent).
type Turn struct {
	Role, Text, At string
}

// TurnLines are the conversation's turns, one JSON object with a "content" per line: JSON lines,
// or one JSON array re-serialised one object per line; nil when the text is not a conversation.
func TurnLines(content string) []string {
	if strings.HasPrefix(pyfmt.LStrip(content), "[") {
		v, err := pyjson.LoadsString(content)
		if err != nil {
			return nil
		}
		items, ok := v.([]any)
		if !ok {
			return nil
		}
		out := make([]string, 0, len(items))
		for _, it := range items {
			m, ok := it.(*pyjson.OrderedMap)
			if !ok {
				return nil
			}
			if _, has := m.Get("content"); !has {
				return nil
			}
			s, err := pyjson.Dumps(m, pyjson.Options{})
			if err != nil {
				return nil
			}
			out = append(out, s)
		}
		if len(out) == 0 {
			return nil
		}
		return out
	}
	var lines []string
	for _, ln := range pyfmt.SplitLines(content, false) {
		if pyfmt.Strip(ln) == "" {
			continue
		}
		v, err := pyjson.LoadsString(ln)
		if err != nil {
			return nil
		}
		m, ok := v.(*pyjson.OrderedMap)
		if !ok {
			return nil
		}
		if _, has := m.Get("content"); !has {
			return nil
		}
		lines = append(lines, ln)
	}
	return lines
}

// IsConversation reports whether content is a conversation (TurnLines).
func IsConversation(content string) bool { return TurnLines(content) != nil }

func str(v any) string {
	if s, ok := v.(string); ok {
		return s
	}
	return pyval.Repr(v)
}

var spaceRuns = regexp.MustCompile(` {2,}`)

// ParseTurns are the turns of TurnLines, minus the lines repeated in RepeatedLineTurns turns
// after their first appearance, runs of spaces collapsed.
func ParseTurns(lines []string) ([]Turn, error) {
	raw := make([]Turn, len(lines))
	for i, ln := range lines {
		v, err := pyjson.LoadsString(ln)
		if err != nil {
			return nil, err
		}
		m, ok := v.(*pyjson.OrderedMap)
		if !ok {
			return nil, fmt.Errorf("scan: turn %d is not an object", i)
		}
		content, _ := m.Get("content")
		role, has := m.Get("role")
		if !has {
			role = "unknown"
		}
		at, _ := m.Get("timestamp")
		if !pyval.Truthy(at) {
			at = ""
		}
		raw[i] = Turn{Role: str(role), Text: str(content), At: str(at)}
	}
	seenIn := map[string]int{}
	for _, t := range raw {
		uniq := map[string]bool{}
		for _, ln := range pyfmt.SplitLines(t.Text, false) {
			if pyfmt.Strip(ln) != "" && !uniq[ln] {
				uniq[ln] = true
				seenIn[ln]++
			}
		}
	}
	shown := map[string]bool{}
	turns := make([]Turn, len(raw))
	for i, t := range raw {
		var keep []string
		for _, ln := range pyfmt.SplitLines(t.Text, false) {
			if seenIn[ln] >= RepeatedLineTurns {
				if shown[ln] {
					continue
				}
				shown[ln] = true
			}
			if pyfmt.Strip(ln) != "" {
				keep = append(keep, pyfmt.RStrip(spaceRuns.ReplaceAllString(ln, " ")))
			}
		}
		turns[i] = Turn{Role: t.Role, Text: strings.Join(keep, "\n"), At: t.At}
	}
	return turns, nil
}

// Outline is one line per turn: id (from firstID), role initial, timestamp, size and opening.
func Outline(turns []Turn, firstID int) string {
	lines := make([]string, len(turns))
	for i, t := range turns {
		at := ""
		if t.At != "" {
			at = " " + pyfmt.Slice(t.At, 0, 16)
		}
		lines[i] = fmt.Sprintf("#%d %s%s %dc | %s", firstID+i, pyfmt.Upper(pyfmt.Slice(t.Role, 0, 1)), at, pyfmt.Len(t.Text),
			pyfmt.Slice(strings.Join(pyfmt.Split(t.Text), " "), 0, OutlineHeadChars))
	}
	return strings.Join(lines, "\n")
}

// PiecesFromStarts are consecutive pieces from the split's start turns: no gaps or overlap, a
// piece under MinPieceTurns joined to its neighbour, a piece over PieceCharCap cut.
func PiecesFromStarts(turns []Turn, starts []int) [][]int {
	n := len(turns)
	set := map[int]bool{0: true}
	for _, i := range starts {
		if 0 < i && i < n {
			set[i] = true
		}
	}
	bounds := make([]int, 0, len(set)+1)
	for i := range set {
		bounds = append(bounds, i)
	}
	slices.Sort(bounds)
	bounds = append(bounds, n)
	for len(bounds) > 2 {
		short := -1
		for k := 0; k < len(bounds)-1; k++ {
			if bounds[k+1]-bounds[k] < MinPieceTurns {
				short = k
				break
			}
		}
		if short < 0 {
			break
		}
		if short == 0 {
			short = 1
		}
		bounds = slices.Delete(bounds, short, short+1)
	}
	var pieces [][]int
	for k := 0; k+1 < len(bounds); k++ {
		var cur []int
		size := 0
		for i := bounds[k]; i < bounds[k+1]; i++ {
			l := pyfmt.Len(turns[i].Text)
			if len(cur) > 0 && size+l > PieceCharCap {
				pieces = append(pieces, cur)
				cur, size = nil, 0
			}
			cur = append(cur, i)
			size += l
		}
		if len(cur) > 0 {
			pieces = append(pieces, cur)
		}
	}
	return pieces
}

// Applies reports whether a bank with these settings extracts through scan chunking: the chunks
// mode and batch extraction keep fixed chunking.
func Applies(chunking, mode string, batchEnabled bool) bool {
	return chunking == "scan" && mode != "chunks" && !batchEnabled
}

// ReadsWholeDocument reports whether retain hands extraction this content whole: a conversation
// on a bank that scan chunking applies to.
func ReadsWholeDocument(applies bool, content string) bool { return applies && IsConversation(content) }

// Ask is one split or relate call: the prompt in, the turn ids of the reply out.
type Ask func(ctx context.Context, prompt string, format Format) ([]int, error)

// SplitPieces asks where each piece of work starts, one call per window of OutlineWindowTurns
// turns (global turn ids), and turns the answers into pieces.
func SplitPieces(ctx context.Context, turns []Turn, ask Ask) ([][]int, error) {
	if len(turns) < 2*MinPieceTurns {
		return PiecesFromStarts(turns, nil), nil
	}
	var windows []int
	for w := 0; w < len(turns); w += OutlineWindowTurns {
		windows = append(windows, w)
	}
	splits := make([][]int, len(windows))
	errs := make([]error, len(windows))
	var wg sync.WaitGroup
	for k, w := range windows {
		window := turns[w:min(w+OutlineWindowTurns, len(turns))]
		prompt, err := pyfmt.Format(splitPrompt, nil, map[string]any{"n": len(window), "outline": Outline(window, w)})
		if err != nil {
			return nil, err
		}
		wg.Add(1)
		go func() {
			defer wg.Done()
			splits[k], errs[k] = ask(ctx, prompt, SplitFormat())
		}()
	}
	wg.Wait()
	var starts []int
	for k, w := range windows {
		if errs[k] != nil {
			return nil, errs[k]
		}
		starts = append(starts, w)
		starts = append(starts, splits[k]...)
	}
	return PiecesFromStarts(turns, starts), nil
}

// PieceTexts are the document's own lines of each piece's turns; text that is not a conversation
// is one piece.
func PieceTexts(ctx context.Context, content string, ask Ask) ([]string, error) {
	lines := TurnLines(content)
	if lines == nil {
		return []string{content}, nil
	}
	turns, err := ParseTurns(lines)
	if err != nil {
		return nil, err
	}
	pieces, err := SplitPieces(ctx, turns, ask)
	if err != nil {
		return nil, err
	}
	out := make([]string, len(pieces))
	for i, p := range pieces {
		ls := make([]string, len(p))
		for j, t := range p {
			ls[j] = lines[t]
		}
		out[i] = strings.Join(ls, "\n")
	}
	return out, nil
}

// RelatedContext are the earlier turns that content's turns continue, in full and in order, up to
// RelatedContextChars: one call picks them from the outline of the earlier turns; "" when there is
// nothing to pick from.
func RelatedContext(ctx context.Context, earlier, content string, ask Ask) (string, error) {
	return relatedContext(ctx, earlier, content, RelatedContextChars, ask)
}

func relatedContext(ctx context.Context, earlier, content string, limit int, ask Ask) (string, error) {
	earlierLines, newLines := TurnLines(earlier), TurnLines(content)
	if len(earlierLines) == 0 || len(newLines) == 0 {
		return "", nil
	}
	repeated := map[string]bool{}
	for _, ln := range newLines {
		repeated[ln] = true
	}
	turns, err := ParseTurns(slices.DeleteFunc(earlierLines, func(ln string) bool { return repeated[ln] }))
	if err != nil || len(turns) == 0 {
		return "", err
	}
	newTurns, err := ParseTurns(newLines)
	if err != nil {
		return "", err
	}
	texts := make([]string, len(newTurns))
	for i, t := range newTurns {
		texts[i] = t.Role + ": " + t.Text
	}
	first := max(0, len(turns)-RelateWindowTurns)
	prompt, err := pyfmt.Format(relatePrompt, nil, map[string]any{"n": len(turns) - first,
		"outline": Outline(turns[first:], first), "new": pyfmt.Slice(strings.Join(texts, "\n"), 0, RelateNewChars)})
	if err != nil {
		return "", err
	}
	picked, err := ask(ctx, prompt, RelateFormat())
	if err != nil {
		return "", err
	}
	var chosen []int
	seen, size := map[int]bool{}, 0
	for _, i := range picked {
		if seen[i] || i < first || i >= len(turns) {
			continue
		}
		seen[i] = true
		if n := pyfmt.Len(turns[i].Text); size+n <= limit {
			chosen = append(chosen, i)
			size += n
		}
	}
	if len(chosen) == 0 {
		return "", nil
	}
	slices.Sort(chosen)
	out := []string{relatedHeader}
	for _, i := range chosen {
		t := turns[i]
		at := ""
		if t.At != "" {
			at = " " + pyfmt.Slice(t.At, 0, 16)
		}
		out = append(out, fmt.Sprintf("#%d %s%s: %s", i, t.Role, at, t.Text))
	}
	return strings.Join(out, "\n"), nil
}

// Format is a response model with one list of turn ids (Pydantic lax ints).
type Format struct {
	*jsonschema.Schema
	Scope    string
	field    string
	optional bool
}

// SplitFormat is Split: where each piece starts.
func SplitFormat() Format {
	return Format{Schema: jsonschema.ScanSplit(), Scope: Scope, field: "starts"}
}

// RelateFormat is Related: the earlier turns the new ones need; a reply without the list picks none.
func RelateFormat() Format {
	return Format{Schema: jsonschema.ScanRelate(), Scope: RelateScope, field: "turns", optional: true}
}

var intString = regexp.MustCompile(`^[+-]?[0-9]+(?:_[0-9]+)*(?:\.0*)?$`)

// Validate is the model's model_validate: the turn ids as []int (a value past int64 is -1, which
// names no turn).
func (f Format) Validate(v any) (any, error) {
	name := f.FormatName()
	fail := func(e pyerrors.LineError) error {
		return &pyerrors.ValidationError{Title: name, Errors: []pyerrors.LineError{e}}
	}
	m, ok := v.(*pyjson.OrderedMap)
	if !ok {
		return nil, fail(pyerrors.LineError{Type: "model_type", Input: v,
			Msg: "Input should be a valid dictionary or instance of " + name})
	}
	raw, has := m.Get(f.field)
	if !has && f.optional {
		return []int{}, nil
	}
	if !has {
		return nil, fail(pyerrors.LineError{Type: "missing", Loc: []any{f.field}, Input: m, Msg: "Field required"})
	}
	l, ok := raw.([]any)
	if !ok {
		return nil, fail(pyerrors.LineError{Type: "list_type", Loc: []any{f.field}, Input: raw, Msg: "Input should be a valid list"})
	}
	out := make([]int, len(l))
	var errs []pyerrors.LineError
	for i, x := range l {
		n, e := laxInt(x)
		if e != nil {
			e.Loc = []any{f.field, i}
			errs = append(errs, *e)
			continue
		}
		out[i] = -1
		if n.IsInt64() && n.Int64() >= math.MinInt && n.Int64() <= math.MaxInt {
			out[i] = int(n.Int64())
		}
	}
	if errs != nil {
		return nil, &pyerrors.ValidationError{Title: name, Errors: errs}
	}
	return out, nil
}

func laxInt(v any) (*big.Int, *pyerrors.LineError) {
	switch x := v.(type) {
	case bool:
		if x {
			return big.NewInt(1), nil
		}
		return big.NewInt(0), nil
	case string:
		s := strings.TrimSpace(x)
		if !intString.MatchString(s) {
			return nil, &pyerrors.LineError{Type: "int_parsing", Input: v, Msg: "Input should be a valid integer, unable to parse string as an integer"}
		}
		s, _, _ = strings.Cut(strings.ReplaceAll(s, "_", ""), ".")
		n, _ := new(big.Int).SetString(strings.TrimPrefix(s, "+"), 10)
		return n, nil
	case float64:
		switch {
		case math.IsInf(x, 0) || math.IsNaN(x):
			return nil, &pyerrors.LineError{Type: "finite_number", Input: v, Msg: "Input should be a finite number"}
		case x != math.Trunc(x):
			return nil, &pyerrors.LineError{Type: "int_from_float", Input: v, Msg: "Input should be a valid integer, got a number with a fractional part"}
		}
		n, _ := big.NewFloat(x).Int(nil)
		return n, nil
	}
	if n, ok := pyval.BigInt(v); ok {
		return n, nil
	}
	return nil, &pyerrors.LineError{Type: "int_type", Input: v, Msg: "Input should be a valid integer"}
}
