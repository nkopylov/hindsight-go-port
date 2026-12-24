package pyjson

import (
	"fmt"
	"testing"
)

func BenchmarkRoundTrip(b *testing.B) {
	rows := make([]any, 50)
	for i := range rows {
		m := NewOrderedMap()
		for _, k := range []string{"id", "text", "context", "when"} {
			m.Set(k, fmt.Sprintf("%s %d: she said \"naïve\" and moved to Berlin in March", k, i))
		}
		m.Set("score", 0.25*float64(i))
		m.Set("n", int64(i))
		rows[i] = m
	}
	text, err := Dumps(rows, Options{EnsureASCII: true})
	if err != nil {
		b.Fatal(err)
	}
	b.Run("Dumps", func(b *testing.B) {
		b.ReportAllocs()
		for b.Loop() {
			_, _ = Dumps(rows, Options{EnsureASCII: true})
		}
	})
	b.Run("Loads", func(b *testing.B) {
		b.ReportAllocs()
		for b.Loop() {
			_, _ = Loads([]byte(text))
		}
	})
}
