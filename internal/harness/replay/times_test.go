package replay

import (
	"fmt"
	"testing"
	"time"
)

type fixedClock time.Time

func (c fixedClock) Now() time.Time { return time.Time(c) }

func timesBody(eventDate, now string) []byte {
	return fmt.Appendf(nil, `{"model":"m","messages":[{"role":"user","content":"Event Date: %s\nNow: %s <&>"}]}`, eventDate, now)
}

func TestNormalizeTimes(t *testing.T) {
	store := Store{Root: t.TempDir(), Corpus: "synthetic"}
	rec := newHarness(t, store, ModeRecord, &fakeUpstream{})
	rec.ctl("/_ctl/session", map[string]string{"scenario": "S"})
	rec.chat(timesBody("2026-02-20T21:00:00+03:00", "2026-03-01 08:30 UTC"))

	live := fixedClock(time.Date(2026, 12, 14, 19, 5, 30, 0, time.UTC))
	for _, c := range []struct {
		name, event, now string
		normalize        bool
		status           int
	}{
		{"equal", "2026-02-20T21:00:00+03:00", "2026-03-01 08:30 UTC", true, 200},
		{"live now, minutes", "2026-02-20T21:00:00+03:00", "2026-12-14 19:05 UTC", true, 200},
		{"live now, off", "2026-02-20T21:00:00+03:00", "2026-12-14 19:05 UTC", false, 403},
		{"before the run", "2026-02-20T21:00:00+03:00", "2026-12-14 19:04 UTC", true, 403},
		{"after now", "2026-02-20T21:00:00+03:00", "2026-12-14 19:06 UTC", true, 403},
		{"other event date", "2026-02-20T22:00:00+03:00", "2026-03-01 08:30 UTC", true, 403},
		{"other event date, live now", "2026-02-20T22:00:00+03:00", "2026-12-14 19:05 UTC", true, 403},
	} {
		h := newHarnessOpts(t, Options{Store: store, Mode: ModeReplay, Clock: live, NormalizeTimes: c.normalize})
		h.ctl("/_ctl/session", map[string]string{"scenario": "S"})
		if status, out := h.chat(timesBody(c.event, c.now)); status != c.status {
			t.Errorf("%s: status %d, want %d: %s", c.name, status, c.status, out)
		}
		if want := c.name == "live now, minutes"; (h.p.Stats().TimeTwins == 1) != want {
			t.Errorf("%s: time_twins %d", c.name, h.p.Stats().TimeTwins)
		}
		if c.name == "live now, minutes" { // the twin shares the recording's occurrences
			if status, _ := h.chat(timesBody(c.event, c.now)); status != 403 {
				t.Errorf("second occurrence: status %d, want 403", status)
			}
		}
	}
}

func TestParseInstant(t *testing.T) {
	want := time.Date(2026, 12, 14, 18, 5, 0, 0, time.UTC)
	for _, s := range []string{"2026-12-14T19:05:00+01:00", "2026-12-14T18:05:00.000Z", "2026-12-14 18:05 UTC", "2026-12-14T18:05Z", "2026-12-14T18:05:00"} {
		if got, ok := parseInstant(timePattern.FindString("at " + s + ".")); !ok || !got.Equal(want) {
			t.Errorf("%s: %v %v", s, got, ok)
		}
	}
}
