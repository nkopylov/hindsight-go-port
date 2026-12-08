package outbox

import (
	"testing"
	"time"

	"github.com/nkopylov/hindsight-go-port/internal/pyjson"
)

func TestEventJSON(t *testing.T) {
	data := pyjson.NewOrderedMap()
	data.Set("document_id", "дневник")
	data.Set("tags", []any{"a"})
	data.Set("memory_unit_count", int64(3))
	at := time.Date(2026, 2, 8, 10, 0, 0, 0, time.FixedZone("", 3600))
	ev := Event{EventID: "e", Event: EventRetainCompleted, BankID: "b", OperationID: "o", Status: "completed",
		Timestamp: at, Data: data}
	got, err := ev.JSON()
	if err != nil {
		t.Fatal(err)
	}
	want := `{"event_id":"e","event":"retain.completed","bank_id":"b","operation_id":"o","status":"completed",` +
		`"timestamp":"2026-02-08T09:00:00Z","data":{"document_id":"дневник","tags":["a"],"memory_unit_count":3}}`
	if got != want {
		t.Fatalf("JSON = %s\nwant   %s", got, want)
	}
	if s := isoZ(at.Add(120 * time.Millisecond)); s != "2026-02-08T09:00:00.120000Z" {
		t.Fatalf("isoZ = %s", s)
	}
}
