package ids

import (
	"bytes"
	"regexp"
	"sync"
	"testing"
)

func TestSequenceGivesFixedIDs(t *testing.T) {
	g := New(NewSequence())
	want := []string{
		"00000000-0000-4000-8000-000000000000",
		"00000000-0000-4000-8000-000000000001",
		"00000000-0000-4000-8000-000000000002",
	}
	for i, w := range want {
		if got := g.NewUUID().String(); got != w {
			t.Fatalf("uuid %d: got %s, want %s", i, got, w)
		}
	}
	if got, w := g.NewHex(), "00000000000040008000000000000003"; got != w {
		t.Fatalf("hex: got %s, want %s", got, w)
	}
	if got, w := g.NewUUID().String(), "00000000-0000-4000-8000-000000000004"; got != w {
		t.Fatalf("after hex: got %s, want %s", got, w)
	}
}

func TestSequenceRepeats(t *testing.T) {
	a, b := New(NewSequence()), New(NewSequence())
	for i := range 1000 {
		if x, y := a.NewUUID(), b.NewUUID(); x != y {
			t.Fatalf("draw %d: %s != %s", i, x, y)
		}
	}
}

func TestReaderBytesBecomeV4(t *testing.T) {
	src := bytes.Repeat([]byte{0xff}, 32)
	g := New(bytes.NewReader(src))
	if got, w := g.NewUUID().String(), "ffffffff-ffff-4fff-bfff-ffffffffffff"; got != w {
		t.Fatalf("got %s, want %s", got, w)
	}
	if got, w := g.NewHex(), "ffffffffffff4fffbfffffffffffffff"; got != w {
		t.Fatalf("got %s, want %s", got, w)
	}
}

func TestExhaustedSourcePanics(t *testing.T) {
	g := New(bytes.NewReader(make([]byte, 8)))
	defer func() {
		if recover() == nil {
			t.Fatal("no panic on short source")
		}
	}()
	g.NewUUID()
}

var (
	reUUID = regexp.MustCompile(`^[0-9a-f]{8}-[0-9a-f]{4}-4[0-9a-f]{3}-[89ab][0-9a-f]{3}-[0-9a-f]{12}$`)
	reHex  = regexp.MustCompile(`^[0-9a-f]{12}4[0-9a-f]{3}[89ab][0-9a-f]{15}$`)
)

func TestDefaultIsRandomV4(t *testing.T) {
	seen := map[string]bool{}
	for range 1000 {
		u := NewUUID().String()
		if !reUUID.MatchString(u) {
			t.Fatalf("not a v4 uuid: %s", u)
		}
		h := NewHex()
		if !reHex.MatchString(h) {
			t.Fatalf("not uuid4 hex: %s", h)
		}
		if seen[u] || seen[h] {
			t.Fatalf("repeat: %s %s", u, h)
		}
		seen[u], seen[h] = true, true
	}
}

func TestConcurrentDrawsAreDistinct(t *testing.T) {
	g := New(NewSequence())
	const workers, per = 8, 500
	out := make(chan string, workers*per)
	var wg sync.WaitGroup
	for range workers {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for range per {
				out <- g.NewUUID().String()
			}
		}()
	}
	wg.Wait()
	close(out)
	seen := map[string]bool{}
	for u := range out {
		if seen[u] {
			t.Fatalf("repeat %s", u)
		}
		seen[u] = true
	}
	if len(seen) != workers*per {
		t.Fatalf("got %d ids", len(seen))
	}
}
