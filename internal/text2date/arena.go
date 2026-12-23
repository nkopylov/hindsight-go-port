package text2date

import "sync"

// arena hands out the zeroed work buffers of one parse. What was taken after a mark is free again
// after release(mark).
type arena struct {
	buf []float32
	off int
}

const (
	arenaStart = 1 << 16
	arenaKeep  = 1 << 19
)

var arenas = sync.Pool{New: func() any { return &arena{buf: make([]float32, arenaStart)} }}

func (a *arena) take(n int) []float32 {
	if a.off+n > len(a.buf) {
		// Slices already handed out keep the old block; offsets stay valid marks.
		a.buf = make([]float32, max(2*len(a.buf), a.off+n))
	}
	s := a.buf[a.off : a.off+n : a.off+n]
	a.off += n
	clear(s)
	return s
}

func (a *arena) panels(k, n int) panels {
	return panels{w: a.take(panelSize(k, n)), k: k, n: n}
}

func (a *arena) release(mark int) { a.off = mark }

func (a *arena) free() {
	if len(a.buf) <= arenaKeep {
		a.off = 0
		arenas.Put(a)
	}
}
