package temporal

import (
	"runtime"
	"testing"
)

// maxLocalesFootprint bounds the live heap of the en, ru and de locales (P6.1: idle RSS ≤ 100 MB).
const maxLocalesFootprint = 10 << 20

func liveHeap() uint64 {
	runtime.GC()
	runtime.GC()
	var m runtime.MemStats
	runtime.ReadMemStats(&m)
	return m.HeapAlloc
}

func TestAnalyzerFootprint(t *testing.T) {
	langs := []string{"en", "ru", "de"}
	before := liveHeap()
	built := make([]*locale, len(langs))
	for i, code := range langs {
		built[i] = buildLocale(code)
	}
	after := liveHeap()
	d := after - min(after, before)
	runtime.KeepAlive(built)
	t.Logf("footprint en+ru+de locales: %.1f MiB live heap", float64(d)/(1<<20))
	if d > maxLocalesFootprint {
		t.Errorf("locales take %.1f MiB of live heap, over %d MiB", float64(d)/(1<<20), maxLocalesFootprint>>20)
	}

	first, err := NewAnalyzer(langs, nil)
	if err != nil {
		t.Fatal(err)
	}
	before = liveHeap()
	second, err := NewAnalyzer(langs, nil)
	if err != nil {
		t.Fatal(err)
	}
	if after := liveHeap(); after > before+64<<10 {
		d := after - before
		t.Errorf("a second analyzer adds %d KiB of live heap", d>>10)
	}
	runtime.KeepAlive(second)
	for i := range first.locales {
		if first.locales[i] != second.locales[i] || NewLocale(langs[i]).l != first.locales[i] {
			t.Errorf("locale %s is not shared", langs[i])
		}
	}
}
