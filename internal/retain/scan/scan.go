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
	// Scope is the split call's LLM scope.
	Scope = "retain_scan_split"
)

var splitPrompt = prompts.Text("retain/scan_split")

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

// Ask is one split call: the prompt in, the start turns out.
type Ask func(ctx context.Context, prompt string) ([]int, error)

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
			splits[k], errs[k] = ask(ctx, prompt)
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

// Format is the Split response model: starts, a list of ints (Pydantic lax).
type Format struct{ *jsonschema.Schema }

// SplitFormat is the split call's response format.
func SplitFormat() Format { return Format{jsonschema.ScanSplit()} }

var intString = regexp.MustCompile(`^[+-]?[0-9]+(?:_[0-9]+)*(?:\.0*)?$`)

// Validate is Split.model_validate: the start turns as []int (a value past int64 is -1, which no
// piece bound takes).
func (Format) Validate(v any) (any, error) {
	fail := func(e pyerrors.LineError) error {
		return &pyerrors.ValidationError{Title: "Split", Errors: []pyerrors.LineError{e}}
	}
	m, ok := v.(*pyjson.OrderedMap)
	if !ok {
		return nil, fail(pyerrors.LineError{Type: "model_type", Input: v,
			Msg: "Input should be a valid dictionary or instance of Split"})
	}
	raw, has := m.Get("starts")
	if !has {
		return nil, fail(pyerrors.LineError{Type: "missing", Loc: []any{"starts"}, Input: m, Msg: "Field required"})
	}
	l, ok := raw.([]any)
	if !ok {
		return nil, fail(pyerrors.LineError{Type: "list_type", Loc: []any{"starts"}, Input: raw, Msg: "Input should be a valid list"})
	}
	out := make([]int, len(l))
	var errs []pyerrors.LineError
	for i, x := range l {
		n, e := laxInt(x)
		if e != nil {
			e.Loc = []any{"starts", i}
			errs = append(errs, *e)
			continue
		}
		out[i] = -1
		if n.IsInt64() && n.Int64() >= math.MinInt && n.Int64() <= math.MaxInt {
			out[i] = int(n.Int64())
		}
	}
	if errs != nil {
		return nil, &pyerrors.ValidationError{Title: "Split", Errors: errs}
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
