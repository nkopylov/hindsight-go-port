package pg

import (
	"context"
	"testing"
	"time"

	"github.com/nkopylov/hindsight-go-port/internal/db/fq"
	"github.com/nkopylov/hindsight-go-port/internal/pyfmt"
	"github.com/nkopylov/hindsight-go-port/internal/pyjson"
)

func TestNumericFromText(t *testing.T) {
	for text, want := range map[string]Decimal{
		"12.50": "12.50", "600": "600", "10000": "1E+4", "100000000000000000000": "1E+20", "-0.001": "-0.001",
		"0.0000001": "1E-7", "0.00": "0.00", "0": "0", "0.000100": "0.000100", "123456789.000012345": "123456789.000012345",
		"NaN": "NaN", "-Infinity": "-Infinity",
	} {
		if got := numericFromText(text).decimal(); got != want {
			t.Errorf("%s: got %s, want %s", text, got, want)
		}
	}
}

func TestTimestampRendering(t *testing.T) {
	utc := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	if Iso(utc) != "2026-01-02T03:04:05+00:00" || Iso(nil) != nil || IsoOrEmpty(nil) != "" {
		t.Fatal(Iso(utc))
	}
	for _, c := range []struct {
		t    time.Time
		want string
	}{
		{utc, "2026-01-02T03:04:05Z"},
		{utc.Add(500 * time.Millisecond), "2026-01-02T03:04:05.500000Z"},
		{time.Date(2026, 1, 2, 3, 4, 5, 0, time.FixedZone("", 3600)), "2026-01-02T03:04:05+01:00"},
		{time.Date(2026, 1, 2, 3, 4, 5, 0, pyfmt.Naive), "2026-01-02T03:04:05"},
	} {
		if got := PydanticDatetime(c.t); got != c.want {
			t.Errorf("got %s, want %s", got, c.want)
		}
	}
}

func TestParseJSON(t *testing.T) {
	if ParseJSON(nil) != nil || ParseJSON("{bad") != "{bad" {
		t.Fatal("fallbacks")
	}
	m, ok := ParseJSON(`{"b": 1, "a": 2}`).(*pyjson.OrderedMap)
	if !ok || m.Keys()[0] != "b" {
		t.Fatalf("got %#v", m)
	}
}

func TestTableNames(t *testing.T) {
	s := New(fq.Names{Configured: "public"})
	ctx := fq.WithSchema(context.Background(), "Tenant A")
	if got := s.Table(ctx, "memory_units"); got != `"Tenant A".memory_units` {
		t.Fatal(got)
	}
	if got := TableExplicit("documents", ""); got != "documents" {
		t.Fatal(got)
	}
}
