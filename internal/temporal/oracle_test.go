package temporal

import (
	"context"
	"encoding/json"
	"errors"
	"math/rand/v2"
	"strings"
	"testing"
	"time"

	"github.com/nkopylov/hindsight-go-port/internal/harness/oracle"
	"github.com/nkopylov/hindsight-go-port/internal/harness/oracle/oracletest"
	"github.com/nkopylov/hindsight-go-port/internal/pyfmt"
)

var fuzzWords = []string{
	"yesterday", "Yesterday", "ayer", "ieri", "hier", "gestern", "вчера", "Вчера", "позавчера", "today", "TODAY", "hoy",
	"oggi", "aujourd'hui", "aujourdhui", "heute", "сегодня", "a couple of days ago", "couple days ago", "a few days ago",
	"few weeks ago", "a couple weeks ago", "few months ago", "couple of months ago", "пару дней назад", "пары дня назад",
	"несколько дней назад", "пару недель назад", "несколько недель назад", "пару месяцев назад", "несколько месяцев назад",
	"last week", "last  week", "la semana pasada", "la settimana scorsa", "la semaine dernière", "letzte Woche",
	"на прошлой неделе", "прошлая неделя", "last month", "el mes pasado", "il mese scorso", "le mois dernier",
	"letzten Monat", "в прошлом месяце", "прошлый месяц", "last year", "el año pasado", "l'anno scorso",
	"l'année dernière", "letztes Jahr", "в прошлом году", "прошлый год", "last weekend", "le week-end dernier",
	"letztes Wochenende", "на прошлых выходных", "прошлые выходные", "january", "January", "enero", "janvier", "Januar",
	"января", "январь", "february", "févr", "février", "Februar", "февраля", "march", "März", "Marz", "марта", "март",
	"april", "апреля", "may", "May", "mayo", "mai", "мая", "май", "june", "juni", "июня", "july", "Juli", "июля",
	"august", "août", "августа", "september", "сентября", "october", "Oktober", "октября", "november", "ноября",
	"december", "décembre", "Dezember", "декабря", "in", "during", "throughout", "year", "en", "durante", "año", "nel",
	"anno", "dans", "pendant", "année", "im", "während", "jahr", "в", "с", "2019", "2024", "1999", "0000", "8080",
	"1890", "2050", "2150", "5", "13", "03", "31", "2024-05-01", "12/05", "15.03.2024", "10am", "15:30", "next", "this",
	"ago", "week", "weeks", "days", "night", "noon", "monday", "Friday", "tomorrow", "now", "quarter", "port", "ticket",
	"since", "from", "-", "/", ".", ",", "'", "’", "!", "?", "(", ")", "_", "２０１９", "２", "٢٠٢٤", "१९९९", "ﬁ", "K", "ſ",
	"İ", "ß", "ẞ", "Ё", "é", "é", "́", " ", " ", "\t", "\n", "昨天", "今天", "上周", "去年", "月", "年",
	"号", "天", "前", "后", "三月", "2024年", "東京", "カレンダー", "😀", "utc", "UTC+05:30", "+03", "-05:00", "est", "EST",
	"eat", "cat", "art", "msk", "cet", "z", "zzz", "Uhr", "um", "vor", "через", "назад", "двадцать", "первое", "полчаса",
	"tonight", "midnight", "12 noon", "a.m.", "p.m.", "in the morning", "3 days later", "thirteen days", "twenty-one years",
	"[FROM]", "jan.", "Sept.", "a", "an", "one", "zwei", "drei", "fünf", "funf",
}

var fuzzRunes = []rune("aeiouxyzäöüßабвгдеёжзийклмнопрстуфхцчшщъыьэюя0123456789 _-./:,'\"()[]{}+@|;…!?¡¿·" +
	"ÀÉÎÕÜçñøåœÆĳſKİıΣσςΩ①²½Ⅻ٣۴७๓̀́̈\u200b\u200d 　 \x1c\x85\x00가ひカー中年月日天前")

func randRune(r *rand.Rand) rune {
	switch r.IntN(10) {
	case 0:
		return rune(r.IntN(0x3000))
	case 1:
		for {
			c := rune(r.IntN(0x110000))
			if c < 0xD800 || c > 0xDFFF {
				return c
			}
		}
	default:
		return fuzzRunes[r.IntN(len(fuzzRunes))]
	}
}

func genFuzzText(r *rand.Rand) string {
	var b strings.Builder
	for range r.IntN(8) {
		switch r.IntN(4) {
		case 0:
			for range 1 + r.IntN(4) {
				b.WriteRune(randRune(r))
			}
		default:
			w := fuzzWords[r.IntN(len(fuzzWords))]
			switch r.IntN(6) {
			case 0:
				w = pyfmt.Upper(w)
			case 1:
				w = pyfmt.Title(w)
			}
			b.WriteString(w)
		}
		switch r.IntN(5) {
		case 0:
		case 1:
			b.WriteString(string(" \t\n.,-/"[r.IntN(7)]))
		default:
			b.WriteByte(' ')
		}
	}
	return b.String()
}

var fuzzZones = []*time.Location{naive, naive, naive, time.UTC, time.FixedZone("", 3600), time.FixedZone("", -5*3600),
	time.FixedZone("", 5*3600+45*60), time.FixedZone("", 14*3600)}

func genRef(r *rand.Rand) time.Time {
	loc := fuzzZones[r.IntN(len(fuzzZones))]
	year := 1900 + r.IntN(201)
	switch r.IntN(50) {
	case 0:
		year = 1 + r.IntN(2)
	case 1:
		year = 9998 + r.IntN(2)
	case 2:
		year = 100 + r.IntN(30)
	}
	t := time.Date(year, time.Month(1+r.IntN(12)), 1+r.IntN(31), r.IntN(24), r.IntN(60), r.IntN(60), r.IntN(1000000)*1000, loc)
	if r.IntN(4) == 0 {
		t = time.Date(year, time.Month(1+r.IntN(12)), 1, 0, 0, 0, 0, loc).AddDate(0, 0, -r.IntN(2))
		if t.Year() < 1 {
			t = time.Date(1, 1, 1, 0, 0, 0, 0, loc)
		}
	}
	return t
}

type fuzzCase struct {
	fn   string
	args map[string]any
	run  func(raw json.RawMessage, perr *oracle.Error) (ok, skip bool, got string)
}

func want[T any](local func() T) func(json.RawMessage, *oracle.Error) (bool, bool, string) {
	return func(raw json.RawMessage, perr *oracle.Error) (bool, bool, string) {
		g := local()
		gb, _ := json.Marshal(g)
		if perr != nil {
			return false, false, string(gb)
		}
		var p T
		if err := json.Unmarshal(raw, &p); err != nil {
			return false, false, string(gb)
		}
		pb, _ := json.Marshal(p)
		return string(pb) == string(gb), false, string(gb)
	}
}

func genExtractPeriod(r *rand.Rand) fuzzCase {
	q, ref := genFuzzText(r), genRef(r)
	if r.IntN(2) == 0 {
		q = pyfmt.Lower(q)
	}
	return fuzzCase{"temporal.extract_period", map[string]any{"query": q, "ref": pyfmt.Isoformat(ref)},
		func(raw json.RawMessage, perr *oracle.Error) (bool, bool, string) {
			p, err := ExtractPeriod(q, ref)
			got := periodJSON(p)
			var pe *PyError
			if errors.As(err, &pe) {
				got = "raise " + pe.Class
			}
			if perr != nil {
				return pe != nil && pe.Class == perr.Class, false, got
			}
			var res struct {
				Period  json.RawMessage `json:"period"`
				Chinese bool            `json:"chinese"`
			}
			if json.Unmarshal(raw, &res) != nil {
				return false, false, got
			}
			if res.Chinese {
				return true, true, got
			}
			var norm any
			_ = json.Unmarshal(res.Period, &norm)
			nb, _ := json.Marshal(norm)
			return err == nil && string(nb) == got, false, got
		}}
}

func genCanScore(r *rand.Rand) fuzzCase {
	q := genFuzzText(r)
	return fuzzCase{"temporal.query_can_score", map[string]any{"query": q}, want(func() bool { return QueryCanScore(q) })}
}

func genMatchScore(r *rand.Rand) fuzzCase {
	t := genFuzzText(r)
	return fuzzCase{"temporal.date_match_score", map[string]any{"text": t}, want(func() int { return DateMatchScore(t) })}
}

func genEmbedded(r *rand.Rand) fuzzCase {
	q := genFuzzText(r)
	rs := []rune(q)
	t := genFuzzText(r)
	if len(rs) > 0 && r.IntN(3) > 0 {
		i := r.IntN(len(rs))
		t = string(rs[i : i+r.IntN(min(4, len(rs)-i)+1)])
	}
	return fuzzCase{"temporal.is_embedded_cjk_dateparser_match", map[string]any{"query": q, "text": t},
		want(func() bool { return IsEmbeddedCJKMatch(q, t) })}
}

func genBestLanguage(an *Analyzer) func(r *rand.Rand) fuzzCase {
	return func(r *rand.Rand) fuzzCase {
		t := genFuzzText(r)
		return fuzzCase{"temporal.best_language", map[string]any{"text": t}, want(func() *string {
			if l, ok := an.BestLanguage(t); ok {
				return &l
			}
			return nil
		})}
	}
}

func genPopTZ(r *rand.Rand) fuzzCase {
	t := pyfmt.Lower(genFuzzText(r))
	return fuzzCase{"temporal.pop_tz_offset_from_string", map[string]any{"text": t}, want(func() string { return popTZ(t) })}
}

func genCount(an *Analyzer) func(r *rand.Rand) fuzzCase {
	return func(r *rand.Rand) fuzzCase {
		l := an.locales[r.IntN(len(an.locales))]
		t := normalizeUnicode(pyfmt.Lower(genFuzzText(r)))
		return fuzzCase{"temporal.count_applicability", map[string]any{"text": t, "language": l.code},
			want(func() [2]int { return l.countApplicability(t) })}
	}
}

func TestOracle(t *testing.T) {
	n := oracletest.Cases(t)
	pool := oracletest.Pool(t, oracle.Options{})
	an, err := NewAnalyzer([]string{"en", "ru", "de"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	for _, tg := range []struct {
		name string
		gen  func(*rand.Rand) fuzzCase
	}{
		{"ExtractPeriod", genExtractPeriod},
		{"QueryCanScore", genCanScore},
		{"DateMatchScore", genMatchScore},
		{"IsEmbeddedCJK", genEmbedded},
		{"BestLanguage", genBestLanguage(an)},
		{"PopTZ", genPopTZ},
		{"CountApplicability", genCount(an)},
	} {
		t.Run(tg.name, func(t *testing.T) {
			r := oracletest.Rand(t)
			cases := make([]fuzzCase, n)
			calls := make([]oracle.BatchCall, n)
			for i := range n {
				cases[i] = tg.gen(r)
				calls[i] = oracle.BatchCall{Fn: cases[i].fn, Args: cases[i].args}
			}
			res, err := pool.CallMany(context.Background(), calls, 250)
			if err != nil {
				t.Fatal(err)
			}
			mismatches, skipped := 0, 0
			for i, p := range res {
				ok, skip, got := cases[i].run(p.Raw, p.Err)
				if skip {
					skipped++
					continue
				}
				if !ok {
					mismatches++
					args, _ := json.Marshal(cases[i].args)
					pyAns := string(p.Raw)
					if p.Err != nil {
						pyAns = "raise " + p.Err.Class + ": " + p.Err.Msg
					}
					t.Errorf("%s\nargs   %s\npython %s\ngo     %s", cases[i].fn, args, pyAns, got)
					if mismatches >= 10 {
						t.Fatal("stopping after 10 mismatches")
					}
				}
			}
			t.Logf("%d cases, %d mismatches, %d decided by the Chinese rules (P3-D2, not compared)", n, mismatches, skipped)
		})
	}
}
