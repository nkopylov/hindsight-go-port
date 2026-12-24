package tokenizer

import (
	"math"
	"unicode/utf8"
)

// The estimate is that of toktok 0.5.0 (src/jev.rs): the text is split as Jev splits it, and each piece
// costs what its class was fitted to cost, per cl100k token or per character.
type jevClass int

const (
	jevConst jevClass = iota
	jevLower
	jevCap
	jevUpper
	jevCamel
	jevLatinx
	jevContraction
	jevPunct
	jevDigit
	jevSpace
	jevNewline
	jevRun
	jevAstral
	jevFullwidth
	jevCJK
	jevHangul
	jevThai
	jevIndic
	jevArab
	jevHebrew
	jevCyrillic
	jevGreek
	jevArmenian
	jevGeorgian
	jevEthiopic
	jevRareLower
	jevRareCap
	jevRareUpper
	jevRareCamel
	jevRareLatinx
	jevRarePunct
	jevClasses
)

var jevCost = [jevClasses]float64{
	4.313, 1.068, 1.125, 1.057, 1.329, 1.028, 0.0, 1.19, 1.044, 1.246,
	3.559, 0.259, 1.059, 1.771, 1.255, 0.889, 1.04, 0.911, 0.967, 0.854,
	0.934, 0.897, 0.919, 0.923, 1.867, 0.101, 0.0, 0.446, 4.423, 0.0,
	0.0,
}

var jevScripts = []struct {
	lo, hi rune
	class  jevClass
}{
	{0x370, 0x3FF, jevGreek}, {0x400, 0x52F, jevCyrillic}, {0x530, 0x58F, jevArmenian},
	{0x590, 0x5FF, jevHebrew}, {0x600, 0x8FF, jevArab}, {0x900, 0xDFF, jevIndic},
	{0xE00, 0xEFF, jevThai}, {0x10A0, 0x10FF, jevGeorgian}, {0x1100, 0x11FF, jevHangul},
	{0x1200, 0x139F, jevEthiopic}, {0x1F00, 0x1FFF, jevGreek}, {0x2E80, 0x9FFF, jevCJK},
	{0xAC00, 0xD7AF, jevHangul}, {0xF900, 0xFAFF, jevCJK}, {0xFB50, 0xFDFF, jevArab},
	{0xFE70, 0xFEFF, jevArab}, {0xFF00, 0xFFEF, jevFullwidth},
}

// jevRareRank is the cl100k rank from which a token costs extra.
const jevRareRank = 32000

// jevRare is the class of the extra cost, jevConst where there is none.
var jevRare = [jevClasses]jevClass{jevLower: jevRareLower, jevCap: jevRareCap, jevUpper: jevRareUpper,
	jevCamel: jevRareCamel, jevLatinx: jevRareLatinx, jevPunct: jevRarePunct}

// jevPieces calls on with the end, class, size and rare tokens of each piece of s until it returns false.
func (e *Encoding) jevPieces(s string, on func(end int, c jevClass, size, rare int) bool) {
	for i := 0; i < len(s); {
		end := e.split(s, i)
		piece := s[i:end]
		c, size := classifyJev(piece)
		rare := 0
		switch c {
		case jevLower, jevCap, jevUpper, jevCamel, jevLatinx, jevContraction, jevPunct, jevSpace, jevNewline, jevAstral:
			size = 0
			from := 0
			e.bytePairEncode(piece, 0, func(to int) {
				size++
				if r, _ := e.ranks.rank(piece[from:to]); r >= jevRareRank {
					rare++
				}
				from = to
			})
		}
		if !on(end, c, size, rare) {
			return
		}
		i = end
	}
}

func (e *Encoding) jevCount(s string) int {
	var sizes [jevClasses]int
	if s != "" {
		sizes[jevConst] = 1
	}
	e.jevPieces(s, func(_ int, c jevClass, size, rare int) bool {
		sizes[c] += size
		if r := jevRare[c]; r != jevConst {
			sizes[r] += rare
		}
		return true
	})
	cost := 0.0
	for c, n := range sizes {
		cost += float64(float64(n) * jevCost[c])
	}
	return int(math.Ceil(cost))
}

// jevTruncate returns the count of s and, when that is over maxTokens, the end of the longest prefix of
// whole pieces that fits.
func (e *Encoding) jevTruncate(s string, maxTokens int) (total, cut int) {
	total = e.jevCount(s)
	if total <= maxTokens {
		return total, len(s)
	}
	ends := []int{0}
	cost := jevCost[jevConst]
	e.jevPieces(s, func(end int, c jevClass, size, rare int) bool {
		piece := float64(jevCost[c] * float64(size))
		if r := jevRare[c]; r != jevConst {
			piece += float64(jevCost[r] * float64(rare))
		}
		cost += piece
		fits := int(math.Ceil(cost)) <= maxTokens
		if fits {
			ends = append(ends, end)
		}
		return fits
	})
	// A prefix can split its last piece differently than the whole text did.
	for len(ends) > 1 && e.jevCount(s[:ends[len(ends)-1]]) > maxTokens {
		ends = ends[:len(ends)-1]
	}
	return total, ends[len(ends)-1]
}

// classifyJev is the class of a piece and its length in characters.
func classifyJev(piece string) (jevClass, int) {
	t := classes()
	script, prev := jevConst, rune(-1)
	allSpace, newline, astral, longRun, ascii := true, false, false, false, true
	firstUpper, laterUpper := false, false
	chars, run, letters, uppers, lowers := 0, 0, 0, 0, 0
	for _, r := range piece {
		chars++
		k := t[r]
		allSpace = allSpace && k&clsSpace != 0
		newline = newline || r == '\n' || r == '\r'
		astral = astral || r > 0xFFFF
		ascii = ascii && r < utf8.RuneSelf
		if script == jevConst && r > 0x36F {
			for _, s := range jevScripts {
				if s.lo <= r && r <= s.hi {
					script = s.class
					break
				}
			}
		}
		if k&clsLetter == 0 {
			prev = -1
			continue
		}
		if r == prev {
			run++
		} else {
			run = 1
		}
		longRun = longRun || run >= 9
		prev = r
		upper := 'A' <= r && r <= 'Z'
		if letters == 0 {
			firstUpper = upper
		} else {
			laterUpper = laterUpper || upper
		}
		if upper {
			uppers++
		} else if 'a' <= r && r <= 'z' {
			lowers++
		}
		letters++
	}
	first, _ := utf8.DecodeRuneInString(piece)
	switch {
	case allSpace && newline:
		return jevNewline, chars
	case allSpace:
		return jevSpace, chars
	case chars == 1 && t[first]&clsNumber != 0:
		return jevDigit, chars
	case astral:
		return jevAstral, chars
	case letters == 0:
		return jevPunct, chars
	case first == '\'' && chars <= 3:
		return jevContraction, chars
	case script != jevConst:
		return script, chars
	case longRun:
		return jevRun, chars
	case !ascii:
		return jevLatinx, chars
	case uppers == 0:
		return jevLower, chars
	case lowers == 0 && letters > 1:
		return jevUpper, chars
	case lowers == 0, firstUpper && !laterUpper:
		return jevCap, chars
	}
	return jevCamel, chars
}
