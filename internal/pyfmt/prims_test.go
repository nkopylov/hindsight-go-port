package pyfmt

import (
	"errors"
	"math"
	"reflect"
	"testing"
	"time"
)

func TestTextPrimitives(t *testing.T) {
	for _, c := range []struct{ got, want any }{
		{Strip("\x1c\x1d x y\x1e\x1f\u3000"), "x y"},
		{Strip("\u200bx\u200b"), "\u200bx\u200b"},
		{LStrip(" \u0085x "), "x "},
		{RStrip(" x\u2028"), " x"},
		{StripChars("xxhixx", "x"), "hi"},
		{IsSpace(""), false},
		{IsSpace("\x1f\u00a0"), true},
		{Split(""), []string{}},
		{Split(" a\x1cb  c\u3000"), []string{"a", "b", "c"}},
		{SplitLines("a\r\nb\x1cc\u0085d\n", false), []string{"a", "b", "c", "d"}},
		{SplitLines("a\r\nb\n", true), []string{"a\r\n", "b\n"}},
		{SplitLines("", true), []string{}},
		{Slice("привет😀", -3, End), "ет😀"},
		{Slice("abc", 2, 1), ""},
		{Len("ß😀"), 2},
		{Lower("İ"), "i\u0307"},
		{Len(Lower("İ")), 2},
		{Lower("ΟΔΟΣ ΣΑΣ."), "οδος σας."},
		{Lower("Σ"), "σ"},
		{Upper("straße"), "STRASSE"},
		{CaseFold("Straße"), "strasse"},
		{CaseFold("ﬃ"), "ffi"},
	} {
		if !reflect.DeepEqual(c.got, c.want) {
			t.Errorf("got %#v, want %#v", c.got, c.want)
		}
	}
}

func TestDatetimePrimitives(t *testing.T) {
	aware := time.Date(2026, 3, 7, 9, 5, 4, 120000, time.FixedZone("", -(5*3600+30*60+15)))
	naive := time.Date(2026, 3, 7, 9, 5, 4, 0, Naive)
	for _, c := range []struct{ got, want string }{
		{Isoformat(aware), "2026-03-07T09:05:04.000120-05:30:15"},
		{Isoformat(naive), "2026-03-07T09:05:04"},
		{Isoformat(time.Date(1, 1, 1, 0, 0, 0, 0, time.UTC)), "0001-01-01T00:00:00+00:00"},
		{IsoformatSpec(aware, ' ', TimespecMinutes), "2026-03-07 09:05-05:30:15"},
		{IsoformatSpec(aware, 'T', TimespecMilliseconds), "2026-03-07T09:05:04.000-05:30:15"},
		{IsoformatDate(naive), "2026-03-07"},
	} {
		if c.got != c.want {
			t.Errorf("got %q, want %q", c.got, c.want)
		}
	}
	for _, c := range []struct {
		t          time.Time
		format, ok string
	}{
		{naive, "%A, %B %d, %Y %I:%M %p|%z|%Z", "Saturday, March 07, 2026 09:05 AM||"},
		{aware, "%z %Z %f %j", "-053015 UTC-05:30:15 000120 066"},
		{time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC), "%G-w%V %Z %z", "2026-w01 UTC +0000"},
		{time.Date(2027, 1, 1, 0, 0, 0, 0, Naive), "%G-w%V", "2026-w53"},
		{time.Date(999, 3, 7, 0, 0, 0, 0, Naive), "%Y|%B %d %Y|%y", "999|March 07 999|99"},
	} {
		got, err := Strftime(c.t, c.format)
		if err != nil || got != c.ok {
			t.Errorf("Strftime(%q) = %q, %v; want %q", c.format, got, err, c.ok)
		}
	}
	if _, err := Strftime(naive, "%c"); err == nil {
		t.Error("Strftime with an unsupported directive did not fail")
	}
}

func TestNumberPrimitives(t *testing.T) {
	for _, c := range []struct{ x, want float64 }{{2.5, 2}, {3.5, 4}, {-2.5, -2}, {307.5, 308}, {0.49999999999999994, 0}} {
		if got, err := RoundHalfEven(c.x); err != nil || got != c.want {
			t.Errorf("RoundHalfEven(%v) = %v, %v", c.x, got, err)
		}
	}
	var pe *Error
	if _, err := RoundHalfEven(math.Inf(1)); !errors.As(err, &pe) || pe.Class != "OverflowError" {
		t.Errorf("RoundHalfEven(inf): %v", err)
	}
	for _, c := range []struct {
		x    float64
		n    int
		want float64
	}{{2.675, 2, 2.67}, {0.125, 2, 0.12}, {0.375, 2, 0.38}, {25, -1, 20}, {35, -1, 40}, {5, -1, 0}, {1.5, 400, 1.5}} {
		if got, err := RoundDigits(c.x, c.n); err != nil || got != c.want {
			t.Errorf("RoundDigits(%v, %d) = %v, %v", c.x, c.n, got, err)
		}
	}
	if got, _ := RoundDigits(-0.4, 0); !math.Signbit(got) || got != 0 {
		t.Errorf("RoundDigits(-0.4, 0) = %v, want -0.0", got)
	}
	if _, err := RoundDigits(math.MaxFloat64, -308); !errors.As(err, &pe) || pe.Msg != "rounded value too large to represent" {
		t.Errorf("RoundDigits(max, -308): %v", err)
	}
	for _, c := range []struct {
		x    float64
		want string
	}{{1e16, "1e+16"}, {1e15, "1000000000000000.0"}, {0.0001, "0.0001"}, {0.00001, "1e-05"}, {math.Nextafter(0.3, 1), "0.30000000000000004"}, {math.Copysign(0, -1), "-0.0"}} {
		if got := FloatRepr(c.x); got != c.want {
			t.Errorf("FloatRepr(%v) = %q, want %q", c.x, got, c.want)
		}
	}
	if got, err := Repr([]any{nil, true, 1.0, "it's", Dict{{Key: "a", Value: "\u00ad"}}}); err != nil || got != `[None, True, 1.0, "it's", {'a': '\xad'}]` {
		t.Errorf("Repr = %s, %v", got, err)
	}
}
