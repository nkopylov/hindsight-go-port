//go:build oracle

package difflib

import (
	"math/rand/v2"
	"strings"
	"testing"

	"github.com/nkopylov/hindsight-go-port/internal/harness/oracle"
	"github.com/nkopylov/hindsight-go-port/internal/harness/oracle/oracletest"
	"github.com/nkopylov/hindsight-go-port/internal/pyfmt"
)

var docLines = []string{"", "", "# Title", "## Section", "- item one", "- item two", "Plain text.", "Plain text",
	"  indented", "Привет мир", "日本語の行", "🧠 note", "| a | b |", "---", "x", "y", "z"}

var lineSeps = []string{"\n", "\n", "\n", "\n", "\r\n", "\r", "\v", "\f", "\x1c", "\x85", " ", " "}

func genDocLines(r *rand.Rand, n int) []string {
	out := make([]string, n)
	for i := range out {
		out[i] = docLines[r.IntN(len(docLines))]
	}
	return out
}

func mutateLines(r *rand.Rand, l []string) []string {
	out := append([]string{}, l...)
	for range r.IntN(6) {
		switch k := r.IntN(4); {
		case k == 0 && len(out) > 0:
			i := r.IntN(len(out))
			out = append(out[:i], out[i+1:]...)
		case k == 1:
			i := r.IntN(len(out) + 1)
			out = append(out[:i], append([]string{docLines[r.IntN(len(docLines))]}, out[i:]...)...)
		case k == 2 && len(out) > 0:
			out[r.IntN(len(out))] = docLines[r.IntN(len(docLines))]
		default:
			if len(out) > 1 {
				i, j := r.IntN(len(out)), r.IntN(len(out))
				out[i], out[j] = out[j], out[i]
			}
		}
	}
	return out
}

func joinLines(r *rand.Rand, l []string) string {
	var sb strings.Builder
	for i, line := range l {
		if i > 0 {
			sb.WriteString(lineSeps[r.IntN(len(lineSeps))])
		}
		sb.WriteString(line)
	}
	if r.IntN(3) == 0 {
		sb.WriteString("\n")
	}
	return sb.String()
}

func unifiedCase(r *rand.Rand) oracletest.Case {
	var n int
	switch r.IntN(10) {
	case 0:
		n = 0
	case 1:
		n = 200 + r.IntN(120)
	default:
		n = r.IntN(40)
	}
	a := genDocLines(r, n)
	b := a
	switch r.IntN(5) {
	case 0:
	case 1:
		b = genDocLines(r, r.IntN(40))
	default:
		b = mutateLines(r, a)
	}
	cur, prev := joinLines(r, a), joinLines(r, b)
	return oracletest.Case{Fn: "difflib.unified_diff_text", Args: map[string]any{"current": cur, "preview": prev},
		Want: func() any {
			return strings.Join(UnifiedDiff(pyfmt.SplitLines(cur, false), pyfmt.SplitLines(prev, false), "current", "preview", ""), "\n")
		}}
}

func TestOracle(t *testing.T) {
	r, n := oracletest.Rand(t), oracletest.N()
	pool := oracletest.Pool(t, oracle.Options{Procs: 2})
	t.Run("UnifiedDiff", func(t *testing.T) {
		cases := make([]oracletest.Case, n)
		for i := range cases {
			cases[i] = unifiedCase(r)
		}
		oracletest.Run(t, pool, cases)
	})
}
