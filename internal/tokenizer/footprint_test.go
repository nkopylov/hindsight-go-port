package tokenizer

import (
	"runtime"
	"testing"
)

// maxFootprint bounds the live heap the two vocabularies add (P6.1: VmHWM ≤ 256 MB in total).
const maxFootprint = 32 << 20

func liveHeap() (live, allocated uint64) {
	runtime.GC()
	runtime.GC()
	var m runtime.MemStats
	runtime.ReadMemStats(&m)
	return m.HeapAlloc, m.TotalAlloc
}

func TestTokenizerFootprint(t *testing.T) {
	var total uint64
	for _, name := range supported {
		if encodings[name].enc != nil {
			t.Skipf("%s already loaded in this test binary: run with -run TestTokenizerFootprint alone", name)
		}
		before, allocBefore := liveHeap()
		e := mustGet(t, name)
		e.Count("warm up the split pattern")
		after, allocAfter := liveHeap()
		runtime.KeepAlive(e)
		d := after - min(after, before)
		total += d
		t.Logf("footprint %s: %.1f MiB live heap, %.1f MiB allocated while loading, %d ranks", name,
			float64(d)/(1<<20), float64(allocAfter-allocBefore)/(1<<20), len(e.ranks))
	}
	t.Logf("footprint total: %.1f MiB live heap", float64(total)/(1<<20))
	if total > maxFootprint {
		t.Errorf("vocabularies take %.1f MiB of live heap, over %d MiB", float64(total)/(1<<20), maxFootprint>>20)
	}
}
