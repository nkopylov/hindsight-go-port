package text2date

import (
	"context"
	"encoding/json"
	"fmt"
	"math"
	"math/rand/v2"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/nkopylov/hindsight-go-port/internal/harness/oracle"
	"github.com/nkopylov/hindsight-go-port/internal/harness/oracle/oracletest"
)

var phrases = []string{
	"today", "yesterday", "tomorrow", "last week", "next week", "this month", "last month", "3 days ago",
	"two years ago", "in 2019", "in May 2025", "on March 12", "last Friday", "last weekend", "since May",
	"before 2020", "after 2020", "in early 2024", "late March", "recently", "a while ago", "the other day",
	"last Christmas", "over Easter", "Ramadan", "Chinese New Year", "Q3", "the 90s", "between March and July",
	"in the last 6 months", "next 3 days", "around March 12 2024", "100 days ago", "and", "or", "what did I do",
	"notes from", "meeting", "wifi password", "Office 2019", "room 2024", "every Monday", "June said",
	"ayer", "la semana pasada", "el mes pasado", "gestern", "letzte Woche", "letzten Monat", "вчера",
	"на прошлой неделе", "в прошлом году", "hier", "la semaine dernière", "ieri", "l'anno scorso", "ontem",
	"semana passada", "昨天", "上周", "上个月", "去年", "春节", "先週", "去年の夏", "지난주", "작년", "الأسبوع الماضي",
	"أمس", "पिछले हफ्ते", "कल", "minggu lalu", "kemarin", "tuần trước", "hôm qua", "สัปดาห์ที่แล้ว", "เมื่อวาน",
	"2024-03-12", "12.03.2024", "03/12", "1999", "2150", "1850", "Q1 2025", "summer 2023", "the winter of last year",
	"?", ".", "!", "。", "\n", ",", "  ", "\t", "😀", "#tag", "(", ")", "-", "...",
}

var oddRunes = []rune("aeiouxyzäöüßабвгде0123456789 _-./:,'\"()!?。！？\n\t  　\x1c\x85年月日天前周中가ひカ😀́")

func genText(r *rand.Rand, maxParts int) string {
	var b strings.Builder
	for range 1 + r.IntN(maxParts) {
		if r.IntN(5) == 0 {
			for range 1 + r.IntN(6) {
				if r.IntN(8) == 0 {
					b.WriteRune(rune(0x20 + r.IntN(0x3000)))
				} else {
					b.WriteRune(oddRunes[r.IntN(len(oddRunes))])
				}
			}
		} else {
			w := phrases[r.IntN(len(phrases))]
			if r.IntN(6) == 0 {
				w = strings.ToUpper(w)
			}
			b.WriteString(w)
		}
		b.WriteString([]string{" ", " ", " ", "", ". ", "? ", "\n", "。"}[r.IntN(8)])
	}
	return b.String()
}

func genLongText(r *rand.Rand) string {
	var b strings.Builder
	for b.Len() < 200+r.IntN(1400) {
		switch r.IntN(6) {
		case 0:
			b.WriteString(strings.Repeat(string(oddRunes[r.IntN(len(oddRunes))]), 1+r.IntN(300)))
		case 1:
			b.WriteString(strings.Repeat("word ", 1+r.IntN(80)))
		default:
			b.WriteString(genText(r, 12))
		}
	}
	return b.String()
}

var zones = []string{"UTC", "Europe/Rome", "America/Argentina/Buenos_Aires", "Australia/Sydney", "Pacific/Auckland",
	"Asia/Tokyo", "Africa/Johannesburg", "America/Sao_Paulo", "Pacific/Kiritimati", "Pacific/Pago_Pago",
	"Etc/GMT+12", "Australia/ACT", "America/Santiago", "Asia/Kolkata", "America/New_York"}

// genAnchor is an anchor as Python's fromisoformat reads it and as Go reads it.
func genAnchor(r *rand.Rand, extreme bool) (string, time.Time) {
	var t time.Time
	switch {
	case extreme && r.IntN(3) == 0:
		years := []int{1, 2, 9, 10, 9990, 9998, 9999}
		t = time.Date(years[r.IntN(len(years))], time.Month(1+r.IntN(12)), 1+r.IntN(28), 12, 0, 0, 0, time.UTC)
		return t.Format("2006-01-02T15:04:05"), t
	case r.IntN(4) == 0:
		t = time.Date(1800+r.IntN(450), time.Month(1+r.IntN(12)), 1+r.IntN(28), r.IntN(24), r.IntN(60), 0, 0, time.UTC)
	default:
		t = time.Date(2020+r.IntN(10), time.January, 1, 0, 0, 0, 0, time.UTC).Add(time.Duration(r.Int64N(10 * 365 * 24 * int64(time.Hour))))
		t = t.Truncate(time.Second)
	}
	if r.IntN(3) == 0 {
		off := (r.IntN(29) - 14) * 3600
		t = t.In(time.FixedZone("", off))
		return t.Format("2006-01-02T15:04:05-07:00"), t
	}
	return t.Format("2006-01-02T15:04:05"), t
}

func pick(r *rand.Rand, xs ...string) string { return xs[r.IntN(len(xs))] }

func genN(r *rand.Rand) string {
	switch r.IntN(8) {
	case 0:
		return strconv.Itoa(r.IntN(24001) - 12000)
	case 1:
		return pick(r, "+2", "-0", "00", "٣", "١٢", "+", "-", "123456", "10000", "-10000", "10001", "x")
	default:
		return strconv.Itoa(r.IntN(9) - 4)
	}
}

func genYear(r *rand.Rand) string {
	if r.IntN(6) == 0 {
		return pick(r, "0000", "0001", "9999", "1899", "2199", "١٩٩٩", "12345", "999")
	}
	return strconv.Itoa(1800 + r.IntN(400))
}

func two(n int) string { return fmt.Sprintf("%02d", n) }

func genBase(r *rand.Rand) string {
	sel := func() string {
		return pick(r, "jan", "feb", "mar", "jun", "sep", "dec", "mon", "wed", "fri", "sun", "spring", "summer",
			"autumn", "winter", "q1", "q2", "q3", "q4", "weekend", "easter", "thanksgiving", "cny", "midautumn",
			"dragonboat", "ramadan", "eidfitr", "eidadha")
	}
	unit := func() string { return pick(r, "day", "week", "month", "quarter", "year", "decade") }
	switch r.IntN(15) {
	case 0:
		return "now"
	case 1, 2:
		return unit() + " " + genN(r)
	case 3:
		return genYear(r)
	case 4:
		return genYear(r) + "-" + two(r.IntN(14))
	case 5:
		return genYear(r) + "-" + two(r.IntN(14)) + "-" + two(r.IntN(33))
	case 6:
		return "*-" + two(r.IntN(14)) + "-" + two(r.IntN(33))
	case 7:
		return pick(r, "1990s", "2020s", "1800s", "2100s", "0000s", "١٩٩0s", "199s")
	case 8, 9:
		return sel()
	case 10:
		return sel() + " " + genN(r)
	case 11:
		return pick(r, "year "+genN(r), genYear(r)) + " " + pick(r, sel(), "now", "*-02-29", "*-"+two(r.IntN(14))+"-"+two(r.IntN(33)))
	case 12:
		return "week " + genN(r) + " " + pick(r, "mon", "sun", "weekend", "jan")
	case 13:
		return "month " + genN(r) + " day " + strconv.Itoa(r.IntN(33))
	}
	return pick(r, "", "foo", "..", "year", "week 1 2")
}

func genPeriod(r *rand.Rand) string {
	if r.IntN(4) == 0 {
		return pick(r, "early", "mid", "late", "h1", "h2", "around") + " " + genBase(r)
	}
	return genBase(r)
}

func genRange(r *rand.Rand) string {
	switch r.IntN(10) {
	case 0:
		return genPeriod(r) + " .. " + genPeriod(r)
	case 1:
		return pick(r, "", genPeriod(r)) + " .. " + pick(r, "", genPeriod(r))
	case 2:
		return pick(r, "before ", "after ") + genPeriod(r)
	case 3:
		return pick(r, "last ", "next ") + genN(r) + " " + pick(r, "day", "week", "month", "quarter", "year", "decade")
	case 4:
		return pick(r, "recent", "otherday", "while", "longago", "couple day", "few week", "couple month",
			"few month", "couple year", "few year", "few", "couple hour")
	}
	return genPeriod(r)
}

func genCode(r *rand.Rand) string {
	switch r.IntN(12) {
	case 0:
		return pick(r, "none", "", " ; ", "none ; none", "<unk>", ";", "now;now", "now ;; now")
	case 1:
		ws := make([]string, 1+r.IntN(5))
		for i := range ws {
			ws[i] = Vocab[r.IntN(len(Vocab))]
		}
		return strings.Join(ws, " ")
	}
	parts := make([]string, 1+r.IntN(3))
	for i := range parts {
		parts[i] = genRange(r)
	}
	return strings.Join(parts, pick(r, " ; ", ";", "  ;\t"))
}

type codeAnswer struct {
	Code       string
	Confidence float64
}

func (c *codeAnswer) UnmarshalJSON(b []byte) error {
	var v [2]json.RawMessage
	if err := json.Unmarshal(b, &v); err != nil {
		return err
	}
	if err := json.Unmarshal(v[0], &c.Code); err != nil {
		return err
	}
	return json.Unmarshal(v[1], &c.Confidence)
}

func runOracle(t *testing.T, pool *oracle.Pool, calls []oracle.BatchCall) []oracle.Result {
	t.Helper()
	res, err := pool.CallMany(context.Background(), calls, 200)
	if err != nil {
		t.Fatal(err)
	}
	return res
}

// TestOracle compares the port with text2date 0.1.3 on generated inputs (HS_ORACLE=1). Chunks,
// encode/decode and resolve must agree exactly. Model answers (code, parse, analyze) may differ
// where float32 summation order flips an argmax or the confidence threshold: such cases are
// counted and logged with Go's logit margin, and fail the test above 0.5% of cases.
func TestOracle(t *testing.T) {
	n := oracletest.Cases(t)
	pool := oracletest.Pool(t, oracle.Options{Procs: 4, Env: []string{"HS_ORACLE_NAMESPACES=ns_text2date"}})
	p, err := Default()
	if err != nil {
		t.Fatal(err)
	}
	exact := func(name string, gen func(r *rand.Rand) (oracle.BatchCall, func() any)) {
		t.Run(name, func(t *testing.T) {
			r := oracletest.Rand(t)
			calls := make([]oracle.BatchCall, n)
			wants := make([]func() any, n)
			for i := range n {
				calls[i], wants[i] = gen(r)
			}
			bad := 0
			for i, res := range runOracle(t, pool, calls) {
				want, _ := json.Marshal(wants[i]())
				if res.Err != nil || !jsonEqual(want, res.Raw) {
					bad++
					args, _ := json.Marshal(calls[i].Args)
					t.Errorf("%s %s\npython %s %v\ngo     %s", calls[i].Fn, args, res.Raw, res.Err, want)
					if bad >= 10 {
						t.Fatal("stopping after 10 mismatches")
					}
				}
			}
			t.Logf("%d cases, %d mismatches", n, bad)
		})
	}
	exact("Chunks", func(r *rand.Rand) (oracle.BatchCall, func() any) {
		text := genLongText(r)
		if r.IntN(4) == 0 {
			text = genText(r, 10)
		}
		return oracle.BatchCall{Fn: "text2date.chunks", Args: map[string]any{"text": text}},
			func() any { return append([]string{}, Chunks(text)...) }
	})
	exact("EncodeCode", func(r *rand.Rand) (oracle.BatchCall, func() any) {
		code := genCode(r)
		return oracle.BatchCall{Fn: "text2date.encode_code", Args: map[string]any{"code": code}},
			func() any { return append([]int{}, EncodeCode(code)...) }
	})
	exact("DecodeCode", func(r *rand.Rand) (oracle.BatchCall, func() any) {
		ids := make([]int, r.IntN(8))
		for i := range ids {
			ids[i] = r.IntN(len(Vocab))
		}
		return oracle.BatchCall{Fn: "text2date.decode_code", Args: map[string]any{"ids": ids}},
			func() any { return DecodeCode(ids) }
	})
	exact("Resolve", func(r *rand.Rand) (oracle.BatchCall, func() any) {
		code := genCode(r)
		iso, anchor := genAnchor(r, true)
		tz := "UTC"
		if anchor.Year() > 10 && anchor.Year() < 9990 {
			tz = zones[r.IntN(len(zones))]
		}
		return oracle.BatchCall{Fn: "text2date.resolve", Args: map[string]any{"code": code, "anchor": iso, "tz": tz}},
			func() any {
				rs, err := Resolve(code, anchor, tz)
				if err != nil {
					return err.Error()
				}
				return rangesJSON(rs)
			}
	})

	model := func(name string, gen func(r *rand.Rand) (oracle.BatchCall, func(raw json.RawMessage) (bool, string))) {
		t.Run(name, func(t *testing.T) {
			r := oracletest.Rand(t)
			calls := make([]oracle.BatchCall, n)
			checks := make([]func(json.RawMessage) (bool, string), n)
			for i := range n {
				calls[i], checks[i] = gen(r)
			}
			bad := 0
			for i, res := range runOracle(t, pool, calls) {
				if res.Err != nil {
					t.Fatalf("%s: python raised %v", calls[i].Fn, res.Err)
				}
				if ok, detail := checks[i](res.Raw); !ok {
					bad++
					args, _ := json.Marshal(calls[i].Args)
					t.Logf("difference %s %s\npython %s\n%s", calls[i].Fn, args, res.Raw, detail)
				}
			}
			t.Logf("%d cases, %d differences (%.3f%%)", n, bad, 100*float64(bad)/float64(n))
			if float64(bad) > 0.005*float64(n) {
				t.Errorf("%d differences in %d cases, over 0.5%%", bad, n)
			}
		})
	}
	model("Code", func(r *rand.Rand) (oracle.BatchCall, func(json.RawMessage) (bool, string)) {
		text := genText(r, 8)
		if r.IntN(10) == 0 {
			text = genLongText(r)
		}
		return oracle.BatchCall{Fn: "text2date.code", Args: map[string]any{"text": text}},
			func(raw json.RawMessage) (bool, string) {
				var py codeAnswer
				if err := json.Unmarshal(raw, &py); err != nil {
					return false, err.Error()
				}
				var m []float32
				code, conf := p.code(text, &m)
				minM := float32(0)
				if len(m) > 0 {
					minM = slices.Min(m)
				}
				ok := code == py.Code && math.Abs(conf-py.Confidence) <= 1e-4
				return ok, fmt.Sprintf("go     [%q, %v], smallest logit margin %.4g", code, conf, minM)
			}
	})
	model("Parse", func(r *rand.Rand) (oracle.BatchCall, func(json.RawMessage) (bool, string)) {
		text := genText(r, 8)
		if r.IntN(10) == 0 {
			text = genLongText(r)
		}
		iso, anchor := genAnchor(r, false)
		tz := zones[r.IntN(len(zones))]
		mc := []float64{0.5, 0.5, 0.5, 0, 0.9, 0.95}[r.IntN(6)]
		return oracle.BatchCall{Fn: "text2date.parse", Args: map[string]any{"text": text, "anchor": iso, "tz": tz, "min_confidence": mc}},
			func(raw json.RawMessage) (bool, string) {
				rs, err := p.Parse(text, anchor, tz, mc)
				if err != nil {
					return false, err.Error()
				}
				want, _ := json.Marshal(rangesJSON(rs))
				return jsonEqual(want, raw), "go     " + string(want)
			}
	})
	model("Analyze", func(r *rand.Rand) (oracle.BatchCall, func(json.RawMessage) (bool, string)) {
		text := genText(r, 6)
		iso, ref := genAnchor(r, false)
		return oracle.BatchCall{Fn: "text2date.analyze", Args: map[string]any{"query": text, "ref": iso}},
			func(raw json.RawMessage) (bool, string) {
				w := analyzeWindow(p, text, ref)
				want, _ := json.Marshal(w)
				return jsonEqual(want, raw), "go     " + string(want)
			}
	})
}

// analyzeWindow is Text2DateQueryAnalyzer.analyze as temporal.Text2DateAnalyzer runs it, in the
// oracle's ISO form.
func analyzeWindow(p *Parser, query string, ref time.Time) []string {
	anchor := time.Date(ref.Year(), ref.Month(), ref.Day(), ref.Hour(), ref.Minute(), ref.Second(), 0, time.UTC)
	rs, err := p.Parse(query, anchor, "UTC", DefaultMinConfidence)
	if err != nil || len(rs) == 0 || rs[0].Start == 0 || rs[0].End == 0 {
		return nil
	}
	return []string{rs[0].Start.String() + "T00:00:00", rs[0].End.String() + "T23:59:59.999999"}
}

func jsonEqual(a, b []byte) bool {
	var x, y any
	if json.Unmarshal(a, &x) != nil || json.Unmarshal(b, &y) != nil {
		return false
	}
	ja, _ := json.Marshal(x)
	jb, _ := json.Marshal(y)
	return string(ja) == string(jb)
}
