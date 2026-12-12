package webhooks

import (
	"fmt"
	"math/big"
	"strings"
	"unicode"

	"golang.org/x/net/idna"
	"golang.org/x/text/unicode/bidi"
	"golang.org/x/text/unicode/norm"

	"github.com/nkopylov/hindsight-go-port/internal/pyfmt"
	"github.com/nkopylov/hindsight-go-port/internal/pyval"
)

// The idna package (IDNA 2008 + UTS 46) is approximated by x/net/idna; when it fails, Python
// falls back to the stdlib IDNA 2003 codec, ported below with its messages. nameprep's tables
// are approximated (Unicode 15 NFKC and case folding instead of 3.2), see docs/deviations.md.
var (
	idnaStrict     = idna.New(idna.MapForLookup(), idna.Transitional(false), idna.VerifyDNSLength(true))
	idnaCheckLabel = idna.New(idna.ValidateForRegistration())
)

func idnaEncode(host string) (string, error) {
	if s, err := idnaStrict.ToASCII(host); err == nil {
		return s, nil
	}
	return codecEncode(host)
}

func idnaDecode(raw string) (string, error) {
	if s, ok := idnaPkgDecode(raw); ok {
		return s, nil
	}
	return codecDecode(raw)
}

// idnaPkgDecode is idna.decode(raw) for an ASCII domain: whether it succeeds and its result.
func idnaPkgDecode(raw string) (string, bool) {
	if len(raw) > 254 || raw == "" {
		return "", false
	}
	labels, trailing := codecLabels(raw, func(r rune) bool { return r == '.' })
	out := make([]string, len(labels))
	for i, l := range labels {
		u, ok := ulabel(strings.ToLower(l))
		if !ok || u == "" {
			return "", false
		}
		out[i] = u
	}
	s := strings.Join(out, ".")
	if trailing {
		s += "."
	}
	return s, true
}

func ulabel(l string) (string, bool) {
	if !strings.HasPrefix(l, "xn--") {
		return l, checkASCIILabel(l)
	}
	rest := l[4:]
	if rest == "" || strings.HasSuffix(rest, "-") {
		return "", false
	}
	u, err := punycodeDecode(rest)
	if err != nil || punycodeEncode(u) != rest {
		return "", false
	}
	for _, r := range u {
		if r >= 0xd800 && r <= 0xdfff {
			return "", false
		}
	}
	if s, ok := asciiRunes(u); ok {
		return s, checkASCIILabel(s)
	}
	if _, err := idnaCheckLabel.ToASCII(string(u)); err != nil {
		return "", false
	}
	return string(u), true
}

func checkASCIILabel(l string) bool {
	if l == "" || len(l) > 254 || strings.HasPrefix(l, "-") || strings.HasSuffix(l, "-") ||
		len(l) >= 4 && l[2:4] == "--" {
		return false
	}
	for i := 0; i < len(l); i++ {
		if c := l[i]; !('a' <= c && c <= 'z' || '0' <= c && c <= '9' || c == '-') {
			return false
		}
	}
	return true
}

// punycodeEncode is str.encode("punycode"): the basic code points, then "-" and the deltas only
// when there are basic code points.
func punycodeEncode(u []rune) string {
	var base []byte
	for _, r := range u {
		if r < 0x80 {
			base = append(base, byte(r))
		}
	}
	enc, err := idna.Punycode.ToASCII(string(u))
	if _, ascii := asciiRunes(u); ascii || err != nil {
		if len(base) > 0 {
			return string(base) + "-"
		}
		return ""
	}
	ext := strings.TrimPrefix(enc, "xn--")
	if len(base) > 0 {
		return ext
	}
	return strings.TrimPrefix(ext, "-")
}

func unicodeError(msg string) error { return yarlError(msg) }

func codecLabels(s string, dots func(rune) bool) (labels []string, trailing bool) {
	start := 0
	for i, r := range s {
		if dots(r) {
			labels = append(labels, s[start:i])
			start = i + len(string(r))
		}
	}
	labels = append(labels, s[start:])
	if len(labels) > 0 && labels[len(labels)-1] == "" {
		return labels[:len(labels)-1], true
	}
	return labels, false
}

func isIDNADot(r rune) bool { return r == '.' || r == 0x3002 || r == 0xff0e || r == 0xff61 }

func codecEncode(host string) (string, error) {
	if host == "" {
		return "", nil
	}
	labels, trailing := codecLabels(host, isIDNADot)
	var b strings.Builder
	for i, l := range labels {
		if i > 0 {
			b.WriteByte('.')
		}
		a, err := toASCII([]rune(l))
		if err != nil {
			return "", err
		}
		b.WriteString(a)
	}
	if trailing {
		b.WriteByte('.')
	}
	return b.String(), nil
}

func codecDecode(raw string) (string, error) {
	if raw == "" || !strings.Contains(raw, "xn--") {
		return raw, nil
	}
	labels, trailing := codecLabels(raw, func(r rune) bool { return r == '.' })
	out := make([]string, len(labels))
	for i, l := range labels {
		u, err := toUnicode(l)
		if err != nil {
			return "", err
		}
		out[i] = u
	}
	s := strings.Join(out, ".")
	if trailing {
		s += "."
	}
	return s, nil
}

func toUnicode(label string) (string, error) {
	if len(label) > 1024 {
		return "", unicodeError("label way too long")
	}
	if !strings.HasPrefix(label, "xn--") {
		return label, nil
	}
	result, err := punycodeDecode(label[4:])
	if err != nil {
		return "", err
	}
	label2, err := toASCII(result)
	if err != nil {
		return "", err
	}
	if strings.ToLower(label) != label2 {
		return "", unicodeError(fmt.Sprintf("('IDNA does not round-trip', %s, %s)", pyBytesRepr(label), pyBytesRepr(label2)))
	}
	return string(result), nil
}

func toASCII(label []rune) (string, error) {
	if s, ok := asciiRunes(label); ok {
		if len(s) > 0 && len(s) < 64 {
			return s, nil
		}
		return "", unicodeError("label empty or too long")
	}
	prepped, err := nameprep(label)
	if err != nil {
		return "", err
	}
	if s, ok := asciiRunes(prepped); ok {
		if len(s) > 0 && len(s) < 64 {
			return s, nil
		}
		return "", unicodeError("label empty or too long")
	}
	if strings.HasPrefix(string(prepped), "xn--") {
		return "", unicodeError("Label starts with ACE prefix")
	}
	enc, err := idna.Punycode.ToASCII(string(prepped))
	if err != nil || !strings.HasPrefix(enc, "xn--") {
		return "", unicodeError("label empty or too long")
	}
	if len(enc) > 0 && len(enc) < 64 {
		return enc, nil
	}
	return "", unicodeError("label empty or too long")
}

func asciiRunes(rs []rune) (string, bool) {
	for _, r := range rs {
		if r >= 0x80 {
			return "", false
		}
	}
	return string(rs), true
}

func nameprep(label []rune) ([]rune, error) {
	var mapped []rune
	for _, r := range label {
		if r >= 0xd800 && r <= 0xdfff {
			return nil, unicodeError(fmt.Sprintf("Invalid character %s", pyCharRepr(r)))
		}
		if isDefaultIgnorable(r) && r != 0x115f && r != 0x1160 && r != 0x3164 && r != 0xffa0 {
			continue
		}
		mapped = append(mapped, []rune(pyfmt.CaseFold(string(r)))...)
	}
	out := []rune(norm.NFKC.String(string(mapped)))
	for _, r := range out {
		if prohibited(r) {
			return nil, unicodeError(fmt.Sprintf("Invalid character %s", pyCharRepr(r)))
		}
	}
	randAL := make([]bool, len(out))
	anyRandAL := false
	for i, r := range out {
		p, _ := bidi.LookupRune(r)
		randAL[i] = p.Class() == bidi.R || p.Class() == bidi.AL
		anyRandAL = anyRandAL || randAL[i]
	}
	if anyRandAL {
		for _, r := range out {
			if p, _ := bidi.LookupRune(r); p.Class() == bidi.L {
				return nil, unicodeError("Violation of BIDI requirement 2")
			}
		}
		if !randAL[0] || !randAL[len(out)-1] {
			return nil, unicodeError("Violation of BIDI requirement 3")
		}
	}
	return out, nil
}

func prohibited(r rune) bool {
	switch {
	case r >= 0x80 && unicode.Is(unicode.Zs, r), r >= 0x80 && unicode.Is(unicode.Cc, r),
		unicode.Is(unicode.Co, r), r >= 0xfdd0 && r <= 0xfdef, r&0xfffe == 0xfffe,
		r >= 0xfff9 && r <= 0xfffd, r >= 0x2ff0 && r <= 0x2ffb, r == 0x340, r == 0x341,
		r == 0x200e, r == 0x200f, r >= 0x202a && r <= 0x202e, r >= 0x206a && r <= 0x206f,
		r == 0xe0001, r >= 0xe0020 && r <= 0xe007f, r == 0x6dd, r == 0x70f, r == 0x180e, r == 0x200c,
		r == 0x200d, r == 0x2028, r == 0x2029, r >= 0x2060 && r <= 0x2063, r == 0xfeff,
		r >= 0x1d173 && r <= 0x1d17a:
		return true
	}
	return false
}

// punycodeDecode is Python's lenient punycode decoder: unbounded integers, the extended part
// upper-cased, and its UnicodeError messages.
func punycodeDecode(text string) ([]rune, error) {
	var base []rune
	extended := text
	if pos := strings.LastIndexByte(text, '-'); pos >= 0 {
		base = []rune(text[:pos])
		extended = text[pos+1:]
	}
	extended = strings.ToUpper(extended)
	char := big.NewInt(0x80)
	pos := big.NewInt(-1)
	bias := 72
	extpos := 0
	maxChar := big.NewInt(0x10ffff)
	for extpos < len(extended) {
		newpos, delta, err := decodeGeneralizedNumber(extended, extpos, bias)
		if err != nil {
			return nil, err
		}
		pos.Add(pos, new(big.Int).Add(delta, big.NewInt(1)))
		n := big.NewInt(int64(len(base) + 1))
		q, m := new(big.Int).DivMod(pos, n, new(big.Int))
		char.Add(char, q)
		if char.Cmp(maxChar) > 0 {
			return nil, unicodeError(fmt.Sprintf("Invalid character U+%x", char))
		}
		pos = m
		at := int(pos.Int64())
		base = append(base[:at], append([]rune{rune(char.Int64())}, base[at:]...)...)
		bias = adapt(delta, extpos == 0, len(base))
		extpos = newpos
	}
	return base, nil
}

func decodeGeneralizedNumber(extended string, extpos, bias int) (int, *big.Int, error) {
	result := big.NewInt(0)
	w := big.NewInt(1)
	for j := 0; ; j++ {
		if extpos >= len(extended) {
			return 0, nil, unicodeError("incomplete punicode string")
		}
		c := extended[extpos]
		extpos++
		var digit int64
		switch {
		case 'A' <= c && c <= 'Z':
			digit = int64(c - 'A')
		case '0' <= c && c <= '9':
			digit = int64(c) - 22
		default:
			return 0, nil, unicodeError(fmt.Sprintf("Invalid extended code point '%c'", c))
		}
		t := int64(min(max(36*(j+1)-bias, 1), 26))
		result.Add(result, new(big.Int).Mul(big.NewInt(digit), w))
		if digit < t {
			return extpos, result, nil
		}
		w.Mul(w, big.NewInt(36-t))
	}
}

func adapt(delta *big.Int, first bool, numchars int) int {
	d := new(big.Int).Set(delta)
	if first {
		d.Div(d, big.NewInt(700))
	} else {
		d.Div(d, big.NewInt(2))
	}
	d.Add(d, new(big.Int).Div(d, big.NewInt(int64(numchars))))
	divisions := 0
	for d.Cmp(big.NewInt(455)) > 0 {
		d.Div(d, big.NewInt(35))
		divisions += 36
	}
	x := d.Int64()
	return divisions + int(36*x/(x+38))
}

func pyBytesRepr(s string) string {
	quote := byte('\'')
	if strings.IndexByte(s, '\'') >= 0 && strings.IndexByte(s, '"') < 0 {
		quote = '"'
	}
	var b strings.Builder
	b.WriteString("b")
	b.WriteByte(quote)
	for i := 0; i < len(s); i++ {
		c := s[i]
		switch {
		case c == quote || c == '\\':
			b.WriteByte('\\')
			b.WriteByte(c)
		case c == '\t':
			b.WriteString(`\t`)
		case c == '\n':
			b.WriteString(`\n`)
		case c == '\r':
			b.WriteString(`\r`)
		case c < 0x20 || c >= 0x7f:
			fmt.Fprintf(&b, `\x%02x`, c)
		default:
			b.WriteByte(c)
		}
	}
	b.WriteByte(quote)
	return b.String()
}

func pyCharRepr(r rune) string {
	if r >= 0xd800 && r <= 0xdfff {
		return fmt.Sprintf(`'\u%04x'`, r)
	}
	return pyval.Repr(string(r))
}
