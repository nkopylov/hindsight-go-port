package attachments

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"sync"
	"time"

	"github.com/nkopylov/hindsight-go-port/internal/banks"
	"github.com/nkopylov/hindsight-go-port/internal/db/pool"
	"github.com/nkopylov/hindsight-go-port/internal/engine"
	"github.com/nkopylov/hindsight-go-port/internal/filestore"
	"github.com/nkopylov/hindsight-go-port/internal/store/pg"
)

// Service stores and reads the attachments of an engine's banks.
type Service struct {
	e     *engine.Engine
	banks *banks.Service
	store *pg.Store
}

// New reads the banks through b, whose cache every write of a bank clears.
func New(e *engine.Engine, b *banks.Service) *Service {
	return &Service{e: e, banks: b, store: pg.New(e.Names)}
}

func (s *Service) acquire(ctx context.Context) (*pool.Conn, error) {
	return s.e.Pool.AcquireWithRetry(ctx, time.Duration(s.e.Config.Static.DBPoolSlowAcquireThresholdSeconds*float64(time.Second)))
}

// authorized is ctx in the caller's schema and whether the bank exists there.
func (s *Service) authorized(ctx context.Context, rc *engine.RequestContext, bankID string) (context.Context, bool, error) {
	ctx, _, err := s.e.Scoped(ctx, rc, bankID, engine.NoHook)
	if err != nil {
		return ctx, false, err
	}
	p, err := s.banks.GetProfile(ctx, rc, bankID)
	return ctx, p != nil, err
}

// DocumentAttachments are the attachments one document is about to be retained with.
type DocumentAttachments struct {
	DocumentID  string
	Attachments []Attachment
}

// Store keeps the documents' attachments: the bytes of new ones, then all their rows at once. It
// runs before the retain, which only ever sees placeholders. It returns the short ids of the new ones by document.
func (s *Service) Store(ctx context.Context, rc *engine.RequestContext, bankID string, docs []DocumentAttachments) (map[string][]string, error) {
	ctx, _, err := s.e.Scoped(ctx, rc, bankID, engine.NoHook)
	if err != nil {
		return nil, err
	}
	if _, err := s.banks.EnsureBankExists(ctx, rc, bankID, nil); err != nil {
		return nil, err
	}
	prefix := banks.StoragePrefix(s.e.Names.Schema(ctx), bankID)
	rows := make([][]pg.Attachment, len(docs))
	added := map[string][]string{}
	for i, d := range docs {
		hashes := make([]string, len(d.Attachments))
		for j, a := range d.Attachments {
			hashes[j] = a.Hash
		}
		c, err := s.acquire(ctx)
		if err != nil {
			return nil, err
		}
		stored, err := s.store.StoredAttachmentHashes(ctx, c.Conn, bankID, d.DocumentID, hashes)
		c.Release()
		if err != nil {
			return nil, err
		}
		for _, a := range d.Attachments {
			if stored[a.Hash] {
				continue
			}
			stored[a.Hash] = true
			row := pg.Attachment{Hash: a.Hash, ShortID: a.ShortID(), MediaType: a.MediaType, ByteSize: int64(len(a.Data)), Kind: a.Kind, Filename: a.Filename,
				StorageKey: prefix + "documents/" + banks.KeySegment(d.DocumentID) + "/attachments/sha256-" + a.Hash}
			if err := s.e.Files.Put(ctx, row.StorageKey, a.Data); err != nil {
				return nil, err
			}
			rows[i] = append(rows[i], row)
			added[d.DocumentID] = append(added[d.DocumentID], row.ShortID)
		}
	}
	c, err := s.acquire(ctx)
	if err != nil {
		return nil, err
	}
	defer c.Release()
	err = c.Transaction(ctx, func(ctx context.Context) error {
		for i, d := range docs {
			for _, row := range rows[i] {
				if err := s.store.InsertAttachment(ctx, c.Conn, bankID, d.DocumentID, row); err != nil {
					return err
				}
			}
		}
		return nil
	})
	return added, err
}

// ForDocuments are the attachments of each document, oldest first.
func (s *Service) ForDocuments(ctx context.Context, rc *engine.RequestContext, bankID string, documentIDs []string) (map[string][]pg.Attachment, error) {
	ctx, ok, err := s.authorized(ctx, rc, bankID)
	if err != nil || !ok {
		return nil, err
	}
	c, err := s.acquire(ctx)
	if err != nil {
		return nil, err
	}
	defer c.Release()
	return s.store.DocumentAttachments(ctx, c.Conn, bankID, documentIDs)
}

// Resolve reads the bank's attachments by short id; ids it does not know are left out.
func (s *Service) Resolve(ctx context.Context, rc *engine.RequestContext, bankID string, ids []string) (map[string]pg.Attachment, error) {
	if len(ids) == 0 {
		return nil, nil
	}
	ctx, ok, err := s.authorized(ctx, rc, bankID)
	if err != nil || !ok {
		return nil, err
	}
	c, err := s.acquire(ctx)
	if err != nil {
		return nil, err
	}
	defer c.Release()
	return s.store.BankAttachments(ctx, c.Conn, bankID, ids, nil)
}

// inScope is whether the caller reads a document that carries the attachment.
func (s *Service) inScope(ctx context.Context, scope engine.Scope, bankID, id string) (bool, error) {
	if !scope.Limited() {
		return true, nil
	}
	c, err := s.acquire(ctx)
	if err != nil {
		return false, err
	}
	defer c.Release()
	docs, err := s.store.AttachmentDocuments(ctx, c.Conn, bankID, id)
	if err != nil {
		return false, err
	}
	for _, t := range docs {
		if scope.Reads(t) {
			return true, nil
		}
	}
	return false, nil
}

// Fetch is one attachment with its bytes; nil when the bank, the row or the bytes are missing.
func (s *Service) Fetch(ctx context.Context, rc *engine.RequestContext, bankID, id string) (*Loaded, error) {
	found, err := s.Resolve(ctx, rc, bankID, []string{id})
	if err != nil {
		return nil, err
	}
	a, ok := found[id]
	if !ok {
		return nil, nil
	}
	ctx, scope, err := s.e.Scoped(ctx, rc, bankID, engine.NoHook)
	if err != nil {
		return nil, err
	}
	if ok, err := s.inScope(ctx, scope, bankID, id); err != nil || !ok {
		return nil, err
	}
	data, err := s.e.Files.Get(ctx, a.StorageKey)
	var gone *filestore.NotFoundError
	if errors.As(err, &gone) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &Loaded{MediaType: a.MediaType, Data: data}, nil
}

// Chunk is a chunk's text with the document it belongs to.
type Chunk struct {
	ID         string
	DocumentID *string
	Text       string
}

// ForChunks are the attachments each chunk's text names, in order; a chunk with none is left out.
func (s *Service) ForChunks(ctx context.Context, rc *engine.RequestContext, bankID string, chunks []Chunk) (map[string][]pg.Attachment, error) {
	refs := map[string][]pg.AttachmentRef{}
	for _, ch := range chunks {
		if ids := PlaceholderIDs(ch.Text); ids != nil {
			refs[ch.ID] = []pg.AttachmentRef{{DocumentID: ch.DocumentID, IDs: ids}}
		}
	}
	if len(refs) == 0 {
		return nil, nil
	}
	ctx, ok, err := s.authorized(ctx, rc, bankID)
	if err != nil || !ok {
		return nil, err
	}
	c, err := s.acquire(ctx)
	if err != nil {
		return nil, err
	}
	defer c.Release()
	return s.resolveRefs(ctx, c, bankID, refs)
}

// ForMemories are the attachments each memory was extracted from, an observation's being those of
// its source memories; a memory with none is left out.
func (s *Service) ForMemories(ctx context.Context, rc *engine.RequestContext, bankID string, unitIDs, observationIDs []string) (map[string][]pg.Attachment, error) {
	if len(unitIDs) == 0 {
		return nil, nil
	}
	ctx, ok, err := s.authorized(ctx, rc, bankID)
	if err != nil || !ok {
		return nil, err
	}
	c, err := s.acquire(ctx)
	if err != nil {
		return nil, err
	}
	defer c.Release()
	own, err := s.store.MemoryAttachmentRefs(ctx, c.Conn, bankID, unitIDs)
	if err != nil {
		return nil, err
	}
	refs := map[string][]pg.AttachmentRef{}
	for id, ref := range own {
		refs[id] = []pg.AttachmentRef{ref}
	}
	if len(observationIDs) > 0 {
		derived, err := s.store.ObservationAttachmentRefs(ctx, c.Conn, bankID, observationIDs)
		if err != nil {
			return nil, err
		}
		for id, r := range derived {
			refs[id] = r
		}
	}
	return s.resolveRefs(ctx, c, bankID, refs)
}

func (s *Service) resolveRefs(ctx context.Context, c *pool.Conn, bankID string, refs map[string][]pg.AttachmentRef) (map[string][]pg.Attachment, error) {
	key := func(doc *string) string {
		if doc == nil {
			return ""
		}
		return "=" + *doc
	}
	wanted := map[string]*pg.AttachmentRef{}
	for _, l := range refs {
		for _, r := range l {
			w := wanted[key(r.DocumentID)]
			if w == nil {
				w = &pg.AttachmentRef{DocumentID: r.DocumentID}
				wanted[key(r.DocumentID)] = w
			}
			w.IDs = append(w.IDs, r.IDs...)
		}
	}
	found := map[string]map[string]pg.Attachment{}
	for k, w := range wanted {
		var err error
		if found[k], err = s.store.BankAttachments(ctx, c.Conn, bankID, w.IDs, w.DocumentID); err != nil {
			return nil, err
		}
	}
	out := map[string][]pg.Attachment{}
	for unit, l := range refs {
		for _, r := range l {
			for _, id := range r.IDs {
				a, ok := found[key(r.DocumentID)][id]
				if !ok {
					continue
				}
				if i := slices.IndexFunc(out[unit], func(x pg.Attachment) bool { return x.ShortID == id }); i >= 0 {
					out[unit][i] = a
				} else {
					out[unit] = append(out[unit], a)
				}
			}
		}
	}
	return out, nil
}

// Source gives extraction the attachments behind placeholder ids; ones it cannot read are left out.
type Source interface {
	Load(ctx context.Context, ids []string) (map[string]Loaded, error)
}

// InMemory is the attachments of a dry run, which stores none.
type InMemory map[string]Loaded

func (m InMemory) Load(context.Context, []string) (map[string]Loaded, error) { return m, nil }

const loaderCacheBytes = 64 << 20

// Loader reads a bank's attachments for one retain and keeps up to 64 MiB of them.
type Loader struct {
	s         *Service
	bankID    string
	filenames map[string]string
	mu        sync.Mutex
	cache     map[string]Loaded
	cached    int
}

// Loader is a Source over the bank; filenames are the names the retain gives its attachments.
func (s *Service) Loader(bankID string, filenames map[string]string) *Loader {
	return &Loader{s: s, bankID: bankID, filenames: filenames, cache: map[string]Loaded{}}
}

func (l *Loader) Load(ctx context.Context, ids []string) (map[string]Loaded, error) {
	out := map[string]Loaded{}
	var missing []string
	l.mu.Lock()
	for _, id := range ids {
		if a, ok := l.cache[id]; ok {
			out[id] = a
		} else if !slices.Contains(missing, id) {
			missing = append(missing, id)
		}
	}
	l.mu.Unlock()
	if len(missing) == 0 {
		return out, nil
	}
	c, err := l.s.acquire(ctx)
	if err != nil {
		return nil, err
	}
	rows, err := l.s.store.BankAttachments(ctx, c.Conn, l.bankID, missing, nil)
	c.Release()
	if err != nil {
		return nil, err
	}
	for _, id := range missing {
		row, ok := rows[id]
		if !ok {
			slog.WarnContext(ctx, fmt.Sprintf("No attachments row for %s in bank %s; extracting without it", id, l.bankID))
			continue
		}
		data, err := l.s.e.Files.Get(ctx, row.StorageKey)
		var gone *filestore.NotFoundError
		if errors.As(err, &gone) {
			slog.WarnContext(ctx, fmt.Sprintf("attachments row for %s in bank %s points at missing key %s; extracting without it", id, l.bankID, row.StorageKey))
			continue
		}
		if err != nil {
			return nil, err
		}
		a := Loaded{MediaType: row.MediaType, Data: data, Kind: row.Kind, Filename: l.filenames[id]}
		if a.Filename == "" && row.Filename != nil {
			a.Filename = *row.Filename
		}
		out[id] = a
		l.mu.Lock()
		if _, ok := l.cache[id]; !ok && l.cached+len(data) <= loaderCacheBytes {
			l.cache[id] = a
			l.cached += len(data)
		}
		l.mu.Unlock()
	}
	return out, nil
}
