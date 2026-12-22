package transfer

import (
	"archive/zip"
	"compress/flate"
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"math/big"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/nkopylov/hindsight-go-port/internal/db/pool"
	"github.com/nkopylov/hindsight-go-port/internal/engine"
	"github.com/nkopylov/hindsight-go-port/internal/filestore"
	"github.com/nkopylov/hindsight-go-port/internal/pyfmt"
	"github.com/nkopylov/hindsight-go-port/internal/pyjson"
	"github.com/nkopylov/hindsight-go-port/internal/retain/links"
	"github.com/nkopylov/hindsight-go-port/internal/store/pg"
)

const (
	exportDocumentBatch = 100
	exportRowPage       = 100
	exportIDBatch       = 5000
)

var causalTypes = append([]string{links.CausedBy}, links.LegacyCausalTypes...)

// BankNotFoundError is an export of a bank without a row.
type BankNotFoundError struct{ BankID string }

func (e *BankNotFoundError) Error() string   { return "Bank '" + e.BankID + "' not found" }
func (e *BankNotFoundError) PyClass() string { return "BankNotFoundError" }

// exporter writes one bank's archive. Every read takes a pooled connection of its own, so an
// export holds none while its output is consumed.
type exporter struct {
	*Service
	ctx    context.Context
	bankID string
	zip    *zip.Writer
	level  int
	now    time.Time

	documents, facts int
	// units maps an exported fact's unit id to its place, for the observations.
	units map[uuid.UUID]factPlace
}

type factPlace struct {
	documentID string
	ordinal    int
}

func (s *Service) newExporter(ctx context.Context, w io.Writer, bankID string) *exporter {
	x := &exporter{Service: s, ctx: ctx, bankID: bankID, zip: zip.NewWriter(w), level: 6,
		now: s.Engine.Clock.Now(), units: map[uuid.UUID]factPlace{}}
	x.zip.RegisterCompressor(zip.Deflate, func(w io.Writer) (io.WriteCloser, error) { return flate.NewWriter(w, x.level) })
	return x
}

// compactJSON is pydantic's to_json of a list or an object.
func compactJSON(v any) ([]byte, error) {
	s, err := pyjson.Dumps(v, pyjson.Options{Separators: &[2]string{",", ":"}})
	return []byte(s), err
}

func (x *exporter) create(name string) (io.Writer, error) {
	return x.zip.CreateHeader(&zip.FileHeader{Name: name, Method: zip.Deflate, Modified: x.now})
}

func (x *exporter) write(name string, data []byte) error {
	w, err := x.create(name)
	if err != nil {
		return err
	}
	_, err = w.Write(data)
	return err
}

func (x *exporter) writeCompact(name string, v any) error {
	data, err := compactJSON(v)
	if err != nil {
		return err
	}
	return x.write(name, data)
}

func (x *exporter) query(sql string, args ...any) ([]pg.Record, error) {
	return x.queryRecords(x.ctx, sql, args...)
}

func (s *Service) queryRecords(ctx context.Context, sql string, args ...any) ([]pg.Record, error) {
	var out []pg.Record
	err := s.with(ctx, func(c *pool.Conn) error {
		rows, err := c.Query(ctx, sql, args...)
		if err != nil {
			return err
		}
		out, err = pg.CollectRecords(rows)
		return err
	})
	return out, err
}

func (x *exporter) table(name string) string { return x.Engine.Names.StoreTable(x.ctx, name) }

// ExportDocuments writes the archive of the bank's documents (nil ids: all of them) to w.
// Observations and the mental models with the page tree are exported only for a whole bank.
func (s *Service) ExportDocuments(ctx context.Context, w io.Writer, bankID string, ids []string, observations, knowledge bool) error {
	if (observations || knowledge) && ids != nil {
		return errWholeBankOnly()
	}
	x := s.newExporter(ctx, w, bankID)
	if err := x.writeDocuments(ids, observations); err != nil {
		return err
	}
	var obs []any
	var models []*pyjson.OrderedMap
	var pages []any
	var backing map[string]bool
	var err error
	if observations {
		if obs, err = x.observations(); err != nil {
			return err
		}
	}
	if knowledge {
		if models, err = x.bankRows("mental_models"); err != nil {
			return err
		}
		if pages, backing, err = x.pages(); err != nil {
			return err
		}
	}
	if len(obs) > 0 {
		if err := x.writeCompact("observations.json", obs); err != nil {
			return err
		}
	}
	if len(models) > 0 {
		if err := x.writeRows("mental_models.json", models); err != nil {
			return err
		}
	}
	if len(pages) > 0 {
		if err := x.writeCompact("knowledge_pages.json", pages); err != nil {
			return err
		}
	}
	standalone, err := standaloneModels(models, backing)
	if err != nil {
		return err
	}
	if err := x.finish(object("schema_version", SchemaVersion, "source_bank_id", bankID, "exported_at", pg.PydanticDatetime(x.now.UTC()),
		"document_count", x.documents, "fact_count", x.facts, "observation_count", len(obs), "mental_model_count", len(standalone),
		"knowledge_page_count", len(pages), "archive_type", "documents", "directive_count", 0, "webhook_count", 0,
		"includes_history", false, "scope", nil, "attachment_count", 0, "operation_count", 0, "invalidated_memory_count", 0,
		"bank_rows_json_encoding", nil)); err != nil {
		return err
	}
	slog.InfoContext(ctx, fmt.Sprintf("[transfer] Exported %d document(s), %d fact(s), %d observation(s) from bank %s",
		x.documents, x.facts, len(obs), bankID))
	return nil
}

func errWholeBankOnly() error {
	return &engine.ErrValue{Msg: "include_observations and include_knowledge_base are only supported when exporting the whole bank (omit document_id)"}
}

func (x *exporter) finish(manifest *pyjson.OrderedMap) error {
	s, err := pyjson.Dumps(manifest, pyjson.Options{Indent: pyjson.Spaces(2)})
	if err != nil {
		return err
	}
	if err := x.write("manifest.json", []byte(s)); err != nil {
		return err
	}
	return x.zip.Close()
}

// ExportBank writes the archive of the slices of a bank named by scope to w; a bank without a
// row is a BankNotFoundError before the first byte.
func (s *Service) ExportBank(ctx context.Context, w io.Writer, bankID string, scope Scope) error {
	if err := scope.check(); err != nil {
		return err
	}
	exists, err := s.bankExists(ctx, bankID)
	if err != nil {
		return err
	}
	if !exists {
		return &BankNotFoundError{BankID: bankID}
	}
	x := s.newExporter(ctx, w, bankID)
	var obs, pages []any
	var backing map[string]bool
	var models, directives, webhooks []*pyjson.OrderedMap
	var attachments, operations, invalidated int
	if scope.Data {
		if err := x.writeDocuments(nil, true); err != nil {
			return err
		}
		if obs, err = x.observations(); err != nil {
			return err
		}
		if len(obs) > 0 {
			if err := x.writeCompact("observations.json", obs); err != nil {
				return err
			}
		}
		if attachments, err = x.writeAttachments(); err != nil {
			return err
		}
		for _, sec := range []struct {
			table string
			rows  pageSeq
			n     *int
		}{
			{"async_operations", x.tablePages("async_operations", "operation_id"), &operations},
			{"graph_maintenance_queue", x.tablePages("graph_maintenance_queue", "unit_id"), nil},
			{"entity_maintenance_queue", x.entityQueuePages(), nil},
			{"invalidated_memory_units", x.invalidatedPages(), &invalidated},
			{"sessions", x.tablePages("sessions", "session_id"), nil},
			{"session_turns", x.seqPages("session_turns"), nil},
			{"session_moments", x.seqPages("session_moments"), nil},
		} {
			n, err := x.writePages("data/"+sec.table+".json", sec.rows)
			if err != nil {
				return err
			}
			if sec.n != nil {
				*sec.n = n
			}
		}
		if models, err = x.bankRows("mental_models"); err != nil {
			return err
		}
		if pages, backing, err = x.pages(); err != nil {
			return err
		}
		if _, err := x.writePages("mental_model_history.json", dropping(x.tablePages("mental_model_history", "id"), "id")); err != nil {
			return err
		}
		if err := x.writeRows("mental_models.json", models); err != nil {
			return err
		}
	}
	if scope.BankConfig {
		banks, err := x.bankRows("banks")
		if err != nil {
			return err
		}
		if directives, err = x.bankRows("directives"); err != nil {
			return err
		}
		if webhooks, err = x.bankRows("webhooks"); err != nil {
			return err
		}
		for _, t := range []struct {
			name string
			rows []*pyjson.OrderedMap
		}{{"banks", banks}, {"directives", directives}, {"webhooks", webhooks}} {
			if err := x.writeRows(t.name+".json", t.rows); err != nil {
				return err
			}
		}
	}
	if scope.Data {
		// Written even when empty: an archive without the entry predates the page tree.
		data := []byte("[]\n")
		if len(pages) > 0 {
			if data, err = compactJSON(pages); err != nil {
				return err
			}
		}
		if err := x.write("knowledge_pages.json", data); err != nil {
			return err
		}
	}
	if scope.History {
		for _, t := range historyTables {
			if _, err := x.writePages("history/"+t+".json", x.tablePages(t, "id")); err != nil {
				return err
			}
		}
	}
	standalone, err := standaloneModels(models, backing)
	if err != nil {
		return err
	}
	if err := x.finish(object("schema_version", SchemaVersion, "source_bank_id", bankID, "exported_at", pg.PydanticDatetime(x.now.UTC()),
		"document_count", x.documents, "fact_count", x.facts, "observation_count", len(obs), "mental_model_count", len(standalone),
		"knowledge_page_count", len(pages), "archive_type", "bank", "directive_count", len(directives), "webhook_count", len(webhooks),
		"includes_history", scope.History,
		"scope", object("data", scope.Data, "bank_config", scope.BankConfig, "history", scope.History),
		"attachment_count", attachments, "operation_count", operations, "invalidated_memory_count", invalidated,
		"bank_rows_json_encoding", "serialized")); err != nil {
		return err
	}
	slog.InfoContext(ctx, fmt.Sprintf("[transfer] Exported bank %s (data=%s, bank_config=%s, history=%s): %d document(s), "+
		"%d observation(s), %d attachment(s), %d operation(s), %d mental model(s), %d page(s), %d directive(s), %d webhook(s)",
		bankID, pyStr(scope.Data), pyStr(scope.BankConfig), pyStr(scope.History), x.documents, len(obs), attachments, operations,
		len(standalone), len(pages), len(directives), len(webhooks)))
	return nil
}

func (s *Service) bankExists(ctx context.Context, bankID string) (bool, error) {
	recs, err := s.queryRecords(ctx, pg.BankExistsSQL(s.Engine.Names.StoreTable(ctx, "banks")), bankID)
	return len(recs) > 0, err
}

func (x *exporter) writeDocuments(ids []string, lifecycle bool) error {
	args := []any{x.bankID}
	filter := ""
	if len(ids) > 0 {
		filter = "AND id = ANY($2)"
		args = append(args, ids)
	}
	recs, err := x.query("SELECT id FROM "+x.table("documents")+" WHERE bank_id = $1 "+filter+" ORDER BY created_at, id", args...)
	if err != nil {
		return err
	}
	all := make([]string, len(recs))
	for i, r := range recs {
		all[i] = r.Get("id").(string)
	}
	for batch := range slices.Chunk(all, exportDocumentBatch) {
		docs, err := x.loadDocuments(batch, lifecycle)
		if err != nil {
			return err
		}
		for _, d := range docs {
			if err := x.writeCompact(fmt.Sprintf("documents/%06d.json", x.documents), d); err != nil {
				return err
			}
			x.documents++
		}
	}
	return nil
}

func listOf(v any) []any {
	l, _ := v.([]any)
	if l == nil {
		return []any{}
	}
	return l
}

func (x *exporter) loadDocuments(ids []string, lifecycle bool) ([]*pyjson.OrderedMap, error) {
	docs, err := x.query("SELECT id, original_text, retain_params, tags, created_at FROM "+x.table("documents")+
		" WHERE bank_id = $1 AND id = ANY($2) ORDER BY created_at, id", x.bankID, ids)
	if err != nil {
		return nil, err
	}
	chunkRows, err := x.query("SELECT document_id, chunk_index, chunk_text FROM "+x.table("chunks")+
		" WHERE bank_id = $1 AND document_id = ANY($2) ORDER BY document_id, chunk_index", x.bankID, ids)
	if err != nil {
		return nil, err
	}
	chunks := map[string][]any{}
	for _, r := range chunkRows {
		id := r.Get("document_id").(string)
		chunks[id] = append(chunks[id], object("chunk_index", r.Get("chunk_index"), "chunk_text", r.Get("chunk_text")))
	}
	facts, err := x.loadFacts(ids, lifecycle)
	if err != nil {
		return nil, err
	}
	out := make([]*pyjson.OrderedMap, len(docs))
	for i, r := range docs {
		id := r.Get("id").(string)
		x.facts += len(facts[id])
		out[i] = object("id", id, "original_text", r.Get("original_text"), "retain_params", pg.ParseJSON(r.Get("retain_params")),
			"tags", listOf(r.Get("tags")), "created_at", dateJSON(r.Get("created_at")), "chunks", orEmptyList(chunks[id]),
			"facts", orEmptyList(facts[id]))
	}
	return out, nil
}

func orEmptyList(l []any) []any {
	if l == nil {
		return []any{}
	}
	return l
}

// loadFacts are the documents' facts in archive form, in the order that numbers them.
func (x *exporter) loadFacts(ids []string, lifecycle bool) (map[string][]any, error) {
	recs, err := x.query(`SELECT id, document_id, text, fact_type, context, event_date, occurred_start, occurred_end, mentioned_at,
               metadata, chunk_id, tags, observation_scopes, created_at, consolidated_at, consolidation_failed_at
        FROM `+x.table("memory_units")+`
        WHERE bank_id = $1 AND document_id = ANY($2) AND fact_type = ANY($3)
        ORDER BY document_id, created_at, id`, x.bankID, ids, []string{"world", "experience"})
	if err != nil {
		return nil, err
	}
	out := map[string][]any{}
	units := make([]string, len(recs))
	facts := make(map[uuid.UUID]*pyjson.OrderedMap, len(recs))
	for i, r := range recs {
		id, doc := r.Get("id").(uuid.UUID), r.Get("document_id").(string)
		f := object("text", r.Get("text"), "source_id", id.String(), "fact_type", r.Get("fact_type"), "context", r.Get("context"),
			"event_date", finiteJSON(r.Get("event_date")), "occurred_start", finiteJSON(r.Get("occurred_start")),
			"occurred_end", finiteJSON(r.Get("occurred_end")), "mentioned_at", finiteJSON(r.Get("mentioned_at")),
			"metadata", stringMetadata(pg.ParseJSON(r.Get("metadata"))), "tags", listOf(r.Get("tags")),
			"observation_scopes", pg.ParseJSON(r.Get("observation_scopes")), "chunk_index", lastSegment(r.Get("chunk_id")),
			"entities", []any{}, "causal_relations", []any{}, "created_at", nil, "consolidated_at", nil, "consolidation_failed_at", nil)
		if lifecycle {
			for _, k := range []string{"created_at", "consolidated_at", "consolidation_failed_at"} {
				f.Set(k, dateJSON(r.Get(k)))
			}
		}
		x.units[id] = factPlace{documentID: doc, ordinal: len(out[doc])}
		out[doc] = append(out[doc], f)
		units[i], facts[id] = id.String(), f
	}
	add := func(id uuid.UUID, key string, v any) {
		l, _ := facts[id].Get(key)
		facts[id].Set(key, append(l.([]any), v))
	}
	for batch := range slices.Chunk(units, exportIDBatch) {
		names, err := x.query("SELECT ue.unit_id, e.canonical_name FROM "+x.table("unit_entities")+" ue JOIN "+x.table("entities")+
			" e ON e.id = ue.entity_id WHERE ue.unit_id = ANY($1::text[]::uuid[]) ORDER BY e.canonical_name", batch)
		if err != nil {
			return nil, err
		}
		for _, r := range names {
			add(r.Get("unit_id").(uuid.UUID), "entities", r.Get("canonical_name"))
		}
		edges, err := x.query("SELECT from_unit_id, to_unit_id, link_type FROM "+x.table("memory_links")+
			" WHERE link_type = ANY($1) AND from_unit_id = ANY($2::text[]::uuid[])", causalTypes, batch)
		if err != nil {
			return nil, err
		}
		for _, r := range edges {
			from, to := r.Get("from_unit_id").(uuid.UUID), r.Get("to_unit_id").(uuid.UUID)
			target, ok := x.units[to]
			if !ok || target.documentID != x.units[from].documentID {
				continue
			}
			add(from, "causal_relations", object("relation_type", r.Get("link_type"), "target_fact_index", target.ordinal))
		}
	}
	return out, nil
}

// stringMetadata is as_string_metadata: null values dropped, the rest as str().
func stringMetadata(v any) *pyjson.OrderedMap {
	out := pyjson.NewOrderedMap()
	if m, ok := v.(*pyjson.OrderedMap); ok {
		for k, e := range m.All() {
			if e != nil {
				out.Set(k, pyStr(e))
			}
		}
	}
	return out
}

// lastSegment is the number after a chunk id's last underscore, or nil.
func lastSegment(chunkID any) any {
	s, _ := chunkID.(string)
	i := strings.LastIndexByte(s, '_')
	if i < 0 {
		return nil
	}
	n, err := strconv.ParseInt(s[i+1:], 10, 64)
	if err != nil {
		return nil
	}
	return n
}

// chunkIndexOf is parse_chunk_id(...).chunk_index: nil unless the bank, document and index
// segments are all there.
func chunkIndexOf(chunkID any) any {
	s, _ := chunkID.(string)
	head, idx := cutLast(s)
	bank, doc := cutLast(head)
	if bank == "" || doc == "" || idx == "" {
		return nil
	}
	return lastSegment(s)
}

func cutLast(s string) (before, after string) {
	i := strings.LastIndexByte(s, '_')
	if i < 0 {
		return "", s
	}
	return s[:i], s[i+1:]
}

// observations are the bank's observations whose sources were all exported.
func (x *exporter) observations() ([]any, error) {
	recs, err := x.query(`SELECT id, text, tags, created_at, event_date, occurred_start, occurred_end, mentioned_at,
               observation_scopes, proof_count, source_memory_ids
        FROM `+x.table("memory_units")+`
        WHERE bank_id = $1 AND fact_type = 'observation'
        ORDER BY created_at, id`, x.bankID)
	if err != nil {
		return nil, err
	}
	var out []any
	skipped := 0
	for _, r := range recs {
		ids := listOf(r.Get("source_memory_ids"))
		sources := make([]any, 0, len(ids))
		for _, id := range ids {
			u, _ := id.(uuid.UUID)
			if p, ok := x.units[u]; ok {
				sources = append(sources, object("document_id", p.documentID, "fact_index", p.ordinal))
			}
		}
		if len(ids) == 0 || len(sources) < len(ids) {
			skipped++
			continue
		}
		proof := r.Get("proof_count")
		if n, _ := proof.(int64); n == 0 {
			proof = len(ids)
		}
		out = append(out, object("source_id", r.Get("id").(uuid.UUID).String(), "text", r.Get("text"),
			"created_at", dateJSON(r.Get("created_at")), "tags", listOf(r.Get("tags")), "event_date", finiteJSON(r.Get("event_date")),
			"occurred_start", finiteJSON(r.Get("occurred_start")), "occurred_end", finiteJSON(r.Get("occurred_end")),
			"mentioned_at", finiteJSON(r.Get("mentioned_at")), "observation_scopes", pg.ParseJSON(r.Get("observation_scopes")),
			"proof_count", proof, "sources", sources))
	}
	if skipped > 0 {
		slog.InfoContext(x.ctx, fmt.Sprintf("[transfer] Skipped %d observation(s) with sources outside the exported documents", skipped))
	}
	return out, nil
}

// writeAttachments writes the bytes of the bank's attachments and the entry naming them; one
// whose bytes are gone is left out.
func (x *exporter) writeAttachments() (int, error) {
	recs, err := x.query(`SELECT bank_id, document_id, attachment_hash, short_id, media_type, byte_size, storage_key, kind, filename, created_at
        FROM `+x.table("attachments")+` WHERE bank_id = $1 ORDER BY document_id, attachment_hash`, x.bankID)
	if err != nil {
		return 0, err
	}
	var exported []any
	for i, r := range recs {
		key := r.Get("storage_key").(string)
		entry := fmt.Sprintf("blobs/%06d.bin", i)
		w := &lazyEntry{x: x, name: entry}
		err := x.Engine.Files.CopyTo(x.ctx, key, w)
		var missing *filestore.NotFoundError
		if errors.As(err, &missing) && w.w == nil {
			slog.WarnContext(x.ctx, fmt.Sprintf("[transfer] Attachment %s of bank %s has no bytes at %s; not carried", r.Get("short_id"), x.bankID, key))
			continue
		}
		if err == nil {
			_, err = w.Write(nil)
		}
		if err != nil {
			return 0, err
		}
		exported = append(exported, object("bank_id", r.Get("bank_id"), "document_id", r.Get("document_id"),
			"attachment_hash", r.Get("attachment_hash"), "short_id", r.Get("short_id"), "media_type", r.Get("media_type"),
			"byte_size", r.Get("byte_size"), "kind", r.Get("kind"), "filename", r.Get("filename"),
			"created_at", dateJSON(r.Get("created_at")), "entry", entry))
	}
	if len(exported) == 0 {
		return 0, nil
	}
	return len(exported), x.writeCompact("attachments.json", exported)
}

// lazyEntry is an uncompressed archive entry that starts at its first write, so a file that
// turns out to be missing leaves none.
type lazyEntry struct {
	x    *exporter
	name string
	w    io.Writer
}

func (l *lazyEntry) Write(p []byte) (int, error) {
	if l.w == nil {
		l.x.level = flate.NoCompression
		w, err := l.x.create(l.name)
		l.x.level = 6
		if err != nil {
			return 0, err
		}
		l.w = w
	}
	return l.w.Write(p)
}

// rowValue is a column value as json.dumps(row, default=_row_json_default) writes it.
func rowValue(v any) any {
	switch t := v.(type) {
	case time.Time:
		return pyfmt.Isoformat(t)
	case pgtype.InfinityModifier:
		if t == pgtype.NegativeInfinity {
			return "0001-01-01T00:00:00"
		}
		return "9999-12-31T23:59:59.999999"
	case uuid.UUID:
		return t.String()
	case []any:
		out := make([]any, len(t))
		for i, e := range t {
			out[i] = rowValue(e)
		}
		return out
	case nil, bool, string, int64, float64, *big.Int:
		return v
	}
	return fmt.Sprint(v)
}

func rowOf(r pg.Record) *pyjson.OrderedMap {
	m := pyjson.NewOrderedMap()
	values := r.Values()
	for i, k := range r.Names() {
		if k != "embedding" && k != "search_vector" {
			m.Set(k, rowValue(values[i]))
		}
	}
	return m
}

func rowsOf(recs []pg.Record) []*pyjson.OrderedMap {
	out := make([]*pyjson.OrderedMap, len(recs))
	for i, r := range recs {
		out[i] = rowOf(r)
	}
	return out
}

func rowsJSON(rows []*pyjson.OrderedMap) (string, error) {
	l := make([]any, len(rows))
	for i, r := range rows {
		l[i] = r
	}
	return pyjson.Dumps(l, pyjson.Options{EnsureASCII: true})
}

func (x *exporter) writeRows(name string, rows []*pyjson.OrderedMap) error {
	s, err := rowsJSON(rows)
	if err != nil {
		return err
	}
	return x.write(name, []byte(s))
}

func (x *exporter) bankRows(table string) ([]*pyjson.OrderedMap, error) {
	key := "id"
	if table == "banks" {
		key = "bank_id"
	}
	recs, err := x.query("SELECT * FROM "+x.table(table)+" WHERE bank_id = $1 ORDER BY "+key, x.bankID)
	if err != nil {
		return nil, err
	}
	return rowsOf(recs), nil
}

func (x *exporter) pages() (nodes []any, backing map[string]bool, err error) {
	t := x.table("knowledge_pages")
	recs, err := x.query(`WITH RECURSIVE tree AS (
            SELECT kp.*, 0 AS depth FROM `+t+` kp WHERE kp.bank_id = $1 AND kp.parent_id IS NULL
            UNION ALL
            SELECT kp.*, t.depth + 1 FROM `+t+` kp JOIN tree t ON kp.parent_id = t.id AND kp.bank_id = $1
        )
        SELECT id, parent_id, kind, name, mental_model_id, sort_order, managed, created_at, updated_at
        FROM tree ORDER BY depth, sort_order, id`, x.bankID)
	if err != nil {
		return nil, nil, err
	}
	backing = map[string]bool{}
	for _, r := range recs {
		if id, _ := r.Get("mental_model_id").(string); id != "" {
			backing[id] = true
		}
		nodes = append(nodes, object("id", r.Get("id"), "parent_id", r.Get("parent_id"), "kind", r.Get("kind"), "name", r.Get("name"),
			"mental_model_id", r.Get("mental_model_id"), "sort_order", r.Get("sort_order"), "managed", r.Get("managed"),
			"created_at", dateJSON(r.Get("created_at")), "updated_at", dateJSON(r.Get("updated_at"))))
	}
	return nodes, backing, nil
}

// pageSeq calls yield with a table's rows a page at a time until yield fails.
type pageSeq func(yield func([]*pyjson.OrderedMap) error) error

// writePages writes a JSON array a page of rows at a time and returns how many rows it holds.
func (x *exporter) writePages(name string, pages pageSeq) (int, error) {
	w, err := x.create(name)
	if err != nil {
		return 0, err
	}
	if _, err := io.WriteString(w, "["); err != nil {
		return 0, err
	}
	n := 0
	if err := pages(func(rows []*pyjson.OrderedMap) error {
		if len(rows) == 0 {
			return nil
		}
		s, err := rowsJSON(rows)
		if err != nil {
			return err
		}
		s = s[1 : len(s)-1]
		if n > 0 {
			s = ", " + s
		}
		n += len(rows)
		_, err = io.WriteString(w, s)
		return err
	}); err != nil {
		return 0, err
	}
	_, err = io.WriteString(w, "]")
	return n, err
}

// keysetPages reads sel, a query up to its WHERE clause on the bank, in key order; key must be
// unique across its rows.
func (x *exporter) keysetPages(sel, key string, yield func([]pg.Record) error) error {
	column := key[strings.LastIndexByte(key, '.')+1:]
	var after any
	for {
		args := []any{x.bankID, exportRowPage}
		bound := ""
		if after != nil {
			args = append(args, after)
			bound = " AND " + key + " > $3"
		}
		recs, err := x.query(sel+bound+" ORDER BY "+key+" LIMIT $2", args...)
		if err != nil {
			return err
		}
		if len(recs) > 0 {
			if err := yield(recs); err != nil {
				return err
			}
			after = recs[len(recs)-1].Get(column)
		}
		if len(recs) < exportRowPage {
			return nil
		}
	}
}

func (x *exporter) tablePages(table, key string) pageSeq {
	return func(yield func([]*pyjson.OrderedMap) error) error {
		return x.keysetPages("SELECT * FROM "+x.table(table)+" WHERE bank_id = $1", key, func(recs []pg.Record) error {
			return yield(rowsOf(recs))
		})
	}
}

// dropping leaves column out of the rows.
func dropping(pages pageSeq, column string) pageSeq {
	return func(yield func([]*pyjson.OrderedMap) error) error {
		return pages(func(rows []*pyjson.OrderedMap) error {
			for i, r := range rows {
				rows[i] = without(r, column)
			}
			return yield(rows)
		})
	}
}

func without(row *pyjson.OrderedMap, columns ...string) *pyjson.OrderedMap {
	out := pyjson.NewOrderedMap()
	for k, v := range row.All() {
		if !slices.Contains(columns, k) {
			out.Set(k, v)
		}
	}
	return out
}

func (x *exporter) seqPages(table string) pageSeq {
	return func(yield func([]*pyjson.OrderedMap) error) error {
		args := []any{x.bankID, exportRowPage}
		bound := ""
		for {
			recs, err := x.query("SELECT * FROM "+x.table(table)+" WHERE bank_id = $1"+bound+" ORDER BY session_id, seq LIMIT $2", args...)
			if err != nil {
				return err
			}
			if len(recs) > 0 {
				if err := yield(rowsOf(recs)); err != nil {
					return err
				}
			}
			if len(recs) < exportRowPage {
				return nil
			}
			last := recs[len(recs)-1]
			args = []any{x.bankID, exportRowPage, last.Get("session_id"), last.Get("seq")}
			bound = " AND (session_id, seq) > ($3, $4)"
		}
	}
}

// entityQueuePages names each queued entity, since its id does not survive a transfer; a row
// whose entity is gone is left out.
func (x *exporter) entityQueuePages() pageSeq {
	return func(yield func([]*pyjson.OrderedMap) error) error {
		return x.keysetPages("SELECT q.bank_id, q.entity_id, q.enqueued_at, e.canonical_name FROM "+x.table("entity_maintenance_queue")+
			" q LEFT JOIN "+x.table("entities")+" e ON e.id = q.entity_id WHERE q.bank_id = $1", "q.entity_id", func(recs []pg.Record) error {
			var rows []*pyjson.OrderedMap
			for _, r := range recs {
				if n, _ := r.Get("canonical_name").(string); n != "" {
					rows = append(rows, without(rowOf(r), "entity_id"))
				}
			}
			return yield(rows)
		})
	}
}

// invalidatedPages is the curation archive with entity names for ids and the chunk's index for
// its id, which holds the bank's.
func (x *exporter) invalidatedPages() pageSeq {
	return func(yield func([]*pyjson.OrderedMap) error) error {
		return x.keysetPages("SELECT * FROM "+x.table("invalidated_memory_units")+" WHERE bank_id = $1", "id", func(recs []pg.Record) error {
			var ids []string
			for _, r := range recs {
				for _, e := range listOf(r.Get("entity_ids")) {
					ids = append(ids, e.(uuid.UUID).String())
				}
			}
			names := map[uuid.UUID]string{}
			if len(ids) > 0 {
				found, err := x.query("SELECT id, canonical_name FROM "+x.table("entities")+" WHERE id = ANY($1::text[]::uuid[])", ids)
				if err != nil {
					return err
				}
				for _, r := range found {
					names[r.Get("id").(uuid.UUID)] = r.Get("canonical_name").(string)
				}
			}
			rows := make([]*pyjson.OrderedMap, len(recs))
			for i, r := range recs {
				rows[i] = without(rowOf(r), "id", "entity_ids", "chunk_id")
				rows[i].Set("chunk_index", chunkIndexOf(r.Get("chunk_id")))
				var known []string
				for _, e := range listOf(r.Get("entity_ids")) {
					if n := names[e.(uuid.UUID)]; n != "" {
						known = append(known, n)
					}
				}
				slices.Sort(known)
				l := make([]any, len(known))
				for j, n := range known {
					l[j] = n
				}
				rows[i].Set("entity_names", l)
			}
			return yield(rows)
		})
	}
}
