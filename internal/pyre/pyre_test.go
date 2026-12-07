package pyre

import (
	"reflect"
	"testing"
)

func TestClasses(t *testing.T) {
	for _, c := range []struct {
		r                  rune
		word, digit, space bool
	}{
		{'a', true, false, false},
		{'_', true, false, false},
		{'Я', true, false, false},
		{'7', true, true, false},
		{'٣', true, true, false},
		{'①', true, false, false},
		{'Ⅻ', true, false, false},
		{'\u0301', false, false, false},
		{'‿', false, false, false},
		{'\x1c', false, false, true},
		{'\u00a0', false, false, true},
		{'\u200b', false, false, false},
		{'😀', false, false, false},
	} {
		if IsWord(c.r) != c.word || IsDigit(c.r) != c.digit || IsSpace(c.r) != c.space {
			t.Errorf("%U: word %v digit %v space %v", c.r, IsWord(c.r), IsDigit(c.r), IsSpace(c.r))
		}
	}
}

func TestTokenizeQuery(t *testing.T) {
	for in, want := range map[string][]string{
		"":                       {},
		"...!?":                  {},
		"Hello, World!":          {"hello", "world"},
		"Grüße_aus 東京 ①②":        {"grüße_aus", "東京", "①②"},
		"e\u0301té":              {"e", "té"},
		"a\x1cb":                 {"a", "b"},
		"İSTANBUL":               {"i", "stanbul"},
		"what's up-to-date ΣΑΣ?": {"what", "s", "up", "to", "date", "σας"},
	} {
		if got := TokenizeQuery(in); !reflect.DeepEqual(got, want) {
			t.Errorf("TokenizeQuery(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestFindAllWords(t *testing.T) {
	if got := FindAllWords("a,b  c_d é\u0301x"); !reflect.DeepEqual(got, []string{"a", "b", "c_d", "é", "x"}) {
		t.Errorf("got %q", got)
	}
}

func spans(ms []*Match) [][2]int {
	out := [][2]int{}
	for _, m := range ms {
		out = append(out, [2]int{m.Start, m.End})
	}
	return out
}

func TestRegexpTranslation(t *testing.T) {
	for _, c := range []struct {
		pattern, text string
		want          [][2]int
	}{
		{`\b`, "ab cd", [][2]int{{0, 0}, {2, 2}, {3, 3}, {5, 5}}},
		{`\b`, "", [][2]int{}},
		{`\B`, "", [][2]int{}},
		{`\B`, "ab", [][2]int{{1, 1}}},
		{`\bмир\b`, "Привет мир!", [][2]int{{7, 10}}},
		{`\w+`, "е\u0301ж①", [][2]int{{0, 1}, {2, 4}}},
		{`[^\W_]+`, "a_b9", [][2]int{{0, 1}, {2, 4}}},
		{`\d+`, "x٣4①", [][2]int{{1, 3}}},
		{`\s+`, "a\x1c\x1db", [][2]int{{1, 3}}},
		{`|a`, "a", [][2]int{{0, 0}, {0, 1}, {1, 1}}},
		{`x*`, "axx", [][2]int{{0, 0}, {1, 3}, {3, 3}}},
		{`a\Z`, "a\n", [][2]int{}},
		{`a$`, "a\n", [][2]int{{0, 1}}},
		{`x{,2}y`, "xxxy", [][2]int{{1, 4}}},
		{`(?<!\})\}(?!\})`, "a}b}}c", [][2]int{{1, 2}}},
		{`\U0001F600+`, "😀😀a", [][2]int{{0, 2}}},
	} {
		re, err := Compile(c.pattern)
		if err != nil {
			t.Fatalf("Compile(%q): %v", c.pattern, err)
		}
		if got := spans(re.FindIter(c.text, 0, -1)); !reflect.DeepEqual(got, c.want) {
			t.Errorf("%q on %q: %v, want %v", c.pattern, c.text, got, c.want)
		}
	}
}

func TestRegexpIgnoreCase(t *testing.T) {
	for _, c := range []struct{ pattern, text, want string }{
		{`(?i)[a-z]`, "sSſkKKiIİıßσ", "sSſkKKiIİı"},
		{`(?i)s`, "sSſ$", "sSſ"},
		{`(?i)[^a-z]`, "sſıßσ", "ßσ"},
		{`(?i)σ`, "σΣςs", "σΣς"},
		{`(?i)с`, "сСᲃc", "сСᲃ"},
		{`(?i)[\w]`, "a-", "a"},
		{`(?is)a.b`, "A\nB", "A\nB"},
	} {
		got := ""
		for _, m := range MustCompile(c.pattern).FindIter(c.text, 0, -1) {
			got += m.Text()
		}
		if got != c.want {
			t.Errorf("%q on %q: %q, want %q", c.pattern, c.text, got, c.want)
		}
	}
}

func TestRegexpRejects(t *testing.T) {
	for _, p := range []string{`(?x)a b`, `(?a)\w`, `a(?i)b`, `(?i:a)`, `(?i)(a)\1`, `\N{DASH}`, `[a`, `\q`, `(?(1)a|b)`} {
		if _, err := Compile(p); err == nil {
			t.Errorf("Compile(%q) accepted", p)
		}
	}
}

func TestRegexpGroups(t *testing.T) {
	re := MustCompile(`(?P<a>x)(y)?(?P=a)`)
	m := re.Search("zxx", 0)
	if m == nil || m.Start != 1 || m.End != 3 {
		t.Fatalf("match %+v", m)
	}
	if g, ok := m.Group(1); !ok || g != "x" {
		t.Errorf("group 1 = %q %v", g, ok)
	}
	if _, ok := m.Group(2); ok {
		t.Error("group 2 participated")
	}
	if n, ok := re.GroupIndex("a"); !ok || n != 1 {
		t.Errorf("GroupIndex(a) = %d %v", n, ok)
	}
}

func TestRegexpPosEndpos(t *testing.T) {
	re := MustCompile(`(?<![a-z])[a-z]{2}(?![a-z])`)
	if got := spans(re.FindIter("abcd ef", 1, -1)); !reflect.DeepEqual(got, [][2]int{{5, 7}}) {
		t.Errorf("pos: %v", got)
	}
	if got := spans(re.FindIter("ab cdef", 0, 5)); !reflect.DeepEqual(got, [][2]int{{0, 2}, {3, 5}}) {
		t.Errorf("endpos: %v", got)
	}
	if m := re.Search("abc de", 1); m == nil || m.Start != 4 {
		t.Errorf("Search pos 1: %+v", m)
	}
}

func TestRegexpSub(t *testing.T) {
	re := MustCompile(`x*`)
	if got := re.Sub("abxd", 0, func(*Match) string { return "-" }); got != "-a-b--d-" {
		t.Errorf("Sub = %q", got)
	}
	if got := MustCompile(`\d`).Sub("1a2b3", 2, func(m *Match) string { return "<" + m.Text() + ">" }); got != "<1>a<2>b3" {
		t.Errorf("Sub count = %q", got)
	}
}
