package service

import (
	"github.com/nkopylov/hindsight-go-port/internal/banks"
	"github.com/nkopylov/hindsight-go-port/internal/engine"
	"github.com/nkopylov/hindsight-go-port/internal/knowledge/kb"
	"github.com/nkopylov/hindsight-go-port/internal/operations"
)

// Rig is a fixture whose settings come from the banks row, for the tests that need a database.
type Rig struct {
	*Service
	Refuse func(texts []string) error
	fix    *fixture
}

// NewRig is a service on fakes for the store, the files and the embedder, over the engine's database.
func NewRig(e *engine.Engine) *Rig {
	f := fixtureOn(e)
	r := &Rig{Service: f.Service, fix: f}
	f.storedConfig = f.readStoredConfig
	f.embedder.refuse = func(items []kb.Input) error {
		if r.Refuse == nil {
			return nil
		}
		return r.Refuse(texts(items))
	}
	return r
}

// Over is the service with the server's banks and operations.
func (r *Rig) Over(b *banks.Service, o *operations.Service) *Service {
	r.Banks, r.Operations = b, o
	return r.Service
}

// Files are the keys in the file storage.
func (r *Rig) Files() []string { return r.fix.files.keys() }

// Found makes every passage of the store a hit of the next searches.
func (r *Rig) Found() {
	s := r.fix.store
	s.hits, s.nearby = nil, map[kb.PassageRef]kb.Passage{}
	for id, d := range s.docs {
		for _, p := range s.passages[id] {
			s.hits = append(s.hits, kb.SearchHit{Document: *d, Passage: p, Score: 0.5})
			s.nearby[kb.PassageRef{DocumentID: id, Index: p.Index}] = p
		}
	}
}

// Missing makes the store answer a search as for a bank it does not hold.
func (r *Rig) Missing() { r.fix.store.missing = true }

// Searches are the searches the store was asked.
func (r *Rig) Searches() []kb.Search { return r.fix.store.searches }
