package binding

import (
	"testing"
	"time"
)

// TestDateTimeSignedAndDottedTimestamps: pydantic reads "+4", "5." and ".5" as Unix timestamps
// (expectations from pydantic 2.14.4 / pydantic-core 2.50.5, the reference freeze).
func TestDateTimeSignedAndDottedTimestamps(t *testing.T) {
	for _, tc := range []struct{ in, want, err string }{
		{"5.", "1970-01-01T00:00:05+00:00", ""},
		{"+4", "1970-01-01T00:00:04+00:00", ""},
		{".5", "1970-01-01T00:00:00.5+00:00", ""},
		{"-.5", "1969-12-31T23:59:59.5+00:00", ""},
		{"+5.0", "1970-01-01T00:00:05+00:00", ""},
		{"+0", "1970-01-01T00:00:00+00:00", ""},
		{"-0.", "1970-01-01T00:00:00+00:00", ""},
		{"86400.", "1970-01-02T00:00:00+00:00", ""},
		{"+86400", "1970-01-02T00:00:00+00:00", ""},
		{"0005", "1970-01-01T00:00:05+00:00", ""},
		{".", "", "input is too short"},
		{"+.", "", "input is too short"},
		{"+", "", "input is too short"},
		{"1e3", "", "input is too short"},
		{"5..", "", "input is too short"},
		{" 5", "", "input is too short"},
		{"+-4", "", "input is too short"},
		{"1_000", "", "input is too short"},
	} {
		got, errs := (&validator{}).datetime(nil, tc.in)
		if tc.err != "" {
			if len(errs) != 1 || errs[0].Type != "datetime_from_date_parsing" {
				t.Errorf("%q: got %v %+v, want error %q", tc.in, got, errs, tc.err)
				continue
			}
			if msg, _ := errs[0].Ctx.Get("error"); msg != tc.err {
				t.Errorf("%q: got %v %+v, want error %q", tc.in, got, errs, tc.err)
			}
			continue
		}
		want, _ := time.Parse(time.RFC3339Nano, tc.want)
		d, ok := got.(DateTime)
		if len(errs) != 0 || !ok || !d.Aware || !d.T.Equal(want) {
			t.Errorf("%q: got %v %+v, want %s", tc.in, got, errs, tc.want)
		}
	}
}
