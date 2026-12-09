package pyiso

import "testing"

func zoned(t *testing.T, s string) Zoned {
	t.Helper()
	d, err := FromISOFormat(s)
	if err != nil {
		t.Fatal(err)
	}
	return Zoned{DateTime: d}
}

func TestCompareAndSub(t *testing.T) {
	a, b := zoned(t, "2024-06-01T12:00:00+02:00"), zoned(t, "2024-06-01T10:00:00+00:00")
	if !a.Equal(b) {
		t.Fatal("same instant must be equal")
	}
	if us, _ := a.SubMicros(zoned(t, "2024-06-01T09:00:00+00:00")); us != 3600_000_000 {
		t.Fatalf("sub = %d", us)
	}
	naive := zoned(t, "2024-06-01T10:00:00")
	if naive.Equal(b) {
		t.Fatal("naive and aware are unequal")
	}
	if _, err := naive.Compare(b); err == nil || err.Error() != "can't compare offset-naive and offset-aware datetimes" {
		t.Fatalf("compare err = %v", err)
	}
	if _, err := naive.SubMicros(b); err == nil || err.Error() != "can't subtract offset-naive and offset-aware datetimes" {
		t.Fatalf("sub err = %v", err)
	}

	berlin, err := LoadZone("Europe/Berlin")
	if err != nil {
		t.Fatal(err)
	}
	// 2024-10-27 02:30 happens twice in Berlin; a shared tzinfo compares wall times only.
	f0 := Zoned{DateTime: DateTime{Year: 2024, Month: 10, Day: 27, Hour: 2, Minute: 30}}.Replace(berlin)
	f1 := Zoned{DateTime: DateTime{Year: 2024, Month: 10, Day: 27, Hour: 2, Minute: 30}, Fold: 1}.Replace(berlin)
	if !f0.Equal(f1) {
		t.Fatal("same zone, same wall time: equal whatever the fold")
	}
	utc := zoned(t, "2024-10-27T00:30:00+00:00")
	if f0.Equal(utc) {
		t.Fatal("inter-zone == with a fold-dependent offset is false")
	}
	if c, _ := f0.Compare(utc); c != 0 {
		t.Fatalf("ordering ignores the fold exception, got %d", c)
	}
	late := Zoned{DateTime: DateTime{Year: 2024, Month: 10, Day: 27, Hour: 4}}.Replace(berlin)
	if us, _ := late.SubMicros(f0); us != 90*60_000_000 {
		t.Fatalf("same-zone sub is wall-clock: %d", us)
	}
}
