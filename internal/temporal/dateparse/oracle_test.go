package dateparse

import (
	"context"
	"encoding/json"
	"math/rand/v2"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nkopylov/hindsight-go-port/internal/harness/oracle"
	"github.com/nkopylov/hindsight-go-port/internal/harness/oracle/oracletest"
	"github.com/nkopylov/hindsight-go-port/internal/pyfmt"
	"github.com/nkopylov/hindsight-go-port/internal/temporal"
)

func pick(r *rand.Rand, xs ...string) string { return xs[r.IntN(len(xs))] }

var (
	wordWeekdays = []string{"monday", "tuesday", "wednesday", "thursday", "friday", "saturday", "sunday",
		"mon", "tue", "tues", "wed", "thu", "thurs", "fri", "sat", "sun"}
	wordMonths = []string{"january", "february", "march", "april", "may", "june", "july", "august", "september",
		"october", "november", "december", "jan", "feb", "mar", "apr", "jun", "jul", "aug", "sep", "sept", "oct",
		"nov", "dec"}
	wordOnes  = []string{"one", "two", "three", "four", "five", "six", "seven", "eight", "nine"}
	wordTeens = []string{"ten", "eleven", "twelve", "thirteen", "fourteen", "fifteen", "sixteen", "seventeen",
		"eighteen", "nineteen"}
	wordTens  = []string{"twenty", "thirty", "forty", "fifty", "sixty", "seventy", "eighty", "ninety"}
	wordUnits = []string{"second", "minute", "hour", "day", "week", "fortnight", "month", "year", "decade", "century"}
	wordOrds  = []string{"first", "second", "third", "fourth", "fifth", "tenth", "twelfth", "twentieth",
		"twenty-first", "thirty-first"}
)

func wordNumber(r *rand.Rand) string {
	switch r.IntN(9) {
	case 0:
		return pick(r, wordOnes...)
	case 1, 2:
		return pick(r, wordTeens...)
	case 3:
		return pick(r, wordTens...)
	case 4, 5:
		return pick(r, wordTens...) + pick(r, "-", " ", "") + pick(r, wordOnes...)
	case 6:
		return pick(r, "a", "an", "one", "a couple of", "couple of", "a couple", "a few", "few", "several", "half a")
	case 7:
		return pick(r, "1", "2", "3", "7", "10", "13", "21", "45", "99", "100")
	}
	return pick(r, "two", "three", "a", "an")
}

func wordUnit(r *rand.Rand, num string) string {
	u := pick(r, wordUnits...)
	if num == "a" || num == "an" || num == "one" || num == "1" || num == "half a" || r.IntN(5) == 0 {
		return u
	}
	if u == "century" {
		return "centuries"
	}
	return u + "s"
}

func genWordExpr(r *rand.Rand) string {
	switch r.IntN(14) {
	case 0:
		return pick(r, "yesterday", "today", "tomorrow", "now", "right now", "the day before yesterday",
			"day before yesterday", "the day after tomorrow", "tonight", "last night", "this morning",
			"this afternoon", "this evening", "this night", "yesterday morning", "yesterday afternoon",
			"yesterday evening", "yesterday night", "tomorrow morning", "tomorrow night", "noon", "midnight",
			"at noon", "at midnight", "today at noon", "in the morning", "in the evening", "earlier today")
	case 1, 2:
		return pick(r, "last", "next", "this", "on", "past", "previous", "coming", "") + " " + pick(r, wordWeekdays...)
	case 3, 4:
		num := wordNumber(r)
		u := wordUnit(r, num)
		switch r.IntN(5) {
		case 0:
			return "in " + num + " " + u
		case 1:
			return num + " " + u + pick(r, " later", " before", " after", " back", " earlier")
		}
		return num + " " + u + " ago"
	case 5:
		return pick(r, "last", "next", "this", "past", "previous", "coming", "the last", "the past") + " " +
			pick(r, "week", "month", "year", "fortnight", "century", "decade", "weekend", "quarter", "hour",
				"minute", "day", "night", "morning")
	case 6:
		return pick(r, "in", "last", "this", "next", "since", "") + " " + pick(r, wordMonths...)
	case 7:
		m := pick(r, wordMonths...)
		switch r.IntN(3) {
		case 0:
			return m + " " + pick(r, wordOrds...)
		case 1:
			return "the " + pick(r, wordOrds...) + " of " + m
		}
		return "on " + pick(r, wordOrds...) + " " + m
	case 8:
		h := pick(r, append(wordOnes, "ten", "eleven", "twelve", "1", "3", "7", "10", "11", "12")...)
		return pick(r, "at ", "", "around ", "by ") + h + pick(r, "am", " am", "pm", " pm", " a.m.", " p.m.",
			" o'clock", "", ":30", ":30pm", " in the morning", " tonight")
	case 9:
		return pick(r, "between ", "from ", "") + genSimpleWord(r) + pick(r, " and ", " to ", " or ", " - ") +
			genSimpleWord(r)
	case 10:
		return pick(r, "since ", "until ", "before ", "after ", "by ", "during ", "over ") + genSimpleWord(r)
	case 11:
		return genSimpleWord(r) + " " + genSimpleWord(r)
	case 12:
		return pick(r, "вчера", "позавчера", "сегодня", "завтра", "на прошлой неделе", "в прошлую пятницу",
			"два дня назад", "три недели назад", "пару дней назад", "в понедельник", "прошлым летом", "утром",
			"gestern", "vorgestern", "heute", "morgen", "letzte Woche", "letzten Freitag", "vor zwei Tagen",
			"vor drei Wochen", "am Montag", "heute Morgen", "vor einem Jahr", "nächste Woche")
	}
	return pick(r, "a fortnight ago", "a century ago", "fortnight ago", "two centuries ago", "last century",
		"this century", "the past fortnight", "the other day", "a while ago", "recently", "lately", "ages ago",
		"the weekend", "this weekend", "last weekend", "over the weekend", "end of last month", "beginning of the year")
}

func genSimpleWord(r *rand.Rand) string {
	switch r.IntN(4) {
	case 0:
		return pick(r, "yesterday", "today", "tomorrow", "tonight", "this morning", "noon")
	case 1:
		return pick(r, "last ", "next ", "this ", "") + pick(r, wordWeekdays...)
	case 2:
		num := wordNumber(r)
		return num + " " + wordUnit(r, num) + " ago"
	}
	return pick(r, wordMonths...)
}

func genWordQuery(r *rand.Rand) string {
	e := genWordExpr(r)
	switch r.IntN(6) {
	case 0:
		e = pyfmt.Title(e)
	case 1:
		e = pyfmt.Upper(e)
	}
	switch r.IntN(10) {
	case 0, 1, 2:
		return e
	case 3:
		return "what did I do " + e + pick(r, "", "?", ".")
	case 4:
		return e + pick(r, " I met Alice at the cafe", ", we talked about the trip", ": groceries, gym")
	case 5:
		return "Who called me " + e + "?"
	case 6:
		return "notes from " + e + " about the project"
	case 7:
		return "my meeting with Bob " + e + ", and the follow-up " + genSimpleWord(r)
	case 8:
		return "remind me what happened " + e + " at work"
	}
	return e + " " + genWordExpr(r)
}

var oracleZones = []*time.Location{pyfmt.Naive, pyfmt.Naive, pyfmt.Naive, time.UTC, time.FixedZone("", 3600),
	time.FixedZone("", -5*3600)}

func genWordRef(r *rand.Rand) time.Time {
	loc := oracleZones[r.IntN(len(oracleZones))]
	y, m := 1995+r.IntN(41), time.Month(1+r.IntN(12))
	switch r.IntN(6) {
	case 0:
		return time.Date(y, m, 1, 0, 0, 0, 0, loc).AddDate(0, 0, -r.IntN(2))
	case 1:
		return time.Date(2024, 2, 28+r.IntN(2), 23, 59, 59, 999999000, loc)
	}
	return time.Date(y, m, 1+r.IntN(28), r.IntN(24), r.IntN(60), r.IntN(60), r.IntN(1000000)*1000, loc)
}

type stagedMatch struct {
	Span string `json:"span"`
	Date string `json:"date"`
}

type staged struct {
	Path          string        `json:"path"`
	BestLanguage  *string       `json:"best_language"`
	Matches       []stagedMatch `json:"matches"`
	DateparserErr bool          `json:"dateparser_error"`
	Err           bool          `json:"error"`
	Window        []string      `json:"window"`
}

func goStaged(an *temporal.Analyzer, q string, ref time.Time) staged {
	a := an.Analyze(q, ref)
	s := staged{Path: string(a.Path), DateparserErr: a.DateparserErr != nil, Err: a.Err != nil, Window: windowStrings(a.Window)}
	if l, ok := an.BestLanguage(an.PreprocessText(q)); ok {
		s.BestLanguage = &l
	}
	if a.Path == temporal.PathDateparser {
		s.Matches = []stagedMatch{}
		for _, m := range a.Matches {
			s.Matches = append(s.Matches, stagedMatch{m.Span, pyfmt.Isoformat(m.Date)})
		}
	}
	return s
}

func pyStaged(raw json.RawMessage) (staged, error) {
	var p struct {
		staged
		DateparserErr *string `json:"dateparser_error"`
		Err           *string `json:"error"`
	}
	if err := json.Unmarshal(raw, &p); err != nil {
		return staged{}, err
	}
	s := p.staged
	s.DateparserErr, s.Err = p.DateparserErr != nil, p.Err != nil
	return s, nil
}

func equalStaged(a, b staged) bool {
	ab, _ := json.Marshal(a)
	bb, _ := json.Marshal(b)
	return string(ab) == string(bb)
}

var soupTokens = []string{"yesterday", "today", "tomorrow", "tonight", "morning", "evening", "night", "noon",
	"midnight", "now", "ago", "in", "on", "at", "of", "the", "a", "an", "and", "or", "to", "from", "between", "since",
	"last", "next", "this", "past", "previous", "week", "weeks", "month", "months", "year", "years", "day", "days",
	"hour", "hours", "minute", "fortnight", "century", "decade", "weekend", "monday", "fri", "sunday", "march", "may",
	"sept", "december", "first", "second", "third", "twenty", "one", "two", "thirteen", "ninety-nine", "couple",
	"few", "am", "pm", "a.m.", "o'clock", "3", "11", "31", "2024", "1999", "15.01.2024", "10:30", "12/05", "5th",
	"вчера", "неделе", "прошлой", "назад", "дня", "марта", "в", "gestern", "letzte", "Woche", "vor", "Tagen", "März",
	"am", "um", "Uhr", "I", "met", "Bob", "meeting", "project", ",", ".", "-", "?", ":", "(", ")"}

func genSoupQuery(r *rand.Rand) string {
	var b strings.Builder
	for i := range 1 + r.IntN(7) {
		if i > 0 {
			b.WriteString(pick(r, " ", " ", " ", "", ", ", "-", "."))
		}
		w := pick(r, soupTokens...)
		if r.IntN(6) == 0 {
			w = pyfmt.Title(w)
		}
		b.WriteString(w)
	}
	return b.String()
}

// TestOracleWords compares the whole analyzer with Python on generated queries: "words" are word
// date expressions (relative days, weekday modifiers, quantities in words, fortnight/century,
// parts of the day, times, joined expressions) in sentences; "soup" strings date tokens together
// to exercise how spans are split and joined.
func TestOracleWords(t *testing.T) {
	t.Setenv("TZ", "UTC") // P3-D3: a bare Unix timestamp is read in the host timezone by the oracle, in UTC here
	n := oracletest.Cases(t)
	pool := oracletest.Pool(t, oracle.Options{})
	an, err := temporal.NewAnalyzer([]string{"en", "ru", "de"}, Searcher{})
	if err != nil {
		t.Fatal(err)
	}
	for _, tg := range []struct {
		name string
		gen  func(*rand.Rand) string
	}{{"words", genWordQuery}, {"soup", genSoupQuery}} {
		t.Run(tg.name, func(t *testing.T) { runStaged(t, pool, an, n, tg.gen) })
	}
}

func runStaged(t *testing.T, pool *oracle.Pool, an *temporal.Analyzer, n int, gen func(*rand.Rand) string) {
	r := oracletest.Rand(t)
	type wc struct {
		q   string
		ref time.Time
	}
	cases := make([]wc, n)
	calls := make([]oracle.BatchCall, n)
	for i := range n {
		cases[i] = wc{gen(r), genWordRef(r)}
		calls[i] = oracle.BatchCall{Fn: "temporal.analyze_staged",
			Args: map[string]any{"query": cases[i].q, "ref": pyfmt.Isoformat(cases[i].ref)}}
	}
	res, err := pool.CallMany(context.Background(), calls, 250)
	if err != nil {
		t.Fatal(err)
	}
	mismatches, paths, withWindow := 0, map[string]int{}, 0
	for i, p := range res {
		if p.Err != nil {
			t.Fatalf("%q ref %s: python raised %s: %s", cases[i].q, pyfmt.Isoformat(cases[i].ref), p.Err.Class, p.Err.Msg)
		}
		want, err := pyStaged(p.Raw)
		if err != nil {
			t.Fatal(err)
		}
		paths[want.Path]++
		if want.Window != nil {
			withWindow++
		}
		got := goStaged(an, cases[i].q, cases[i].ref)
		if equalStaged(got, want) {
			continue
		}
		mismatches++
		gb, _ := json.Marshal(got)
		pb, _ := json.Marshal(want)
		t.Errorf("%q ref %s\npython %s\ngo     %s", cases[i].q, pyfmt.Isoformat(cases[i].ref), pb, gb)
		if mismatches >= 10 {
			t.Fatal("stopping after 10 mismatches")
		}
	}
	keys := make([]string, 0, len(paths))
	for k := range paths {
		keys = append(keys, k)
	}
	slices.Sort(keys)
	var b strings.Builder
	for _, k := range keys {
		b.WriteString(k + "=" + itoa(paths[k]) + " ")
	}
	t.Logf("%d cases, %d mismatches; paths %s; %d with a window", n, mismatches, b.String(), withWindow)
}
