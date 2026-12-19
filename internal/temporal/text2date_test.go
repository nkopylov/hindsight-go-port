package temporal

import (
	"bytes"
	"log/slog"
	"strings"
	"testing"
	"time"
)

// Ported from upstream tests/test_text2date_query_analyzer.py (8a4563fde, a5c7feca3). The child
// process tests (test_model_runs_in_a_child_process, test_falls_back_in_process_...) have no Go
// counterpart: the model runs in-process (deviation DV-L3T1).

// ref is Wednesday 2026-11-18, naive.
var ref = time.Date(2026, 11, 18, 12, 0, 0, 0, naive)

func text2dateAnalyzer(t *testing.T) *Text2DateAnalyzer {
	t.Helper()
	a, err := NewText2DateAnalyzer()
	if err != nil {
		t.Fatal(err)
	}
	return a
}

func days(a QueryAnalyzer, query string, r time.Time) []string {
	w := a.Analyze(query, r).Window
	if w == nil {
		return nil
	}
	return []string{w.Start.Format(time.DateOnly), w.End.Format(time.DateOnly)}
}

func TestText2DateFindsTheDates(t *testing.T) {
	a := text2dateAnalyzer(t)
	for _, c := range []struct{ query, start, end string }{
		{"what did I decide last week", "2026-11-09", "2026-11-15"},
		{"what happened yesterday", "2026-11-17", "2026-11-17"},
		{"expenses this month", "2026-11-01", "2026-11-30"},
		{"trips 2 years ago", "2024-01-01", "2024-12-31"},
		{"dogs in June 2023", "2023-06-01", "2023-06-30"},
		{"what did I do last Friday", "2026-11-13", "2026-11-13"},
		{"meetings in the last 6 months", "2026-05-18", "2026-11-18"},
		{"what did I read since May", "2026-05-01", "2026-11-18"},
		{"¿qué hice la semana pasada?", "2026-11-09", "2026-11-15"},
		{"was habe ich letzten Monat gemacht", "2026-10-01", "2026-10-31"},
		{"上个月的会议", "2026-10-01", "2026-10-31"},
		{"上上周做了什么", "2026-11-02", "2026-11-08"},
		{"先週の会議のメモ", "2026-11-09", "2026-11-15"},
		{"что я делал в прошлом году", "2025-01-01", "2025-12-31"},
	} {
		got := days(a, c.query, ref)
		if len(got) != 2 || got[0] != c.start || got[1] != c.end {
			t.Errorf("%q: %v, want [%s %s]", c.query, got, c.start, c.end)
		}
	}
}

func TestText2DateNoDate(t *testing.T) {
	a := text2dateAnalyzer(t)
	for _, q := range []string{"what is my wifi password", "install Office 2019", "remind me what June said", "show the last slide", ""} {
		if an := a.Analyze(q, ref); an.Window != nil || an.Path != PathText2Date {
			t.Errorf("%q: %+v, want no window on path text2date", q, an)
		}
	}
}

func TestText2DateWholeDaysNaive(t *testing.T) {
	w := text2dateAnalyzer(t).Analyze("what happened yesterday", ref).Window
	if w == nil {
		t.Fatal("no window")
	}
	if want := time.Date(2026, 11, 17, 0, 0, 0, 0, naive); !w.Start.Equal(want) || w.Start.Location() != naive {
		t.Errorf("start %v, want naive %v", w.Start, want)
	}
	if want := time.Date(2026, 11, 17, 23, 59, 59, 999999000, naive); !w.End.Equal(want) || w.End.Location() != naive {
		t.Errorf("end %v, want naive %v", w.End, want)
	}
}

func TestText2DateOneSidedRangeIsNoConstraint(t *testing.T) {
	a := text2dateAnalyzer(t)
	for _, q := range []string{"notes from before 2020", "what happened after 2020"} {
		if w := a.Analyze(q, ref).Window; w != nil {
			t.Errorf("%q: %v, want none", q, w)
		}
	}
}

func TestText2DateSeveralRangesTakeTheFirst(t *testing.T) {
	got := days(text2dateAnalyzer(t), "trips in May 2025 and June 2026", ref)
	if len(got) != 2 || got[0] != "2025-05-01" || got[1] != "2025-05-31" {
		t.Errorf("%v, want [2025-05-01 2025-05-31]", got)
	}
}

func TestText2DateAwareReferenceKeepsTheCallersDay(t *testing.T) {
	a := text2dateAnalyzer(t)
	if got := days(a, "what happened yesterday", ref.In(time.UTC)); len(got) != 2 || got[0] != "2026-11-17" || got[1] != "2026-11-17" {
		t.Errorf("UTC reference: %v", got)
	}
	// 22:00 in New York is already the next day in UTC; yesterday is still the caller's yesterday.
	late := time.Date(2024, 4, 5, 22, 0, 0, 0, time.FixedZone("", -5*3600))
	if got := days(a, "what did I do yesterday", late); len(got) != 2 || got[0] != "2024-04-04" || got[1] != "2024-04-04" {
		t.Errorf("UTC-5 reference: %v", got)
	}
}

func TestNewQueryAnalyzer(t *testing.T) {
	var buf bytes.Buffer
	prev := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&buf, nil)))
	defer slog.SetDefault(prev)
	const warning = "only applies to HINDSIGHT_API_QUERY_ANALYZER=dateparser"
	en := []string{"en"}
	empty := []string{}

	an, err := NewQueryAnalyzer("text2date", nil, nil)
	if _, ok := an.(*Text2DateAnalyzer); err != nil || !ok {
		t.Fatalf("text2date: %T, %v", an, err)
	}
	if _, err = NewQueryAnalyzer("text2date", &empty, nil); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(buf.String(), "QUERY_ANALYZER_LANGUAGES") {
		t.Errorf("warning without languages: %s", buf.String())
	}
	if an, err = NewQueryAnalyzer("text2date", &en, nil); err != nil {
		t.Fatal(err)
	}
	if _, ok := an.(*Text2DateAnalyzer); !ok {
		t.Errorf("text2date with languages: %T", an)
	}
	if !strings.Contains(buf.String(), warning) || !strings.Contains(buf.String(), "ignored with 'text2date'") {
		t.Errorf("no languages warning: %s", buf.String())
	}

	buf.Reset()
	an, err = NewQueryAnalyzer("dateparser", &en, nil)
	dp, ok := an.(*Analyzer)
	if err != nil || !ok || strings.Join(dp.languages, ",") != "en" {
		t.Fatalf("dateparser: %T %v", an, err)
	}
	if an, err = NewQueryAnalyzer("dateparser", nil, nil); err != nil || strings.Join(an.(*Analyzer).languages, ",") != "en,ru,de" {
		t.Errorf("dateparser default languages: %v", err)
	}
	if buf.Len() != 0 {
		t.Errorf("dateparser logged: %s", buf.String())
	}
	if _, err := NewQueryAnalyzer("dateparser", &[]string{"xx"}, nil); err == nil {
		t.Error("dateparser with an unknown language: no error")
	}
}

func TestText2DateMinConfidenceEnv(t *testing.T) {
	t.Setenv("TEXT2DATE_MIN_CONFIDENCE", "1.01")
	if w := text2dateAnalyzer(t).Analyze("what did I decide last week", ref).Window; w != nil {
		t.Errorf("min confidence above 1: window %v", w)
	}
	t.Setenv("TEXT2DATE_MIN_CONFIDENCE", "x")
	if _, err := NewText2DateAnalyzer(); err == nil {
		t.Error("TEXT2DATE_MIN_CONFIDENCE=x: no error")
	}
}
