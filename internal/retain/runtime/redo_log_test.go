package runtime

import (
	"bytes"
	"context"
	"log/slog"
	"testing"

	"github.com/nkopylov/hindsight-go-port/internal/pyjson"
)

func TestAppendRedoLog(t *testing.T) {
	var buf bytes.Buffer
	prev := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&buf, &slog.HandlerOptions{ReplaceAttr: func(_ []string, a slog.Attr) slog.Attr {
		if a.Key == slog.TimeKey {
			return slog.Attr{}
		}
		return a
	}})))
	t.Cleanup(func() { slog.SetDefault(prev) })
	appendRedoLog(context.Background(), "notes", 1)
	appendRedoLog(context.Background(), "None", AppendConflictAttempts)
	want := `level=INFO msg="Append to document notes lost its race (attempt 1) — redoing on the newer document"` + "\n" +
		`level=WARN msg="Append to document None lost its race 3 times; failing so the operation is retried"` + "\n"
	if got := buf.String(); got != want {
		t.Fatalf("log\n%s\nwant\n%s", got, want)
	}
}

func TestAppendDocLabel(t *testing.T) {
	item := func(kv ...any) *pyjson.OrderedMap {
		m := pyjson.NewOrderedMap()
		for i := 0; i < len(kv); i += 2 {
			m.Set(kv[i].(string), kv[i+1])
		}
		return m
	}
	for _, c := range []struct {
		items []*pyjson.OrderedMap
		want  string
	}{
		{nil, "None"},
		{[]*pyjson.OrderedMap{item("content", "a")}, "None"},
		{[]*pyjson.OrderedMap{item("document_id", ""), item("document_id", "d2")}, "d2"},
		{[]*pyjson.OrderedMap{item("document_id", nil), item("document_id", "d2"), item("document_id", "d3")}, "d2"},
	} {
		if got := appendDocLabel(c.items); got != c.want {
			t.Errorf("appendDocLabel = %q, want %q", got, c.want)
		}
	}
}
