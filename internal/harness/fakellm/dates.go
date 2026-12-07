package fakellm

import (
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/nkopylov/hindsight-go-port/internal/pyfmt"
)

// dateSpan is an explicit date found in a sentence: [start, end] in whole days, and the text.
type dateSpan struct {
	start, end time.Time
	text       string
}

func (d dateSpan) iso() (string, string) {
	return d.start.Format("2006-01-02"), d.end.Format("2006-01-02")
}

var monthNames = func() map[string]time.Month {
	m := map[string]time.Month{}
	en := []string{"january", "february", "march", "april", "may", "june", "july", "august", "september", "october", "november", "december"}
	de := []string{"januar", "februar", "märz", "april", "mai", "juni", "juli", "august", "september", "oktober", "november", "dezember"}
	ruNom := []string{"январь", "февраль", "март", "апрель", "май", "июнь", "июль", "август", "сентябрь", "октябрь", "ноябрь", "декабрь"}
	ruGen := []string{"января", "февраля", "марта", "апреля", "мая", "июня", "июля", "августа", "сентября", "октября", "ноября", "декабря"}
	ruPrep := []string{"январе", "феврале", "марте", "апреле", "мае", "июне", "июле", "августе", "сентябре", "октябре", "ноябре", "декабре"}
	for i := range 12 {
		mo := time.Month(i + 1)
		for _, names := range [][]string{en, de, ruNom, ruGen, ruPrep} {
			m[names[i]] = mo
		}
		if i != 4 {
			m[en[i][:3]] = mo
		}
	}
	m["sept"] = time.September
	m["jänner"] = time.January
	return m
}()

var monthAlt = func() string {
	names := make([]string, 0, len(monthNames))
	for n := range monthNames {
		names = append(names, regexp.QuoteMeta(n))
	}
	slices.SortFunc(names, func(a, b string) int {
		if len(a) != len(b) {
			return len(b) - len(a)
		}
		return strings.Compare(a, b)
	})
	return strings.Join(names, "|")
}()

const (
	wordStart = `(?:^|[^\p{L}\p{N}])`
	wordEnd   = `(?:$|[^\p{L}\p{N}])`
)

var (
	reISO       = regexp.MustCompile(wordStart + `((\d{4})-(\d{2})-(\d{2}))`)
	reDMY       = regexp.MustCompile(wordStart + `((\d{1,2})\.(\d{1,2})\.(\d{4}))` + wordEnd)
	reMonthDY   = regexp.MustCompile(`(?i)` + wordStart + `((` + monthAlt + `)\.? (\d{1,2})(?:st|nd|rd|th)?,? (\d{4}))` + wordEnd)
	reDMonthY   = regexp.MustCompile(`(?i)` + wordStart + `((\d{1,2})(?:st|nd|rd|th|\.)? (?:of )?(` + monthAlt + `)\.?,? (\d{4}))` + wordEnd)
	reMonthY    = regexp.MustCompile(`(?i)` + wordStart + `((` + monthAlt + `) (\d{4}))` + wordEnd)
	reYear      = regexp.MustCompile(`(?i)` + wordStart + `((?:in|im jahr|im|since|seit|в|с) (\d{4}))` + wordEnd)
	weekdaysRel = map[string]time.Weekday{
		"monday": time.Monday, "tuesday": time.Tuesday, "wednesday": time.Wednesday, "thursday": time.Thursday,
		"friday": time.Friday, "saturday": time.Saturday, "sunday": time.Sunday,
		"понедельник": time.Monday, "вторник": time.Tuesday, "среду": time.Wednesday, "четверг": time.Thursday,
		"пятницу": time.Friday, "субботу": time.Saturday, "воскресенье": time.Sunday,
		"montag": time.Monday, "dienstag": time.Tuesday, "mittwoch": time.Wednesday, "donnerstag": time.Thursday,
		"freitag": time.Friday, "samstag": time.Saturday, "sonntag": time.Sunday,
	}
	lastWords = setOf("last", "прошлый", "прошлую", "прошлое", "letzten", "vergangenen")
	dayOffset = map[string]int{
		"yesterday": -1, "today": 0, "tonight": 0, "tomorrow": 1,
		"вчера": -1, "сегодня": 0, "завтра": 1, "позавчера": -2,
		"gestern": -1, "heute": 0, "vorgestern": -2, "übermorgen": 2,
	}
)

func day(y, m, d int) (time.Time, bool) {
	t := time.Date(y, time.Month(m), d, 0, 0, 0, 0, time.UTC)
	return t, t.Year() == y && t.Month() == time.Month(m) && t.Day() == d && y >= 1000
}

func atoi(s string) int { n, _ := strconv.Atoi(s); return n }

// findDate returns the first explicit or relative date of sent; relative words need ref.
func findDate(sent string, ref time.Time, hasRef bool) (dateSpan, bool) {
	if m := reISO.FindStringSubmatch(sent); m != nil {
		if t, ok := day(atoi(m[2]), atoi(m[3]), atoi(m[4])); ok {
			return dateSpan{t, t, m[1]}, true
		}
	}
	if m := reDMY.FindStringSubmatch(sent); m != nil {
		if t, ok := day(atoi(m[4]), atoi(m[3]), atoi(m[2])); ok {
			return dateSpan{t, t, m[1]}, true
		}
	}
	if m := reMonthDY.FindStringSubmatch(sent); m != nil {
		if t, ok := day(atoi(m[4]), int(monthNames[pyfmt.Lower(m[2])]), atoi(m[3])); ok {
			return dateSpan{t, t, m[1]}, true
		}
	}
	if m := reDMonthY.FindStringSubmatch(sent); m != nil {
		if t, ok := day(atoi(m[4]), int(monthNames[pyfmt.Lower(m[3])]), atoi(m[2])); ok {
			return dateSpan{t, t, m[1]}, true
		}
	}
	if m := reMonthY.FindStringSubmatch(sent); m != nil {
		if t, ok := day(atoi(m[3]), int(monthNames[pyfmt.Lower(m[2])]), 1); ok {
			return dateSpan{t, t.AddDate(0, 1, -1), m[1]}, true
		}
	}
	if m := reYear.FindStringSubmatch(sent); m != nil {
		if t, ok := day(atoi(m[2]), 1, 1); ok {
			return dateSpan{t, time.Date(t.Year(), 12, 31, 0, 0, 0, 0, time.UTC), m[1]}, true
		}
	}
	if !hasRef {
		return dateSpan{}, false
	}
	base := time.Date(ref.Year(), ref.Month(), ref.Day(), 0, 0, 0, 0, time.UTC)
	ws := words(sent)
	for i, w := range ws {
		f := pyfmt.CaseFold(w.text)
		if off, ok := dayOffset[f]; ok {
			t := base.AddDate(0, 0, off)
			return dateSpan{t, t, w.text}, true
		}
		if wd, ok := weekdaysRel[f]; ok && i > 0 && lastWords[pyfmt.CaseFold(ws[i-1].text)] {
			back := (int(base.Weekday()) - int(wd) + 7) % 7
			if back == 0 {
				back = 7
			}
			t := base.AddDate(0, 0, -back)
			return dateSpan{t, t, sent[ws[i-1].start:w.end]}, true
		}
	}
	return dateSpan{}, false
}

// parseEventDate reads the ISO timestamp in "Event Date: <weekday, month day, year> (<iso>)".
func parseEventDate(user string) (time.Time, bool) {
	i := strings.Index(user, "\nEvent Date: ")
	if i < 0 {
		return time.Time{}, false
	}
	line := user[i+len("\nEvent Date: "):]
	if j := strings.IndexByte(line, '\n'); j >= 0 {
		line = line[:j]
	}
	open, close := strings.LastIndexByte(line, '('), strings.LastIndexByte(line, ')')
	if open < 0 || close < open {
		return time.Time{}, false
	}
	iso := line[open+1 : close]
	for _, layout := range []string{time.RFC3339Nano, "2006-01-02T15:04:05.999999", "2006-01-02T15:04:05", "2006-01-02"} {
		if t, err := time.Parse(layout, iso); err == nil {
			return t, true
		}
	}
	return time.Time{}, false
}
