package service

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"slices"
	"strings"
	"unicode/utf8"

	"github.com/jackc/pgx/v5"

	"github.com/nkopylov/hindsight-go-port/internal/banks"
	"github.com/nkopylov/hindsight-go-port/internal/engine"
	"github.com/nkopylov/hindsight-go-port/internal/ids"
	"github.com/nkopylov/hindsight-go-port/internal/knowledge/kb"
	"github.com/nkopylov/hindsight-go-port/internal/pyfmt"
	"github.com/nkopylov/hindsight-go-port/internal/pyjson"
	"github.com/nkopylov/hindsight-go-port/internal/pyval"
	"github.com/nkopylov/hindsight-go-port/internal/tokenizer"
)

// pipelineVersion is part of every content hash; it follows the original's _PIPELINE_VERSION.
const pipelineVersion = 10

const fileChunk = 4 * 1024 * 1024

// Item is one document to ingest: a file, or a text in Data.
type Item struct {
	Data []byte
	// File is an uploaded file, read in pieces in place of Data.
	File        io.ReadSeeker
	Filename    *string
	ContentType string
	DocumentID  *string
	Tags        []string
	Strategy    *string

	size int64
}

func (i *Item) open() (io.Reader, error) {
	if i.File == nil {
		return bytes.NewReader(i.Data), nil
	}
	_, err := i.File.Seek(0, io.SeekStart)
	return i.File, err
}

func (i *Item) measure() (err error) {
	i.size = int64(len(i.Data))
	if i.File != nil {
		i.size, err = i.File.Seek(0, io.SeekEnd)
	}
	return err
}

// IngestResult names what an ingest took in.
type IngestResult struct {
	DocumentIDs []string
	// OperationID is the queued operation, "" when nothing was queued; it processes Queued documents.
	OperationID string
	Queued      int
	// UnchangedDocumentIDs are identical to what is stored: neither queued nor processed.
	UnchangedDocumentIDs []string
}

type entry struct {
	documentID string
	item       *Item
	kind       Kind
}

// work is one stored document to process, as the task payload carries it.
type work struct {
	documentID string
	storageKey string
	// wasSplit: it was a ready document an ingestion strategy had split into files.
	wasSplit bool
	// size is not in the payload: a worker has the file itself.
	size int64
}

func (w work) payload() *pyjson.OrderedMap {
	m := pyjson.NewOrderedMap()
	m.Set("document_id", w.documentID)
	m.Set("storage_key", w.storageKey)
	if w.wasSplit {
		m.Set("was_split", true)
	}
	return m
}

// Ingest stores the items and queues one operation that processes them all, or with wait processes them here. An
// unchanged item is skipped.
func (s *Service) Ingest(ctx context.Context, rc *engine.RequestContext, bankID string, items []*Item, wait bool) (*IngestResult, error) {
	ctx, err := s.openBank(ctx, rc, bankID)
	if err != nil {
		return nil, err
	}
	settings, err := s.bankSettings(ctx, bankID)
	if err != nil {
		return nil, err
	}
	entries := make([]entry, len(items))
	for i, item := range items {
		kind, err := s.checkItem(item, settings)
		if err != nil {
			return nil, err
		}
		id := deref(item.DocumentID)
		if id == "" {
			id = ids.NewUUID().String()
		}
		entries[i] = entry{id, item, kind}
	}
	res := &IngestResult{UnchangedDocumentIDs: []string{}}
	for _, e := range entries {
		if slices.Contains(res.DocumentIDs, e.documentID) {
			return nil, refuse(400, "document '%s' appears more than once in this ingest", e.documentID)
		}
		res.DocumentIDs = append(res.DocumentIDs, e.documentID)
	}
	saved, err := s.save(ctx, bankID, entries, settings)
	if err != nil {
		return nil, err
	}
	var todo []work
	for i, w := range saved {
		if w == nil {
			res.UnchangedDocumentIDs = append(res.UnchangedDocumentIDs, entries[i].documentID)
			continue
		}
		todo = append(todo, *w)
	}
	if len(todo) == 0 {
		return res, nil
	}
	if wait {
		return res, s.processBatch(ctx, bankID, todo, false)
	}
	res.Queued = len(todo)
	res.OperationID, err = s.queue(ctx, bankID, todo)
	return res, err
}

func pyName(p *string) string {
	if p == nil {
		return "None"
	}
	return *p
}

// checkItem refuses what cannot be ingested and tells how the rest will be split.
func (s *Service) checkItem(item *Item, settings kb.Settings) (Kind, error) {
	if err := item.measure(); err != nil {
		return "", err
	}
	kind := s.Media.Classify(item.ContentType, item.Filename)
	var mediaType kb.MediaType
	if kind != "" {
		mediaType = s.Media.MediaTypeOf(kind, item.Filename)
	}
	limit, env, what := s.cfg.KBMaxFileMb, "HINDSIGHT_API_KB_MAX_FILE_MB", ""
	if typed := s.cfg.KBMaxFileMbByMediaType[string(mediaType)]; typed > 0 {
		limit, env, what = typed, "HINDSIGHT_API_KB_MAX_FILE_MB_BY_MEDIA_TYPE", " for "+string(mediaType)
	}
	if item.size > int64(limit)*bytesPerMegabyte {
		return "", refuse(413, "'%s' is %.1fMB; the limit%s is %dMB (%s)",
			pyName(item.Filename), float64(item.size)/bytesPerMegabyte, what, limit, env)
	}
	if item.size == 0 {
		return "", refuse(400, "'%s' is empty", pyName(item.Filename))
	}
	strategy := deref(item.Strategy)
	if strategy == "" {
		strategy = deref(s.cfg.KBIngestDefaultStrategy)
	}
	if strategy != "" {
		return "", refuse(400, "unknown ingestion strategy '%s' (this server has: none)", strategy)
	}
	return kind, s.checkKind(kind, mediaType, item, settings)
}

func (s *Service) checkKind(kind Kind, mediaType kb.MediaType, item *Item, settings kb.Settings) error {
	name := pyName(item.Filename)
	if kind == "" {
		return refuse(415, "unsupported file type for '%s' (%s). Knowledge banks take PDF, "+
			"images, audio, video, text, Markdown, JSON, CSV, HTML and Office documents.", name, item.ContentType)
	}
	if slices.Contains(s.cfg.KBDisabledMediaTypes, string(mediaType)) {
		return refuse(415, "'%s' is %s, which this server does not ingest "+
			"(HINDSIGHT_API_KB_DISABLED_MEDIA_TYPES)", name, mediaType)
	}
	if slices.Contains(settings.DisabledMediaTypes, mediaType) {
		return refuse(415, "'%s' is %s, which this bank does not ingest (its disabled_media_types)", name, mediaType)
	}
	e, err := s.theEmbedder()
	if err != nil {
		return err
	}
	embeds := e.Modalities()
	// A PDF takes either: its page images, or its text layer alone with a text-only model.
	if embeds[kb.Modality(kind)] || kind == KindPDF && (embeds[kb.Image] || embeds[kb.Text]) {
		return nil
	}
	var names []string
	for m, ok := range embeds {
		if ok {
			names = append(names, string(m))
		}
	}
	slices.Sort(names)
	return refuse(415, "'%s' is %s, but the knowledge embedder only embeds %s. Configure HINDSIGHT_API_KB_EMBEDDINGS_PROVIDER "+
		"with a model that embeds it.", name, mediaType, strings.Join(names, ", "))
}

// contentHash covers the file and all that decides what it becomes, so a file is split again once that changes.
func (s *Service) contentHash(ctx context.Context, e entry, st kb.Settings) (string, error) {
	embedder, err := s.theEmbedder()
	if err != nil {
		return "", err
	}
	dimension, err := embedder.Dimension(ctx)
	if err != nil {
		return "", err
	}
	r, err := e.item.open()
	if err != nil {
		return "", err
	}
	digest := sha256.New()
	if _, err := io.Copy(digest, r); err != nil {
		return "", err
	}
	bands := "False"
	if st.PDFBands {
		bands = "True"
	}
	_, _ = fmt.Fprintf(digest, "v%d|%s|%s:%s:%d|%d|%d|%d|%d|%d|%s|%s|%d", pipelineVersion, e.kind, embedder.Provider(), embedder.Model(),
		dimension, st.PDFPagePixels, st.ImageTokens, st.AudioWindowSeconds, st.VideoWindowSeconds, st.MediaOverlapSeconds,
		pyfmt.FloatRepr(s.cfg.KBPdfTextWeight), bands, st.TextPassageTokens)
	return hex.EncodeToString(digest.Sum(nil)), nil
}

// contentTokens is a document's billable size: a text's tokens, any other file's size.
func contentTokens(item *Item, enc *tokenizer.Encoding) (int, error) {
	if !strings.HasPrefix(item.ContentType, "text/") {
		return int((item.size + mediaBytesPerContentToken - 1) / mediaBytesPerContentToken), nil
	}
	r, err := item.open()
	if err != nil {
		return 0, err
	}
	total, buf := 0, make([]byte, min(item.size, fileChunk))
	if item.File == nil {
		buf = make([]byte, item.size)
	}
	for {
		n, err := io.ReadFull(r, buf)
		if n > 0 {
			total += enc.Count(strings.ToValidUTF8(string(buf[:n]), ""))
		}
		if errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) {
			return total, nil
		}
		if err != nil {
			return 0, err
		}
	}
}

func sameTags(a, b []string) bool {
	in := func(x, y []string) bool {
		return !slices.ContainsFunc(x, func(t string) bool { return !slices.Contains(y, t) })
	}
	return in(a, b) && in(b, a)
}

// save stores the entries' files, then their rows as pending documents, so a row never names a file that is not there
// yet; an unchanged entry's work is nil.
func (s *Service) save(ctx context.Context, bankID string, entries []entry, settings kb.Settings) ([]*work, error) {
	if len(entries) == 0 {
		return nil, nil
	}
	enc, err := s.tokens()
	if err != nil {
		return nil, err
	}
	documentIDs := make([]string, len(entries))
	for i, e := range entries {
		documentIDs[i] = e.documentID
	}
	existing, err := s.Store.GetDocuments(ctx, bankID, documentIDs)
	if err != nil {
		return nil, err
	}
	saved := make([]*work, len(entries))
	var rows []kb.Document
	var files []func() error
	for i, e := range entries {
		item := e.item
		if deref(item.Filename) == "" {
			name := e.documentID + ".md"
			item.Filename = &name
		}
		hash, err := s.contentHash(ctx, e, settings)
		if err != nil {
			return nil, err
		}
		before, exists := existing[e.documentID]
		if exists && before.ContentHash == hash && before.Status == kb.Ready && sameTags(before.Tags, item.Tags) &&
			deref(before.Filename) == *item.Filename && before.ContentType == item.ContentType {
			continue
		}
		tokens, err := contentTokens(item, enc)
		if err != nil {
			return nil, err
		}
		key := s.storagePrefix(ctx, bankID) + "files/" + ids.NewUUID().String() + "/" + banks.KeySegment(*item.Filename)
		files = append(files, func() error { return s.putItem(ctx, key, item) })
		// A ready document without passages is one a strategy split into files.
		saved[i] = &work{documentID: e.documentID, storageKey: key, size: item.size,
			wasSplit: exists && before.Status == kb.Ready && before.PassageCount == 0}
		rows = append(rows, kb.Document{
			ID: e.documentID, Filename: item.Filename, ContentType: item.ContentType, MediaType: s.Media.MediaTypeOf(e.kind, item.Filename),
			SizeBytes: item.size, StorageKey: &key, ContentHash: hash, Status: kb.Pending, PassageCount: before.PassageCount,
			Tags: item.Tags, ContentTokens: tokens,
		})
	}
	if err := together(fileSaveConcurrency, files); err != nil {
		return nil, err
	}
	previous, err := s.Store.PutDocuments(ctx, bankID, rows)
	if err != nil {
		return nil, err
	}
	var stale []string
	for _, d := range rows {
		if old := deref(previous[d.ID]); old != "" && old != *d.StorageKey {
			stale = append(stale, old)
		}
	}
	s.deleteKeys(ctx, stale)
	return saved, nil
}

func (s *Service) putItem(ctx context.Context, key string, item *Item) error {
	if item.File == nil {
		return s.Files.Put(ctx, key, item.Data)
	}
	r, err := item.open()
	if err != nil {
		return err
	}
	return s.Files.PutStream(ctx, key, r)
}

// deleteKeys drops stored files; one left behind is harmless, so a failure is only logged.
func (s *Service) deleteKeys(ctx context.Context, keys []string) {
	if len(keys) == 0 {
		return
	}
	defer kb.Timed(ctx, "file.delete")()
	for _, key := range keys {
		if err := s.Files.Delete(ctx, key); err != nil {
			slog.WarnContext(ctx, fmt.Sprintf("Could not delete knowledge file %s: %v", key, err))
		}
	}
}

// queue writes one parent operation and its children in one transaction, and answers the parent's id.
func (s *Service) queue(ctx context.Context, bankID string, todo []work) (string, error) {
	packed := children(todo, s.cfg.KBIngestChildBytes)
	parentID := ids.NewUUID().String()
	c, err := s.acquire(ctx)
	if err != nil {
		return "", err
	}
	defer c.Release()
	table := s.table(ctx, "async_operations")
	err = c.Transaction(ctx, func(ctx context.Context) error {
		var one int
		err := c.QueryRow(ctx, "SELECT 1 FROM "+s.table(ctx, "banks")+" WHERE bank_id = $1", bankID).Scan(&one)
		if errors.Is(err, pgx.ErrNoRows) {
			return bankNotFound(bankID)
		}
		if err != nil {
			return err
		}
		meta := pyjson.NewOrderedMap()
		meta.Set("document_ids", documentIDsOf(todo))
		meta.Set("num_sub_batches", int64(len(packed)))
		meta.Set("is_parent", true)
		if _, err := c.Exec(ctx, "INSERT INTO "+table+" (operation_id, bank_id, operation_type, result_metadata, status) "+
			"VALUES ($1, $2, $3, $4, $5)", parentID, bankID, TaskType, pyval.Dumps(meta, true), "pending"); err != nil {
			return err
		}
		for i, child := range packed {
			childID := ids.NewUUID().String()
			documents := []any{}
			for _, w := range child {
				documents = append(documents, w.payload())
			}
			payload := pyjson.NewOrderedMap()
			payload.Set("type", TaskType)
			payload.Set("operation_id", childID)
			payload.Set("bank_id", bankID)
			payload.Set("documents", documents)
			meta := pyjson.NewOrderedMap()
			meta.Set("parent_operation_id", parentID)
			meta.Set("sub_batch_index", int64(i+1))
			meta.Set("total_sub_batches", int64(len(packed)))
			meta.Set("document_ids", documentIDsOf(child))
			if _, err := c.Exec(ctx, "INSERT INTO "+table+" (operation_id, bank_id, operation_type, result_metadata, status, "+
				"task_payload) VALUES ($1, $2, $3, $4, $5, $6::jsonb)",
				childID, bankID, TaskType, pyval.Dumps(meta, true), "pending", pyval.Dumps(payload, true)); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		return "", err
	}
	if len(packed) > 1 {
		slog.InfoContext(ctx, fmt.Sprintf("Knowledge ingest %s: %d documents queued as %d child operations of %s",
			bankID, len(todo), len(packed), parentID))
	}
	return parentID, nil
}

func documentIDsOf(docs []work) []any {
	out := make([]any, len(docs))
	for i, w := range docs {
		out[i] = w.documentID
	}
	return out
}

func textChars(p *string) int { return utf8.RuneCountInString(deref(p)) }
