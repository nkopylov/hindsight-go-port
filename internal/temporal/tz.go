package temporal

import (
	"strconv"
	"strings"
	"unicode"

	"github.com/dlclark/regexp2"

	"github.com/nkopylov/hindsight-go-port/internal/pyfmt"
)

var simpleFold = unicode.SimpleFold

// tzReverse is the first timezone family, (.)<numeric offsets>$, searched right to left as the
// regex module's REVERSE flag does.
var tzReverse = regexp2.MustCompile(strings.ReplaceAll(data.Timezones.Reverse.Pattern, "(?P<", "(?<"),
	regexp2.RightToLeft|regexp2.IgnoreCase)

var tzWords = func() [][]rune {
	out := make([][]rune, len(data.Timezones.Words.Zones))
	for i, z := range data.Timezones.Words.Zones {
		out[i] = []rune(z.Name)
	}
	return out
}()

type tzFound struct {
	start, stop, offset int
}

func findTZReverse(rs []rune) (tzFound, bool) {
	m, err := tzReverse.FindRunesMatch(rs)
	if err != nil {
		panic(err)
	}
	if m == nil {
		return tzFound{}, false
	}
	for i := range data.Timezones.Reverse.Zones {
		if g := m.GroupByName("tz" + strconv.Itoa(i)); g != nil && len(g.Captures) > 0 {
			return tzFound{m.Index, m.Index + m.Length, data.Timezones.Reverse.Zones[i].Offset}, true
		}
	}
	panic("temporal: timezone match without a zone group")
}

// findTZWords is the second family, (\W|\d|_)<abbreviations>($|\W|(?=\d)), searched with
// overlapped matches: the earliest abbreviation in the list wins, then the leftmost match.
func findTZWords(rs []rune) (tzFound, bool) {
	best, bestIdx := tzFound{}, -1
	for s := 0; s < len(rs); s++ {
		if !wordBoundary(rs[s]) {
			continue
		}
		for k, w := range tzWords {
			if bestIdx >= 0 && k >= bestIdx {
				break
			}
			if !hasAt(rs, s+1, w) {
				continue
			}
			e, stop := s+1+len(w), -1
			switch {
			case e == len(rs) || e == len(rs)-1 && rs[e] == '\n':
				stop = e
			case !rxWord(rs[e]):
				stop = e + 1
			case rxDigit(rs[e]):
				stop = e
			}
			if stop < 0 {
				continue
			}
			best, bestIdx = tzFound{s, stop, data.Timezones.Words.Zones[k].Offset}, k
			break
		}
	}
	return best, bestIdx >= 0
}

func searchAndPopTZ(s string) (string, int, bool) {
	rs := []rune(s)
	f, ok := findTZReverse(rs)
	if !ok {
		f, ok = findTZWords(rs)
	}
	if !ok {
		return s, 0, false
	}
	sep := ""
	if f.stop < len(rs) && unicode.IsLetter(rs[f.stop-1]) {
		sep = " "
	}
	return string(rs[:f.start+1]) + sep + string(rs[f.stop:]), f.offset, true
}

// popTZ is pop_tz_offset_from_string(s, as_offset=False) without settings: the string with its
// first timezone token and up to two more equivalent ones removed.
func popTZ(s string) string {
	out, offset, ok := searchAndPopTZ(s)
	if !ok {
		return s
	}
	return popExtraTZ(out, offset)
}

func popExtraTZ(out string, offset int) string {
	for range 2 {
		next, off, ok := searchAndPopTZ(pyfmt.RStrip(out))
		if !ok || off != offset {
			break
		}
		out = next
	}
	return out
}
