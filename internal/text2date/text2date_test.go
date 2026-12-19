package text2date

import (
	"strings"
	"sync"
	"testing"
	"time"
)

// wed is Wednesday 2026-11-18, the day of the text2date README examples.
var wed = time.Date(2026, 11, 18, 12, 0, 0, 0, time.UTC)

func show1(rs []DateRange) string {
	var parts []string
	for _, r := range rs {
		s, e := r.Start.String(), r.End.String()
		if s == "" {
			s = "…"
		}
		if e == "" {
			e = "…"
		}
		parts = append(parts, s+"→"+e)
	}
	return strings.Join(parts, " ; ")
}

func TestResolve(t *testing.T) {
	for _, c := range []struct{ code, tz, want string }{
		{"week -1", "UTC", "2026-11-09→2026-11-15"},
		{"2025-05 ; 2026-06", "UTC", "2025-05-01→2025-05-31 ; 2026-06-01→2026-06-30"},
		{"before 2020", "UTC", "…→2019-12-31"},
		{"after 2020", "UTC", "2021-01-01→…"},
		{"summer -1", "UTC", "2025-06-01→2025-08-31"},
		{"summer", "America/Argentina/Buenos_Aires", "2025-12-01→2026-02-28"},
		{"easter", "UTC", "2026-04-03→2026-04-06"},
		{"cny", "UTC", "2026-02-17→2026-02-23"},
		{"thanksgiving", "UTC", "2025-11-27→2025-11-27"},
		{"early 2024", "UTC", "2024-01-01→2024-04-30"},
		{"mid *-03-12", "UTC", "2026-03-13→2026-03-12"},
		{"around 2024-03-12", "UTC", "2024-03-09→2024-03-15"},
		{"mar .. jul", "UTC", "2026-03-01→2026-07-31"},
		{"longago", "UTC", "…→2025-11-18"},
		{"last 6 month", "UTC", "2026-05-18→2026-11-18"},
		{"month -1 day 3", "UTC", "2026-10-03→2026-10-03"},
		{"year -1 now", "UTC", "2025-11-18→2025-11-18"},
		{"2024-00", "UTC", "2024-01-01→2024-12-31"},
		{"none", "UTC", ""},
		{"", "UTC", ""},
		{"week 1 ;; week 2", "UTC", ""},
		{"day 10000", "UTC", "2054-04-05→2054-04-05"},
		{"day 10001", "UTC", ""},
		{"jul .. mar", "UTC", "2025-07-01→2026-03-31"},
		{"ramadan 200", "UTC", ""},
	} {
		rs, err := Resolve(c.code, wed, c.tz)
		if err != nil {
			t.Fatal(err)
		}
		if got := show1(rs); got != c.want {
			t.Errorf("%q in %s: %q, want %q", c.code, c.tz, got, c.want)
		}
	}
	end := time.Date(9999, 12, 31, 12, 0, 0, 0, time.UTC)
	if rs, _ := Resolve("day 1", end, "UTC"); rs != nil {
		t.Errorf("past 9999-12-31: %v", rs)
	}
	if _, err := Resolve("now", wed, "Mars/Olympus"); err == nil {
		t.Error("unknown zone: no error")
	}
}

func TestParse(t *testing.T) {
	p, err := Default()
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct{ text, want string }{
		{"what did I decide last week", "2026-11-09→2026-11-15"},
		{"compare last week with the week before", "2026-11-09→2026-11-15 ; 2026-11-02→2026-11-08"},
		{"yesterday yesterday", "2026-11-17→2026-11-17"},
		{"what is my wifi password", ""},
		{"   ", ""},
	} {
		rs, err := p.Parse(c.text, wed, "UTC", DefaultMinConfidence)
		if err != nil {
			t.Fatal(err)
		}
		if got := show1(rs); got != c.want {
			t.Errorf("%q: %q, want %q", c.text, got, c.want)
		}
	}
	long := strings.Repeat("Nothing to see here at all. ", 20) + "What did I do yesterday?"
	if got := Chunks(long); len(got) < 2 {
		t.Errorf("long text is one piece: %q", got)
	}
	if rs, _ := p.Parse(long, wed, "UTC", DefaultMinConfidence); show1(rs) != "2026-11-17→2026-11-17" {
		t.Errorf("long text: %s", show1(rs))
	}
}

func TestParseConcurrent(t *testing.T) {
	p, err := Default()
	if err != nil {
		t.Fatal(err)
	}
	texts := []string{"what did I decide last week", "上个月的会议", "notes from before 2020", "my wifi password"}
	want := make([]string, len(texts))
	for i, s := range texts {
		rs, _ := p.Parse(s, wed, "UTC", DefaultMinConfidence)
		want[i] = show1(rs)
	}
	var wg sync.WaitGroup
	for g := range 8 {
		wg.Go(func() {
			for i := range 20 {
				k := (g + i) % len(texts)
				rs, _ := p.Parse(texts[k], wed, "UTC", DefaultMinConfidence)
				if got := show1(rs); got != want[k] {
					t.Errorf("%q: %q, want %q", texts[k], got, want[k])
				}
			}
		})
	}
	wg.Wait()
}

func BenchmarkParse(b *testing.B) {
	p, err := Default()
	if err != nil {
		b.Fatal(err)
	}
	for _, text := range []string{"what did I decide last week", "what is my wifi password",
		strings.Repeat("a long note without dates ", 10)} {
		b.Run(strings.Fields(text)[1], func(b *testing.B) {
			for range b.N {
				_, _ = p.Parse(text, wed, "UTC", DefaultMinConfidence)
			}
		})
	}
}
