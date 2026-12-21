package binding

import (
	"testing"
	"time"
)

// TestDateTimeFloatTimestamps: beyond 2e10 a float timestamp is in milliseconds, fraction included, and a
// negative fraction counts back from the floor; a value in year 0 is refused after parsing (expectations from
// pydantic 2.14.4 / pydantic-core 2.50.5).
func TestDateTimeFloatTimestamps(t *testing.T) {
	for _, tc := range []struct {
		in       any
		want     string
		typ, err string
	}{
		{1700000000000.5, "2023-11-14T22:13:20.0005Z", "", ""},
		{"1700000000000.5", "2023-11-14T22:13:20.0005Z", "", ""},
		{-1700000000000.5, "1916-02-18T01:46:39.9995Z", "", ""},
		{1700000000000.9995, "2023-11-14T22:13:20.001Z", "", ""},
		{20000000000.25, "1970-08-20T11:33:20.00025Z", "", ""},
		{20000000000.0, "2603-10-11T11:33:20Z", "", ""},
		{-1.25, "1969-12-31T23:59:58.75Z", "", ""},
		{-1700000000.25, "1916-02-18T01:46:39.75Z", "", ""},
		{1700000000.9999995, "2023-11-14T22:13:21Z", "", ""},
		{"253402300799999.5", "9999-12-31T23:59:59.9995Z", "", ""},
		{-62135596800000.5, "", "datetime_parsing", "year 0 is out of range"},
		{"-62135596800000.5", "", "datetime_parsing", "year 0 is out of range"},
		{int64(-62135596800001), "", "datetime_parsing", "year 0 is out of range"},
		{"-62167219200000", "", "datetime_parsing", "year 0 is out of range"},
		{"-62167219200001", "", "datetime_from_date_parsing", "dates before 0000 are not supported as unix timestamps"},
		{253402300800000.0, "", "datetime_parsing", "dates after 9999 are not supported as unix timestamps"},
	} {
		got, errs := (&validator{}).datetime(nil, tc.in)
		if tc.err != "" {
			if len(errs) != 1 || errs[0].Type != tc.typ {
				t.Errorf("%v: got %v %+v, want %s %q", tc.in, got, errs, tc.typ, tc.err)
				continue
			}
			if msg, _ := errs[0].Ctx.Get("error"); msg != tc.err {
				t.Errorf("%v: got %v %+v, want %s %q", tc.in, got, errs, tc.typ, tc.err)
			}
			continue
		}
		want, _ := time.Parse(time.RFC3339Nano, tc.want)
		d, ok := got.(DateTime)
		if len(errs) != 0 || !ok || !d.Aware || !d.T.Equal(want) {
			t.Errorf("%v: got %v %+v, want %s", tc.in, got, errs, tc.want)
		}
	}
}
