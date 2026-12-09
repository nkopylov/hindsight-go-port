package embed

import (
	"math"
	"testing"

	"github.com/nkopylov/hindsight-go-port/internal/pyiso"
	"github.com/nkopylov/hindsight-go-port/internal/retain/extract"
)

func iso(t *testing.T, s string) *pyiso.Zoned {
	t.Helper()
	d, err := pyiso.FromISOFormat(s)
	if err != nil {
		t.Fatal(err)
	}
	return &pyiso.Zoned{DateTime: d}
}

func TestAugmentText(t *testing.T) {
	cases := []struct {
		fact extract.ExtractedFact
		want string
	}{
		{extract.ExtractedFact{FactText: "Plain"}, "Plain"},
		{extract.ExtractedFact{FactText: "Hike", OccurredStart: iso(t, "2024-06-05T10:00:00+00:00"), OccurredEnd: iso(t, "2024-07-01T00:00:00+00:00"),
			Entities: []string{"Bob", "alice", "Bob", "Émile"}}, "Hike (happened from June 2024 to July 2024) [Bob, alice, Émile]"},
		{extract.ExtractedFact{FactText: "Same", OccurredStart: iso(t, "2024-06-05T10:00:00+00:00"), OccurredEnd: iso(t, "2024-06-05T12:00:00+02:00")},
			"Same (happened in June 2024)"},
		{extract.ExtractedFact{FactText: "Naive vs aware", OccurredStart: iso(t, "2024-06-05T10:00:00"), OccurredEnd: iso(t, "2024-06-05T10:00:00+00:00")},
			"Naive vs aware (happened from June 2024 to June 2024)"},
		{extract.ExtractedFact{FactText: "End only", MentionedAt: iso(t, "2023-01-02T00:00:00"), OccurredEnd: iso(t, "2024-03-01T00:00:00")},
			"End only (happened from January 2023 to March 2024)"},
	}
	for _, c := range cases {
		if got := AugmentText(c.fact); got != c.want {
			t.Errorf("AugmentText(%q) = %q, want %q", c.fact.FactText, got, c.want)
		}
	}
}

func TestTextSignals(t *testing.T) {
	if got := TextSignals(nil, nil, nil); got != nil {
		t.Fatalf("empty: %q", *got)
	}
	got := TextSignals([]string{"A", "B"}, iso(t, "0999-03-07T00:00:00"), iso(t, "2024-03-07T00:00:00"))
	if got == nil || *got != "A B March 7 999 March 7 2024" {
		t.Fatalf("got %v", got)
	}
	got = TextSignals(nil, iso(t, "2024-06-05T00:00:00"), iso(t, "2024-06-05T00:00:00"))
	if got == nil || *got != "June 5 2024" {
		t.Fatalf("got %v", got)
	}
}

func TestToPgvector(t *testing.T) {
	cases := []struct {
		in   []float32
		want string
	}{
		{nil, "[]"},
		{[]float32{0.1, 0.2, -0.3}, "[0.100000001,0.200000003,-0.300000012]"},
		{[]float32{1e9, 123456789, 0.5, 1e-5}, "[1e+09,123456792,0.5,9.99999975e-06]"},
		{[]float32{float32(1e-40), float32(math.Inf(1))}, "[9.99994610111476e-41,inf]"},
	}
	for _, c := range cases {
		if got := ToPgvector(c.in); got != c.want {
			t.Errorf("ToPgvector(%v) = %s, want %s", c.in, got, c.want)
		}
	}
}
