package text2date

import (
	"fmt"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/nkopylov/hindsight-go-port/internal/pyfmt"
	"github.com/nkopylov/hindsight-go-port/internal/pyre"
)

const (
	MaxBytes = 256
	MaxOut   = 24

	tokPad = 0
	tokBOS = 1
	tokEOS = 2
	tokUnk = 3
)

const words = "none now .. ; day week month quarter year last next before after around early mid late h1 h2 " +
	"recent otherday while longago couple few weekend spring summer autumn winter q1 q2 q3 q4 * " +
	"mon tue wed thu fri sat sun jan feb mar apr may jun jul aug sep oct nov dec"

// Vocab is the model's output vocabulary, in id order (runtime.VOCAB).
var Vocab = buildVocab()

var tokenID = func() map[string]int {
	m := make(map[string]int, len(Vocab))
	for i, t := range Vocab {
		m[t] = i
	}
	return m
}()

func buildVocab() []string {
	v := []string{"<pad>", "<bos>", "<eos>", "<unk>"}
	v = append(v, strings.Fields(words)...)
	for n := -99; n < 100; n++ {
		v = append(v, strconv.Itoa(n))
	}
	for y := 1900; y < 2100; y++ {
		v = append(v, strconv.Itoa(y))
	}
	for y := 1900; y < 2100; y += 10 {
		v = append(v, strconv.Itoa(y)+"s")
	}
	for m := 1; m <= 12; m++ {
		v = append(v, fmt.Sprintf("M%02d", m))
	}
	for d := 1; d <= 31; d++ {
		v = append(v, fmt.Sprintf("D%02d", d))
	}
	v = append(v, strings.Fields("easter thanksgiving cny midautumn dragonboat ramadan eidfitr eidadha")...)
	for y := 1800; y < 1900; y++ {
		v = append(v, strconv.Itoa(y))
	}
	for y := 2100; y < 2200; y++ {
		v = append(v, strconv.Itoa(y))
	}
	for y := 1800; y < 1900; y += 10 {
		v = append(v, strconv.Itoa(y)+"s")
	}
	v = append(v, "2100s")
	for n := -365; n < -99; n++ {
		v = append(v, strconv.Itoa(n))
	}
	for n := 100; n < 366; n++ {
		v = append(v, strconv.Itoa(n))
	}
	return v
}

// codeDate is runtime._DATE: (\d{4}|\*)(?:-(\d{2})(?:-(\d{2}))?)?$ with re.match.
func codeDate(w string) (year, month, day string, ok bool) {
	r := []rune(w)
	var i int
	switch {
	case len(r) >= 1 && r[0] == '*':
		year, i = "*", 1
	case len(r) >= 4 && allDigits(r[:4]):
		year, i = string(r[:4]), 4
	default:
		return "", "", "", false
	}
	if i+3 <= len(r) && r[i] == '-' && allDigits(r[i+1:i+3]) {
		month, i = string(r[i+1:i+3]), i+3
		if i+3 <= len(r) && r[i] == '-' && allDigits(r[i+1:i+3]) {
			day, i = string(r[i+1:i+3]), i+3
		}
	}
	if i != len(r) {
		return "", "", "", false
	}
	return year, month, day, true
}

func allDigits(rs []rune) bool {
	for _, r := range rs {
		if !pyre.IsDigit(r) {
			return false
		}
	}
	return true
}

func lookup(t string) int {
	if id, ok := tokenID[t]; ok {
		return id
	}
	return tokUnk
}

// EncodeCode is runtime.encode_code: a code line as token ids, without BOS/EOS.
func EncodeCode(code string) []int {
	var out []int
	for _, w := range pyfmt.Split(code) {
		y, m, d, ok := codeDate(w)
		_, known := tokenID[w]
		if ok && (m != "" || w != "*") && !known {
			out = append(out, lookup(y))
			if m != "" {
				out = append(out, lookup("M"+m))
			}
			if d != "" {
				out = append(out, lookup("D"+d))
			}
			continue
		}
		out = append(out, lookup(w))
	}
	return out
}

// DecodeCode is runtime.decode_code.
func DecodeCode(ids []int) string {
	var ws []string
	for _, i := range ids {
		t := Vocab[i]
		if (t[0] == 'M' || t[0] == 'D') && utf8.RuneCountInString(t) == 3 && len(ws) > 0 {
			ws[len(ws)-1] += "-" + t[1:]
			continue
		}
		ws = append(ws, t)
	}
	return strings.Join(ws, " ")
}

// utf8Replace is str.encode("utf-8", "replace"): a lone surrogate, which a Go string holds in its
// three-byte surrogatepass form, becomes '?'.
func utf8Replace(s string) []byte {
	b := []byte(s)
	out := make([]byte, 0, len(b))
	for i := 0; i < len(b); i++ {
		if i+2 < len(b) && b[i] == 0xED && b[i+1] >= 0xA0 && b[i+1] <= 0xBF && b[i+2] >= 0x80 && b[i+2] <= 0xBF {
			out = append(out, '?')
			i += 2
			continue
		}
		out = append(out, b[i])
	}
	return out
}
