package maintenance

import (
	"errors"
	"strings"
	"testing"
	"time"
)

func pyISO(t time.Time) string {
	return strings.TrimSuffix(t.UTC().Format("2006-01-02T15:04:05.000000"), ".000000") + "+00:00"
}

func mustISO(t *testing.T, s string) time.Time {
	t.Helper()
	v, err := time.Parse(time.RFC3339Nano, s)
	if err != nil {
		t.Fatal(err)
	}
	return v
}

// Expected values are croniter 7.0.0's (the cron fuzz compares the rest against it).
func TestGetPrevVectors(t *testing.T) {
	for _, c := range []struct{ expr, base, want string }{
		{"0 * * * *", "2026-03-05T09:00:00.000001+00:00", "2026-03-05T09:00:00+00:00"},
		{"30 23 * * *", "2026-03-05T09:00:00.000001+00:00", "2026-03-04T23:30:00+00:00"},
		{"0 0 * * *", "2026-03-05T00:00:00+00:00", "2026-03-04T00:00:00+00:00"},
		{"*/7 * * * * 30", "2026-03-05T09:00:00.000001+00:00", "2026-03-05T08:56:30+00:00"},
		{"0 0 l * *", "2026-03-05T09:00:00.000001+00:00", "2026-02-28T00:00:00+00:00"},
		{"0 0 15w * *", "2026-03-05T09:00:00.000001+00:00", "2026-02-16T00:00:00+00:00"},
		{"0 0 * * 5#5", "2026-03-05T09:00:00.000001+00:00", "2026-01-30T00:00:00+00:00"},
		{"0 0 * * l1", "2026-03-05T09:00:00.000001+00:00", "2026-02-23T00:00:00+00:00"},
		{"0 0 13 * 5", "2026-03-05T09:00:00.000001+00:00", "2026-02-27T00:00:00+00:00"},
		{"0 0 31 2 *", "2026-03-05T09:00:00.000001+00:00", "!CroniterBadDateError"},
		{"0 0 29 2 *", "2026-03-05T09:00:00.000001+00:00", "2024-02-29T00:00:00+00:00"},
		{"59/15 * * * *", "2026-03-05T09:00:00.000001+00:00", "2026-03-05T08:59:00+00:00"},
		{"0 3 * nov-feb *", "2026-03-05T09:00:00.000001+00:00", "2026-02-28T03:00:00+00:00"},
		{"0 0 1 1 * 0 2030", "2026-03-05T09:00:00.000001+00:00", "!CroniterBadDateError"},
		{"0 0 1 1 * 0 1975", "2026-03-05T09:00:00.000001+00:00", "!CroniterBadDateError"},
		{"0 0 * * 1#2,3", "2026-03-05T09:00:00.000001+00:00", "!CroniterUnsupportedSyntaxError"},
		{"61 * * * *", "2026-03-05T09:00:00.000001+00:00", "!CroniterBadCronError"},
		{"0 0 * foo *", "2026-03-05T09:00:00.000001+00:00", "!CroniterNotAlphaError"},
		{"@weekly", "2026-03-05T09:00:00.000001+00:00", "2026-03-01T00:00:00+00:00"},
	} {
		got := ""
		prev, err := GetPrev(c.expr, mustISO(t, c.base))
		var ce *CronError
		switch {
		case errors.As(err, &ce):
			got = "!" + ce.Class
		case err != nil:
			t.Fatalf("%q: %v", c.expr, err)
		default:
			got = pyISO(prev)
		}
		if got != c.want {
			t.Errorf("GetPrev(%q, %s) = %s, want %s", c.expr, c.base, got, c.want)
		}
	}
}

func TestGetPrevRandomField(t *testing.T) {
	base := mustISO(t, "2026-03-05T09:00:00.000001+00:00")
	for range 50 {
		prev, err := GetPrev("R(10-20) * * * *", base)
		if err != nil {
			t.Fatal(err)
		}
		if m := prev.Minute(); m < 10 || m > 20 || prev.Second() != 0 || !prev.Before(base) || base.Sub(prev) > time.Hour {
			t.Fatalf("R(10-20): %s", pyISO(prev))
		}
	}
	if !IsValid("R * * * *") || InSubset("R * * * *") || IsValid("H * * * *") || InSubset("@reboot") || !InSubset("@Daily") {
		t.Fatal("R and H fields, aliases")
	}
}

func TestScheduleDue(t *testing.T) {
	now := mustISO(t, "2026-03-05T09:00:30+00:00")
	at := func(s string) *time.Time { v := mustISO(t, s); return &v }
	str := func(s string) *string { return &s }
	for _, c := range []struct {
		name      string
		row       cronRow
		due, full bool
	}{
		{"never refreshed", cronRow{RefreshCron: str("0 * * * *")}, true, false},
		{"fired since", cronRow{RefreshCron: str("0 * * * *"), LastRefreshedAt: at("2026-03-05T08:59:00+00:00")}, true, false},
		{"not fired since", cronRow{RefreshCron: str("0 * * * *"), LastRefreshedAt: at("2026-03-05T09:00:00+00:00")}, false, false},
		{"invalid", cronRow{RefreshCron: str("61 * * * *")}, false, false},
		{"empty", cronRow{RefreshCron: str("")}, false, false},
		{"full never", cronRow{FullRefreshCron: str("0 0 * * *"), LastRefreshedAt: at("2026-03-05T08:00:00+00:00")}, true, true},
		{"full quiet bank", cronRow{FullRefreshCron: str("0 0 * * *"), LastRefreshedAt: at("2026-03-01T00:00:00+00:00"),
			LastFullRefreshedAt: at("2026-03-01T00:00:00+00:00")}, false, false},
		{"full after delta", cronRow{FullRefreshCron: str("0 0 * * *"), RefreshCron: str("30 23 * * *"),
			LastRefreshedAt: at("2026-03-04T23:30:00+00:00"), LastFullRefreshedAt: at("2026-03-04T00:00:00+00:00")}, true, true},
	} {
		due, full := newPrevFires(now).scheduleDue(c.row)
		if due != c.due || full != c.full {
			t.Errorf("%s: due=%v full=%v, want due=%v full=%v", c.name, due, full, c.due, c.full)
		}
	}
}
