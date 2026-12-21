//go:build integration

package runtime_test

import (
	"strings"
	"testing"
	"time"
)

// TestWriteSlots: a retain with no free write slot (HINDSIGHT_API_RETAIN_MAX_CONCURRENT) waits before its database
// phase and writes nothing until one is free, on the streaming path and on the delta path.
func TestWriteSlots(t *testing.T) {
	a := openAppendEnv(t, "HINDSIGHT_API_RETAIN_MAX_CONCURRENT=1", "HINDSIGHT_API_RETAIN_CHUNK_SIZE=200")
	bankID := a.bank("write_slots")
	slots := a.rt.Pipeline.WriteSlots
	if cap(slots) != 1 {
		t.Fatalf("%d write slots, want 1", cap(slots))
	}
	first := strings.Repeat("Alice works at Google. ", 8) + "\n\n"
	for _, body := range []string{first + "Bob works at Microsoft.", first + "Carol works at Amazon."} {
		before := a.documentBody(bankID, "doc")
		slots <- struct{}{}
		done := make(chan error, 1)
		go func() { done <- a.retain(bankID, item("content", body, "document_id", "doc")) }()
		select {
		case err := <-done:
			t.Fatalf("the retain finished without a write slot: %v", err)
		case <-time.After(700 * time.Millisecond):
		}
		if got := a.documentBody(bankID, "doc"); got != before {
			t.Errorf("written without a slot: %q", got)
		}
		<-slots
		if err := <-done; err != nil {
			t.Fatal(err)
		}
		if got := a.documentBody(bankID, "doc"); got != body {
			t.Errorf("document = %q, want %q", got, body)
		}
		if len(slots) != 0 {
			t.Error("the retain kept its write slot")
		}
	}
}

// documentBody is the stored text of a document, "" when there is none.
func (a *appendEnv) documentBody(bankID, documentID string) string {
	a.t.Helper()
	var text string
	c, err := a.e.Pool.Acquire(a.t.Context())
	if err != nil {
		a.t.Fatal(err)
	}
	defer c.Release()
	if err := c.QueryRow(a.t.Context(), "SELECT coalesce(max(original_text), '') FROM "+appendSchema+
		".documents WHERE bank_id = $1 AND id = $2", bankID, documentID).Scan(&text); err != nil {
		a.t.Fatal(err)
	}
	return text
}
