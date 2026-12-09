package pyiso

import "testing"

func TestIsoParse(t *testing.T) {
	cases := []struct{ in, want string }{
		{"2024", "2024-01-01T00:00:00"},
		{"2024-05", "2024-05-01T00:00:00"},
		{"20240501T1200", "2024-05-01T12:00:00"},
		{"2024-06-05T24:00", "2024-06-06T00:00:00"},
		{"2024-06-05 10:00:00,5+0530", "2024-06-05T10:00:00.500000+05:30"},
		{"2024-W10-3", "2024-03-06T00:00:00"},
		{"2024159", "2024-06-07T00:00:00"},
		{"1_99-01-01", "0199-01-01T00:00:00"},
		{"2024-06-05T10:00:00.1234567z", "2024-06-05T10:00:00.123456+00:00"},
		{"2024-06-05x10-01", "2024-06-05T10:00:00-01:00"},
		{"9999-12-31T24:00", ""},
		{"2024-06-05T10:00:00+24:00", ""},
		{"2024-05T10", ""},
		{"2024-06-05T10:00:00é", ""},
		{"202", ""},
	}
	for _, c := range cases {
		d, err := IsoParse(c.in)
		got := ""
		if err == nil {
			got = d.Isoformat()
		}
		if got != c.want {
			t.Errorf("IsoParse(%q) = %q (%v), want %q", c.in, got, err, c.want)
		}
	}
}

func TestZonedOffsets(t *testing.T) {
	berlin, err := LoadZone("Europe/Berlin")
	if err != nil {
		t.Skip("no zoneinfo")
	}
	cases := []struct {
		wall DateTime
		fold int
		want string
	}{
		{DateTime{Year: 2024, Month: 3, Day: 31, Hour: 2, Minute: 30}, 0, "2024-03-31T02:30:00+01:00"},
		{DateTime{Year: 2024, Month: 3, Day: 31, Hour: 2, Minute: 30}, 1, "2024-03-31T02:30:00+02:00"},
		{DateTime{Year: 2024, Month: 10, Day: 27, Hour: 2, Minute: 30}, 0, "2024-10-27T02:30:00+02:00"},
		{DateTime{Year: 2024, Month: 10, Day: 27, Hour: 2, Minute: 30}, 1, "2024-10-27T02:30:00+01:00"},
		{DateTime{Year: 7777, Month: 1, Day: 1}, 0, "7777-01-01T00:00:00+01:00"},
	}
	for _, c := range cases {
		if got := (Zoned{DateTime: c.wall, Fold: c.fold}).Replace(berlin).Isoformat(); got != c.want {
			t.Errorf("%v fold %d = %s, want %s", c.wall, c.fold, got, c.want)
		}
	}
	z, err := Zoned{DateTime: DateTime{Year: 2024, Month: 10, Day: 27, Hour: 2, Minute: 30}, Fold: 1}.Replace(berlin).AddMicros(0)
	if err != nil || z.Fold != 0 || z.Isoformat() != "2024-10-27T02:30:00+02:00" {
		t.Errorf("add keeps fold: %v %v", z, err)
	}
	if _, err := (Zoned{DateTime: DateTime{Year: 9999, Month: 12, Day: 31, Hour: 23}}).AddMicros(3600e6); err == nil {
		t.Error("no overflow past 9999")
	}
}
