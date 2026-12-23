package pyiso

import (
	"testing"
	"time"

	"github.com/nkopylov/hindsight-go-port/internal/pyfmt"
)

func TestFromISOFormat(t *testing.T) {
	ok := []struct{ in, iso, tz string }{
		{"2024-01-01T12:34:56:78", "2024-01-01T12:34:56.780000", ""},
		{"2024-01-01T12345678", "2024-01-01T12:34:56.780000", ""},
		{"2024-01-01T12.5", "2024-01-01T12:00:00.500000", ""},
		{"2024-01-01T00:00+00:00:00.5", "2024-01-01T00:00:00+00:00", "UTC"},
		{"2024-01-01 10:00:00.1234567-05:30:15.000001", "2024-01-01T10:00:00.123456-05:30:15.000001",
			"UTC-05:30:15.000001"},
		{"2004-W53-7", "2005-01-02T00:00:00", ""},
		{"20240101", "2024-01-01T00:00:00", ""},
		{"2024W017T01", "2024-01-07T01:00:00", ""},
		{"2024-01-01T00:00Z\x00junk", "2024-01-01T00:00:00+00:00", "UTC"},
		{"2024-01-01\xed\xa0\x8012", "2024-01-01T12:00:00", ""},
	}
	for _, c := range ok {
		d, err := FromISOFormat(c.in)
		if err != nil {
			t.Errorf("%+q: %v", c.in, err)
			continue
		}
		if d.Isoformat() != c.iso || d.TZName() != c.tz {
			t.Errorf("%+q: got %s %q, want %s %q", c.in, d.Isoformat(), d.TZName(), c.iso, c.tz)
		}
	}
	bad := []struct{ in, msg string }{
		{"T1", "Invalid isoformat string: 'T1'"},
		{"2024-01-01T00:00+24:00", "offset must be a timedelta strictly between -timedelta(hours=24) and " +
			"timedelta(hours=24), not datetime.timedelta(days=1)."},
		{"0000-W01-1", "Invalid isoformat string: '0000-W01-1'"},
		{"9999-W52-7", "year 10000 is out of range"},
		{"2024-02-30", "day is out of range for month"},
		{"2024-01-01T1234567", "Invalid isoformat string: '2024-01-01T1234567'"},
		{"it's", `Invalid isoformat string: "it's"`},
		{"2024-01-01\xed\xa0\x80\xed\xa0\x8012", `Invalid isoformat string: '2024-01-01\ud800\ud80012'`},
	}
	for _, c := range bad {
		_, err := FromISOFormat(c.in)
		if e, isErr := err.(*Error); !isErr || e.Msg != c.msg {
			t.Errorf("%+q: got %v, want %q", c.in, err, c.msg)
		}
	}
}

func TestParseISODatetime(t *testing.T) {
	d, err := ParseISODatetime("2026-01-02T03:04", "start_date")
	if err != nil || d.Isoformat() != "2026-01-02T03:04:00+00:00" {
		t.Errorf("naive: %v %v", d.Isoformat(), err)
	}
	_, err = ParseISODatetime("2026-01-02TZ", "end_date")
	if e, ok := err.(*HTTPError); !ok || e.Status != 400 ||
		e.Detail != "Invalid end_date: '2026-01-02TZ' is not an ISO-8601 datetime." {
		t.Errorf("bad: %v", err)
	}
}

func TestRetainAndQueryTimestamps(t *testing.T) {
	if d, unset, err := ValidateRetainTimestamp("UNSET"); d != nil || !unset || err != nil {
		t.Errorf("UNSET: %v %v %v", d, unset, err)
	}
	if _, unset, err := ValidateRetainTimestamp("unſet"); unset || err == nil {
		t.Errorf("long s must not read as unset: %v", err)
	}
	if _, _, err := ValidateRetainTimestamp("0001-01-01"); err == nil || err.Error() !=
		"timestamp year 1 is a placeholder, not a date; send a real date or 'unset' to store without one." {
		t.Errorf("placeholder: %v", err)
	}
	if d, err := ParseQueryTimestamp("2023-05-30Z"); err != nil || d.Isoformat() != "2023-05-30T00:00:00" {
		t.Errorf("query Z: %v %v", d, err)
	}
	_, err := ParseQueryTimestamp("2023-02-30")
	if e, ok := err.(*HTTPError); !ok || e.Detail != "Invalid query_timestamp format. Expected ISO format "+
		"(e.g., '2023-05-30T23:40:00'): day is out of range for month" {
		t.Errorf("query bad: %v", err)
	}
}

func TestTime(t *testing.T) {
	d, _ := FromISOFormat("2024-01-01T10:00:00.25+05:30")
	got := d.Time()
	if _, off := got.Zone(); off != 19800 || got.UTC().Format(time.RFC3339Nano) != "2024-01-01T04:30:00.25Z" {
		t.Errorf("fixed: %v", got)
	}
	d, _ = FromISOFormat("2024-01-01T00:00:00+00:00:01.5")
	if got := d.Time(); got.Location() != time.UTC || got.Format(time.RFC3339Nano) != "2023-12-31T23:59:58.5Z" {
		t.Errorf("sub-second offset: %v", got)
	}
	d, _ = FromISOFormat("2024-01-01T00:00:00")
	if d.Time().Location() != pyfmt.Naive {
		t.Error("naive must carry pyfmt.Naive")
	}
}
