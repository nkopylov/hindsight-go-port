//go:build oracle

package pyre

import (
	"context"
	"encoding/json"
	"fmt"
	"math/rand/v2"
	"strings"
	"testing"

	"github.com/nkopylov/hindsight-go-port/internal/harness/oracle"
	"github.com/nkopylov/hindsight-go-port/internal/harness/oracle/oracletest"
)

type oracleCase struct {
	fn    string
	args  map[string]any
	local func() any
}

func TestOracle(t *testing.T) {
	pool := oracletest.Pool(t, oracle.Options{})
	targets := []struct {
		name string
		gen  func(r *rand.Rand) oracleCase
	}{
		{"Classes", genClasses},
		{"WordRuns", genRuns(`\w+`, IsWord)},
		{"DigitRuns", genRuns(`\d+`, IsDigit)},
		{"SpaceRuns", genRuns(`\s+`, IsSpace)},
		{"TokenizeQuery", genTokenize},
		{"SubNonWord", genSubNonWord},
		{"Lookaround", genLookaround},
	}
	for _, tg := range targets {
		t.Run(tg.name, func(t *testing.T) {
			r, n := oracletest.Rand(t), oracletest.N()
			cases := make([]oracleCase, n)
			calls := make([]oracle.BatchCall, n)
			for i := range n {
				cases[i] = tg.gen(r)
				calls[i] = oracle.BatchCall{Fn: cases[i].fn, Args: cases[i].args}
			}
			res, err := pool.CallMany(context.Background(), calls, 250)
			if err != nil {
				t.Fatalf("oracle: %v", err)
			}
			mismatches, nonEmpty := 0, map[string]int{}
			for i, want := range res {
				if string(want.Raw) != "[]" {
					p, _ := cases[i].args["pattern"].(string)
					nonEmpty[p]++
				}
				msg := ""
				if want.Err != nil {
					msg = fmt.Sprintf("python raised %s: %s", want.Err.Class, want.Err.Msg)
				} else if w, g := canon(want.Raw), mustJSON(cases[i].local()); w != g {
					msg = fmt.Sprintf("\npython %.800s\n    go %.800s", w, g)
				}
				if msg != "" {
					mismatches++
					if mismatches <= 20 {
						a, _ := json.Marshal(calls[i].Args)
						t.Errorf("case %d %s(%.400s): %s", i, calls[i].Fn, a, msg)
					}
				}
			}
			t.Logf("target %s: %d cases, %d mismatches", tg.name, n, mismatches)
			if tg.name == "Lookaround" {
				for _, p := range lookaroundPatterns {
					t.Logf("  %d with matches: %.60s", nonEmpty[p], p)
				}
			}
		})
	}
}

func canon(raw json.RawMessage) string {
	var v any
	if err := json.Unmarshal(raw, &v); err != nil {
		return "bad oracle json: " + err.Error()
	}
	return mustJSON(v)
}

func mustJSON(v any) string {
	b, err := json.Marshal(v)
	if err != nil {
		return "marshal: " + err.Error()
	}
	return string(b)
}

func orEmpty(s []string) []string {
	if s == nil {
		return []string{}
	}
	return s
}

func texts(ms []*Match) []string {
	out := []string{}
	for _, m := range ms {
		out = append(out, m.Text())
	}
	return out
}

// ---- generators ----------------------------------------------------------------------------

var pools = []struct {
	weight int
	runes  []rune
}{
	{30, rangeRunes(0x20, 0x7E)},
	{6, []rune("\t\n\r\x0b\x0c\x1c\x1d\x1e\x1f\u0085\u00a0\u1680\u2000\u2005\u200a\u200b\u2028\u2029\u202f\u205f\u3000\ufeff\u180e")},
	{10, append(rangeRunes(0x0410, 0x044F), []rune("ЁёÄÖÜäöüßẞİıΣσςſKÅǅǄǆµΜμϐβϑθϕφϖπϰκϱρϵε\u0345ιιᲀᲁᲂᲃᲄᲅᲆᲇᲈꙋṡẛﬅﬆΩω\U00010400\U00010428")...)},
	{6, rangeRunes(0x0300, 0x036F)},
	{6, []rune("٠١٢٣٤٥٦٧٨٩०१२३४५६७८९０１２３４５６７８９²³¹½¼①⑳ⅠⅫↂ〇一二三𝟎𝟗𑁦")},
	{6, []rune("_‿⁀⁔︳︴﹍﹎﹏＿-–—'’\"«»()[]{}.,;:!?¿¡…·•§¶©®™°")},
	{8, nil},
	{4, nil},
}

func rangeRunes(lo, hi rune) []rune {
	var out []rune
	for r := lo; r <= hi; r++ {
		out = append(out, r)
	}
	return out
}

func randRune(r *rand.Rand) rune {
	total := 0
	for _, p := range pools {
		total += p.weight
	}
	k := r.IntN(total)
	for i, p := range pools {
		if k >= p.weight {
			k -= p.weight
			continue
		}
		switch i {
		case 6:
			for {
				c := rune(r.IntN(0x10000))
				if c < 0xD800 || c > 0xDFFF {
					return c
				}
			}
		case 7:
			if r.IntN(2) == 0 {
				return 0x1F300 + rune(r.IntN(0x1FAFF-0x1F300))
			}
			return 0x10000 + rune(r.IntN(0x10FFFF-0x10000))
		}
		return p.runes[r.IntN(len(p.runes))]
	}
	panic("unreachable")
}

func randText(r *rand.Rand, maxLen int) string {
	n := r.IntN(maxLen + 1)
	var b strings.Builder
	for range n {
		b.WriteRune(randRune(r))
	}
	return b.String()
}

var boundaryRe = MustCompile(`\b`)

func genClasses(r *rand.Rand) oracleCase {
	text := randText(r, 40)
	return oracleCase{"pyre.classes", map[string]any{"text": text}, func() any {
		chars := []string{}
		for _, c := range text {
			s := ""
			if IsWord(c) {
				s += "w"
			}
			if IsDigit(c) {
				s += "d"
			}
			if IsSpace(c) {
				s += "s"
			}
			chars = append(chars, s)
		}
		bounds := []int{}
		for _, m := range boundaryRe.FindIter(text, 0, -1) {
			bounds = append(bounds, m.Start)
		}
		return map[string]any{"chars": chars, "boundaries": bounds}
	}}
}

func genRuns(pattern string, in func(rune) bool) func(r *rand.Rand) oracleCase {
	re := MustCompile(pattern)
	return func(r *rand.Rand) oracleCase {
		text := randText(r, 40)
		return oracleCase{"pyre.findall", map[string]any{"pattern": pattern, "text": text}, func() any {
			native, viaRegexp := orEmpty(findRuns(text, in)), texts(re.FindIter(text, 0, -1))
			if mustJSON(native) != mustJSON(viaRegexp) {
				return map[string]any{"native": native, "regexp": viaRegexp}
			}
			return native
		}}
	}
}

func genTokenize(r *rand.Rand) oracleCase {
	text := randText(r, 60)
	return oracleCase{"pyre.tokenize_query", map[string]any{"text": text}, func() any {
		return orEmpty(TokenizeQuery(text))
	}}
}

func genSubNonWord(r *rand.Rand) oracleCase {
	text := randText(r, 40)
	return oracleCase{"pyre.sub", map[string]any{"pattern": `[^\w\s]`, "repl": " ", "text": text}, func() any {
		return SubNonWord(text)
	}}
}

var lookaroundPatterns = []string{
	`(?<![A-Za-z0-9_])(?<!\d)(?<!\d\.)(?:\d{4}[ -]?){3}\d{1,4}(?!\d)(?!\.\d)(?![A-Za-z0-9_])`,
	`(?<![A-Za-z0-9_])\d{3}-\d{2}-\d{4}(?![A-Za-z0-9_])`,
	`(?<![A-Za-z0-9_])sk-ant-[A-Za-z0-9_-]{20,}(?![A-Za-z0-9_])`,
	`(?<![A-Za-z0-9_])[0-9a-fA-F]{8}-(?:[0-9a-fA-F]{4}-){3}[0-9a-fA-F]{12}(?![A-Za-z0-9_])`,
	`(?i)aws(.{0,20})?(secret|private)?[\s_-]?access[\s_-]?key[\s_-]?[:=][\s\"']*([A-Za-z0-9/+=]{40})`,
	`postgres(?:ql)?://[^\s:/@]+:[^\s/@]+@[^\s]+`,
	`(?<![\w./:@-])[fopc]\d+(?![\w/@-]|[.:]\w)`,
	`(?<!\})\}(?!\})`,
	`(?<!\{)\{(?!\{)`,
	`\b(?:вчера|сегодня|heute|today|März)\b`,
	`(?i)\b(?:вчера|сегодня|heute|today|märz)\b`,
	`\B`,
	`\b`,
	`[^\W_]+`,
	`\w*`,
	`\s*|\d`,
	`(?P<word>\w+)\W+(?P=word)`,
	`^\S+$`,
	`\D{2,3}\Z`,
	`x{,1}y{2,}`,
	`(?i)[a-z]+`,
	`(?i)[^a-z\d]+`,
	`(?i)s+|k+|i+`,
	`(?i)[σβθ]+|µ`,
	`(?i)несколько\s+дн(?:ей|я)\s+назад`,
	`(?i)\b(пару|пар[ыу]?)\s+недель\s+назад\b`,
	`(?i)[\w-]+т`,
	`(?i)[^\W\d]+`,
	`(?i)[\U00010400-\U0001040F]+|\U00010400`,
	`(?i)[\U00010400]|[^\U00010428a]`,
	`(?is)ǅ.ß`,
	`(?im)^today$`,
	`(?i)\x41\u0131[\x53-\x55]`,
	`(?i)[\101-\132]+`,
}

var lookaroundCompiled = func() []*Regexp {
	out := make([]*Regexp, len(lookaroundPatterns))
	for i, p := range lookaroundPatterns {
		out[i] = MustCompile(p)
	}
	return out
}()

func randFrom(r *rand.Rand, alphabet string, n int) string {
	b := make([]byte, n)
	for i := range b {
		b[i] = alphabet[r.IntN(len(alphabet))]
	}
	return string(b)
}

// nearMatch builds text close to one of the secret patterns, so their edges get exercised.
func nearMatch(r *rand.Rand) string {
	const digits, alnum, b64 = "0123456789", "abcXYZ019_-", "AZaz09/+="
	sep := func() string { return []string{"", " ", "-", ".", "  "}[r.IntN(5)] }
	switch r.IntN(6) {
	case 0:
		var b strings.Builder
		for range 3 + r.IntN(3) {
			b.WriteString(randFrom(r, digits, 3+r.IntN(3)) + sep())
		}
		return b.String()
	case 1:
		return randFrom(r, digits, 2+r.IntN(3)) + "-" + randFrom(r, digits, 1+r.IntN(3)) + "-" + randFrom(r, digits, 3+r.IntN(3))
	case 2:
		return []string{"sk-ant-", "Sk-ant-", "sk-an-"}[r.IntN(3)] + randFrom(r, alnum, 15+r.IntN(10))
	case 3:
		return []string{"aws", "AWS_", "Aws "}[r.IntN(3)] + randFrom(r, "xy _", r.IntN(24)) + []string{"secret", "Private", ""}[r.IntN(3)] +
			[]string{"_", " ", "-", ""}[r.IntN(4)] + "access" + []string{"_", " ", ""}[r.IntN(3)] + "KEY" +
			[]string{"=", ":", " =", ""}[r.IntN(4)] + []string{"", " '", "\"", "  "}[r.IntN(4)] + randFrom(r, b64, 38+r.IntN(5))
	case 4:
		return []string{"postgres", "postgresql", "Postgres"}[r.IntN(3)] + "://" + randFrom(r, "ab:/@ ", r.IntN(6)) + ":" +
			randFrom(r, "pw:/@ ", r.IntN(6)) + "@" + randFrom(r, "host:5432/db ", r.IntN(10))
	}
	return randFrom(r, "0123456789abcdefABCDEF", 8) + "-" + randFrom(r, "0123456789abcdef", 3+r.IntN(2)) + "-0000-1111-" + randFrom(r, "0123456789abcdef", 11+r.IntN(3))
}

var fragments = []string{
	" ", " ", "  ", "-", "_", ".", ":", "/", "@", "=", "'", "\"", "\n", "{", "}", "}}", "{{",
	"4111", "1111", "2026", "123-45-6789", "sk-ant-", "aws", "AWS", "secret", "access", "key",
	"postgres://", "postgresql://", "u:p@h", "f12", "o3", "p7.", "c9:", "сегодня", "Сегодня", "вчера", "today",
	"Heute", "MÄRZ", "März", "word", "Word", "ſ", "K", "İ", "1.2", "٣٤", "deadbeef-0000-1111-2222-333344445555",
	"несколько дней назад", "НЕСКОЛЬКО ДНЯ НАЗАД", "нᲃсколько", "пару недель назад", "ПАРЫ НЕДЕЛЬ НАЗАД", "ſecret",
	"Kelvin", "ǅǄǆ", "µΜμ", "\U00010400\U00010428", "ꙋᲈ", "ﬅﬆ", "ẛṡ", "ıI", "ΘϑθΣς", "AıT", "TODAY",
}

func genLookaround(r *rand.Rand) oracleCase {
	k := r.IntN(len(lookaroundPatterns))
	pattern, re := lookaroundPatterns[k], lookaroundCompiled[k]
	var b strings.Builder
	for range r.IntN(14) {
		switch r.IntN(5) {
		case 0:
			b.WriteString(randText(r, 4))
		case 1:
			b.WriteString(randFrom(r, "abcdefABCDEF0123456789xyzXYZ_-+/=", r.IntN(45)))
		case 2:
			b.WriteString(nearMatch(r))
		default:
			b.WriteString(fragments[r.IntN(len(fragments))])
		}
	}
	text := b.String()
	return oracleCase{"pyre.finditer", map[string]any{"pattern": pattern, "text": text}, func() any {
		out := []any{}
		for _, m := range re.FindIter(text, 0, -1) {
			groups := []any{}
			for i := 1; i <= m.NumGroups(); i++ {
				if g, ok := m.Group(i); ok {
					groups = append(groups, g)
				} else {
					groups = append(groups, nil)
				}
			}
			gd := map[string]any{}
			for name, i := range re.get().names {
				if g, ok := m.Group(i); ok {
					gd[name] = g
				} else {
					gd[name] = nil
				}
			}
			out = append(out, map[string]any{"span": []int{m.Start, m.End}, "group": m.Text(), "groups": groups, "groupdict": gd})
		}
		return out
	}}
}
