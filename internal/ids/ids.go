// Package ids is the only place that mints random ids (14 §11). A Generator draws version-4 UUIDs from
// an injectable byte source: crypto/rand in the server, NewSequence in tests that pin ids.
package ids

import (
	"crypto/rand"
	"encoding/binary"
	"encoding/hex"
	"fmt"
	"io"
	"sync"

	"github.com/google/uuid"
)

// Generator mints ids from its source; it is safe for concurrent use.
type Generator struct {
	mu  sync.Mutex
	src io.Reader
}

func New(src io.Reader) *Generator { return &Generator{src: src} }

// Default draws from crypto/rand.
var Default = New(rand.Reader)

// NewUUID returns a version-4 UUID; it panics if the source fails, as uuid.New does.
func (g *Generator) NewUUID() uuid.UUID {
	g.mu.Lock()
	defer g.mu.Unlock()
	u, err := uuid.NewRandomFromReader(g.src)
	if err != nil {
		panic(fmt.Errorf("ids: %w", err))
	}
	return u
}

// NewHex returns a version-4 UUID as 32 lowercase hex digits without dashes.
func (g *Generator) NewHex() string {
	u := g.NewUUID()
	return hex.EncodeToString(u[:])
}

// Fill fills p with random bytes from the source; it panics if the source fails.
func (g *Generator) Fill(p []byte) {
	g.mu.Lock()
	defer g.mu.Unlock()
	if _, err := io.ReadFull(g.src, p); err != nil {
		panic(fmt.Errorf("ids: %w", err))
	}
}

func NewUUID() uuid.UUID { return Default.NewUUID() }

func NewHex() string { return Default.NewHex() }

// NewSequence returns a source whose n-th 16-byte block is n big-endian (from 0), so the n-th UUID
// drawn from a fresh Generator is 00000000-0000-4000-8000-<n as 12 hex digits> for n < 2^48.
func NewSequence() io.Reader { return &sequence{} }

type sequence struct {
	n   uint64
	off int
}

func (s *sequence) Read(p []byte) (int, error) {
	var block [16]byte
	for i := range p {
		binary.BigEndian.PutUint64(block[8:], s.n)
		p[i] = block[s.off]
		s.off++
		if s.off == len(block) {
			s.off = 0
			s.n++
		}
	}
	return len(p), nil
}
