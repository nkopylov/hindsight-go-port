// Package semaphore is the process-wide LLM concurrency cap: a counting semaphore whose released
// permits are handed straight to the next waiter chosen by a fair queue (tenant, then bank, then
// document), with background waiters served only when no foreground one is queued.
package semaphore

import (
	"context"
	"slices"
	"sync"
)

// oldestEvery is the bank turn period on which the longest-waiting document is served instead of
// the one with the fewest waiting calls.
const oldestEvery = 4

// Lane says which line a waiter joins. A nil Tenant, Bank or Document is Python's None, distinct
// from "".
type Lane struct {
	Background bool
	Tenant     *string
	Bank       *string
	Document   *string
}

type key struct {
	s  string
	ok bool
}

func keyOf(p *string) key {
	if p == nil {
		return key{}
	}
	return key{*p, true}
}

type ticket struct {
	tenant, bank, document key
	seq                    uint64
	granted                bool
	ready                  chan struct{}
	queue                  *fairQueue
}

type docLine struct {
	key     key
	tickets []*ticket
}

type bankLine struct {
	key  key
	docs []*docLine
}

type tenantLine struct {
	key   key
	banks []*bankLine
}

type fairQueue struct {
	tenants []*tenantLine
	turns   map[[2]key]int
	seq     uint64
}

func (q *fairQueue) empty() bool { return len(q.tenants) == 0 }

func find[T any](s []*T, k key, keyOf func(*T) key) int {
	return slices.IndexFunc(s, func(x *T) bool { return keyOf(x) == k })
}

func tenantKey(t *tenantLine) key { return t.key }
func bankKey(b *bankLine) key     { return b.key }
func docKey(d *docLine) key       { return d.key }

func (q *fairQueue) push(t *ticket) {
	t.seq = q.seq
	q.seq++
	t.queue = q
	ti := find(q.tenants, t.tenant, tenantKey)
	if ti < 0 {
		q.tenants = append(q.tenants, &tenantLine{key: t.tenant})
		ti = len(q.tenants) - 1
	}
	tl := q.tenants[ti]
	bi := find(tl.banks, t.bank, bankKey)
	if bi < 0 {
		tl.banks = append(tl.banks, &bankLine{key: t.bank})
		bi = len(tl.banks) - 1
	}
	bl := tl.banks[bi]
	di := find(bl.docs, t.document, docKey)
	if di < 0 {
		bl.docs = append(bl.docs, &docLine{key: t.document})
		di = len(bl.docs) - 1
	}
	bl.docs[di].tickets = append(bl.docs[di].tickets, t)
}

func (q *fairQueue) pop() *ticket {
	tl := q.tenants[0]
	bl := tl.banks[0]
	turnKey := [2]key{tl.key, bl.key}
	if q.turns == nil {
		q.turns = map[[2]key]int{}
	}
	turn := q.turns[turnKey] + 1
	q.turns[turnKey] = turn
	best := bl.docs[0]
	for _, d := range bl.docs[1:] {
		if turn%oldestEvery == 0 {
			if d.tickets[0].seq < best.tickets[0].seq {
				best = d
			}
		} else if len(d.tickets) < len(best.tickets) {
			best = d
		}
	}
	t := best.tickets[0]
	q.remove(t)
	if bi := find(tl.banks, bl.key, bankKey); bi >= 0 {
		tl.banks = append(slices.Delete(tl.banks, bi, bi+1), bl)
	}
	if ti := find(q.tenants, tl.key, tenantKey); ti >= 0 {
		q.tenants = append(slices.Delete(q.tenants, ti, ti+1), tl)
	}
	return t
}

func (q *fairQueue) remove(t *ticket) {
	ti := find(q.tenants, t.tenant, tenantKey)
	tl := q.tenants[ti]
	bi := find(tl.banks, t.bank, bankKey)
	bl := tl.banks[bi]
	di := find(bl.docs, t.document, docKey)
	dl := bl.docs[di]
	dl.tickets = slices.DeleteFunc(dl.tickets, func(x *ticket) bool { return x == t })
	if len(dl.tickets) == 0 {
		bl.docs = slices.Delete(bl.docs, di, di+1)
	}
	if len(bl.docs) == 0 {
		tl.banks = slices.Delete(tl.banks, bi, bi+1)
		delete(q.turns, [2]key{t.tenant, t.bank})
	}
	if len(tl.banks) == 0 {
		q.tenants = slices.Delete(q.tenants, ti, ti+1)
	}
}

// Semaphore is a counting semaphore with fair handoff. The zero value is not usable; see New.
type Semaphore struct {
	capacity   int
	mu         sync.Mutex
	free       int
	waiters    fairQueue
	background fairQueue
}

func New(capacity int) *Semaphore { return &Semaphore{capacity: capacity, free: capacity} }

func (s *Semaphore) Capacity() int { return s.capacity }

// Locked reports whether an Acquire would wait.
func (s *Semaphore) Locked() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.free == 0 || !s.waiters.empty() || !s.background.empty()
}

// Acquire waits for a permit. When ctx ends first it returns ctx.Err(), passing on a permit that
// was handed to it in the meantime.
func (s *Semaphore) Acquire(ctx context.Context, lane Lane) error {
	t := s.enqueue(lane)
	if t == nil {
		return nil
	}
	select {
	case <-t.ready:
		return nil
	case <-ctx.Done():
		s.cancel(t)
		return ctx.Err()
	}
}

func (s *Semaphore) Release() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.handOn()
}

// enqueue takes a free permit and returns nil, or queues a ticket and returns it.
func (s *Semaphore) enqueue(lane Lane) *ticket {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.waiters.empty() && s.background.empty() && s.free > 0 {
		s.free--
		return nil
	}
	t := &ticket{tenant: keyOf(lane.Tenant), bank: keyOf(lane.Bank), document: keyOf(lane.Document), ready: make(chan struct{})}
	if lane.Background {
		s.background.push(t)
	} else {
		s.waiters.push(t)
	}
	return t
}

func (s *Semaphore) cancel(t *ticket) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if t.granted {
		s.handOn()
	} else {
		t.queue.remove(t)
	}
}

func (s *Semaphore) handOn() {
	var t *ticket
	switch {
	case !s.waiters.empty():
		t = s.waiters.pop()
	case !s.background.empty():
		t = s.background.pop()
	default:
		s.free++
		return
	}
	t.granted = true
	close(t.ready)
}
