package transfer

import (
	"context"
	"fmt"
	"io"
	"log/slog"
	"slices"
	"strings"

	"github.com/nkopylov/hindsight-go-port/internal/banks"
	"github.com/nkopylov/hindsight-go-port/internal/db/pool"
	"github.com/nkopylov/hindsight-go-port/internal/db/schema"
	"github.com/nkopylov/hindsight-go-port/internal/db/tx"
	"github.com/nkopylov/hindsight-go-port/internal/ids"
	"github.com/nkopylov/hindsight-go-port/internal/pyjson"
	"github.com/nkopylov/hindsight-go-port/internal/pyval"
	"github.com/nkopylov/hindsight-go-port/internal/retain/chunking"
	"github.com/nkopylov/hindsight-go-port/internal/sessions"
	"github.com/nkopylov/hindsight-go-port/internal/store/pg"
)

const (
	restoreRowBatch  = 500
	restoreByteBatch = 16 << 20
)

// BankRestoreRefusedError is a restore that would refuse its target on every run.
type BankRestoreRefusedError struct{ Msg string }

func (e *BankRestoreRefusedError) Error() string   { return e.Msg }
func (e *BankRestoreRefusedError) PyClass() string { return "BankRestoreRefusedError" }

// BankResult is what restoring a bank wrote.
type BankResult struct {
	units                                       map[string][]string
	BankID                                      string
	Documents, Facts, Observations, Attachments int
	Operations, QueueRows, Invalidated          int
	MentalModels, MentalModelHistory, Pages     int
	Directives, Webhooks, HistoryRows           int
}

func (r *BankResult) metadata() *pyjson.OrderedMap {
	return object("target_bank_id", r.BankID, "documents_imported", r.Documents, "facts_imported", r.Facts,
		"observations_imported", r.Observations, "attachments_imported", r.Attachments, "operations_imported", r.Operations,
		"maintenance_queue_rows_imported", r.QueueRows, "invalidated_memories_imported", r.Invalidated,
		"mental_models_imported", r.MentalModels, "mental_model_history_imported", r.MentalModelHistory,
		"knowledge_pages_imported", r.Pages, "directives_imported", r.Directives, "webhooks_imported", r.Webhooks,
		"history_rows_imported", r.HistoryRows)
}

func seqOf(rows []*pyjson.OrderedMap) rowSeq {
	return func(yield func(*pyjson.OrderedMap, error) bool) {
		for _, r := range rows {
			if !yield(r, nil) {
				return
			}
		}
	}
}

// mapRows passes each row through fn, which drops it by returning nil.
func mapRows(rows rowSeq, fn func(*pyjson.OrderedMap) *pyjson.OrderedMap) rowSeq {
	return func(yield func(*pyjson.OrderedMap, error) bool) {
		for r, err := range rows {
			if err == nil {
				if r = fn(r); r == nil {
					continue
				}
			}
			if !yield(r, err) || err != nil {
				return
			}
		}
	}
}

// restoreBank writes the archive as the new bank bankID. scope narrows what the archive holds.
func (s *Service) restoreBank(ctx context.Context, a *archive, m *manifest, bankID string, scope Scope, created bankCreated) (*BankResult, error) {
	sections := map[string][]*pyjson.OrderedMap{}
	for _, t := range []string{"banks", "mental_models", "directives", "webhooks"} {
		rows, err := a.rowList(t + ".json")
		if err != nil {
			return nil, err
		}
		for _, r := range rows {
			r.Set("bank_id", bankID)
		}
		sections[t] = rows
	}
	pages, err := decodeList(a, "knowledge_pages.json", decodePage)
	if err != nil {
		return nil, err
	}
	attachments, err := decodeList(a, "attachments.json", decodeAttachment)
	if err != nil {
		return nil, err
	}
	for _, at := range attachments {
		if a.entries[at.Entry] == nil {
			return nil, invalidArchive("attachment %s names entry %s, which the archive does not contain", at.ShortID, pyval.Repr(at.Entry))
		}
	}
	carried := m.scope()
	if err := carried.check(); err != nil {
		return nil, err
	}
	scope = Scope{Data: scope.Data && carried.Data, BankConfig: scope.BankConfig && carried.BankConfig, History: scope.History && carried.History}
	if err := scope.check(); err != nil {
		return nil, err
	}
	renamed := bankID != m.SourceBankID
	internalID := ids.NewUUID().String()
	for _, r := range sections["banks"] {
		r.Set("internal_id", internalID)
		// The default display name is the bank's id, so it follows the rename.
		if name, _ := r.Get("name"); renamed && name == m.SourceBankID {
			r.Set("name", bankID)
		}
	}
	if err := s.createRestoredBank(ctx, bankID, internalID, sections["banks"], scope.BankConfig, m.Decoded, created); err != nil {
		return nil, err
	}
	s.Banks.Info.Invalidate(ctx, bankID)

	res := &BankResult{BankID: bankID}
	rw := &restore{Service: s, ctx: ctx, a: a, bankID: bankID, renamed: renamed, decoded: m.Decoded, res: res}
	if scope.Data {
		if err := rw.data(sections["mental_models"], pages, attachments); err != nil {
			return nil, err
		}
	}
	if scope.BankConfig {
		for _, t := range []struct {
			name string
			n    *int
		}{{"directives", &res.Directives}, {"webhooks", &res.Webhooks}} {
			rows := seqOf(sections[t.name])
			if renamed {
				rows = withoutColumns(rows, "id")
			}
			if *t.n, err = rw.write(t.name, rows); err != nil {
				return nil, err
			}
		}
	}
	if scope.History {
		for _, t := range historyTables {
			rows := rw.pinned("history/" + t + ".json")
			if renamed {
				rows = withoutColumns(rows, "id")
			}
			n, err := rw.write(t, rows)
			if err != nil {
				return nil, err
			}
			res.HistoryRows += n
		}
	}
	slog.InfoContext(ctx, fmt.Sprintf("[transfer] Imported bank %s (data=%s, bank_config=%s, history=%s): %d doc(s), %d fact(s), "+
		"%d observation(s), %d attachment(s), %d operation(s), %d queue row(s), %d invalidated fact(s), "+
		"%d mental model(s), %d mm-history row(s), %d page(s), %d directive(s), %d webhook(s), %d history row(s)",
		bankID, pyStr(scope.Data), pyStr(scope.BankConfig), pyStr(scope.History), res.Documents, res.Facts, res.Observations,
		res.Attachments, res.Operations, res.QueueRows, res.Invalidated, res.MentalModels, res.MentalModelHistory, res.Pages,
		res.Directives, res.Webhooks, res.HistoryRows))
	return res, nil
}

// createRestoredBank writes the bank's row, the archived one or a default one, refusing a bank
// that exists or that a concurrent restore created first.
func (s *Service) createRestoredBank(ctx context.Context, bankID, internalID string, rows []*pyjson.OrderedMap, config, decoded bool, created bankCreated) error {
	return s.Engine.Pool.Transaction(ctx, func(ctx context.Context, c *tx.Conn) error {
		t := s.Engine.Names.StoreTable(ctx, "banks")
		var exists bool
		if err := c.QueryRow(ctx, "SELECT EXISTS ("+pg.BankExistsSQL(t)+")", bankID).Scan(&exists); err != nil {
			return err
		}
		if exists {
			return &BankRestoreRefusedError{Msg: "Target bank '" + bankID + "' already exists; import-bank restores into a fresh bank " +
				"(it is not a merge). Delete the bank first, or pass a different target bank id."}
		}
		if err := s.Banks.RefuseAliasAsBankID(ctx, c, bankID); err != nil {
			return err
		}
		ours := false
		if config {
			if _, err := s.restoreRows(ctx, c, "banks", seqOf(rows), decoded); err != nil {
				return err
			}
		} else {
			var err error
			if ours, err = s.Banks.CreateBankRowOnConn(ctx, c, bankID); err != nil {
				return err
			}
		}
		var current *string
		if err := c.QueryRow(ctx, "SELECT (SELECT internal_id::text FROM "+t+" WHERE bank_id = $1)", bankID).Scan(&current); err != nil {
			return err
		}
		if current == nil {
			return &BankRestoreRefusedError{Msg: "The archive's bank config carries no bank row to restore."}
		}
		if config {
			ours = *current == internalID
		}
		if !ours {
			return &BankRestoreRefusedError{Msg: "Target bank '" + bankID + "' was created by another restore while this one ran; " +
				"nothing was restored. Pass a different target bank id to restore this archive too."}
		}
		if created != nil {
			if err := created(ctx, c, *current); err != nil {
				return err
			}
		}
		if config && schema.PerBankIndexesEager(s.Engine.Config.Static.VectorIndexMinRows) {
			return schema.CreateBankVectorIndexes(ctx, c, s.Engine.Names.Schema(ctx), bankID, *current)
		}
		return nil
	})
}

// restore writes the sections of one bank archive.
type restore struct {
	*Service
	ctx     context.Context
	a       *archive
	bankID  string
	renamed bool
	decoded bool
	res     *BankResult
}

func (r *restore) write(table string, rows rowSeq) (int, error) {
	return r.restoreRows(r.ctx, nil, table, rows, r.decoded)
}

// pinned are the rows of an entry, moved to the restored bank.
func (r *restore) pinned(entry string) rowSeq {
	return mapRows(r.a.rows(entry), func(row *pyjson.OrderedMap) *pyjson.OrderedMap {
		row.Set("bank_id", r.bankID)
		return row
	})
}

func withoutColumns(rows rowSeq, columns ...string) rowSeq {
	return mapRows(rows, func(r *pyjson.OrderedMap) *pyjson.OrderedMap { return without(r, columns...) })
}

func (r *restore) data(models []*pyjson.OrderedMap, pages []*page, attachments []*attachment) error {
	ctx, res := r.ctx, r.res
	keep := map[string]bool{}
	for _, m := range models {
		if err := addReferencedIDs(keep, m); err != nil {
			return err
		}
	}
	for _, name := range []string{"mental_model_history.json", "data/graph_maintenance_queue.json", "data/invalidated_memory_units.json"} {
		for row, err := range r.a.rows(name) {
			if err == nil {
				err = addReferencedIDs(keep, row)
			}
			if err != nil {
				return err
			}
		}
	}
	docs, err := r.replayDocuments(ctx, r.a, r.bankID, "skip", nil, keep)
	if err != nil {
		return err
	}
	res.Documents, res.Facts, res.Observations = docs.Documents, docs.Facts, docs.Observations
	res.units = docs.units
	units := docs.unitIDs
	for _, m := range models {
		remapEvidence(m, units)
	}
	if err := r.attachments(attachments); err != nil {
		return err
	}
	if err := r.operational(units); err != nil {
		return err
	}
	if err := r.invalidated(units); err != nil {
		return err
	}
	if err := r.sessions(); err != nil {
		return err
	}
	if res.MentalModels, err = r.restoreMentalModels(ctx, r.bankID, models, pages, r.decoded); err != nil {
		return err
	}
	history := mapRows(r.pinned("mental_model_history.json"), func(row *pyjson.OrderedMap) *pyjson.OrderedMap {
		remapEvidence(row, units)
		return without(row, "id")
	})
	if res.MentalModelHistory, err = r.write("mental_model_history", history); err != nil {
		return err
	}
	res.Pages, err = r.restorePages(ctx, r.bankID, pages)
	return err
}

func (r *restore) attachments(list []*attachment) error {
	for _, at := range list {
		key := banks.StoragePrefix(r.Engine.Names.Schema(r.ctx), r.bankID) + "documents/" + banks.KeySegment(at.DocumentID) + "/attachments/sha256-" + at.Hash
		if err := r.storeEntry(at.Entry, key); err != nil {
			return err
		}
		if err := r.exec(r.ctx, "INSERT INTO "+r.Engine.Names.StoreTable(r.ctx, "attachments")+`
                (bank_id, document_id, attachment_hash, short_id, media_type, byte_size, storage_key, kind, filename, created_at)
            VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, COALESCE($10, now()))
            ON CONFLICT DO NOTHING`, r.bankID, at.DocumentID, at.Hash, at.ShortID, at.MediaType, at.ByteSize, key, at.Kind,
			at.Filename, at.CreatedAt); err != nil {
			return err
		}
		r.res.Attachments++
	}
	return nil
}

func (r *restore) storeEntry(entry, key string) error {
	rc, err := r.a.open(entry)
	if err != nil {
		return err
	}
	defer func() { _ = rc.Close() }()
	data, err := io.ReadAll(rc)
	if err != nil {
		return err
	}
	return r.Engine.Files.Put(r.ctx, key, data)
}

// operational restores the log of finished operations, without the tasks they ran, and the
// maintenance queues' rows whose unit or entity came back.
func (r *restore) operational(units map[string]string) error {
	drop := []string{"task_payload"}
	if r.renamed {
		drop = append(drop, "operation_id")
	}
	ops := mapRows(r.pinned("data/async_operations.json"), func(row *pyjson.OrderedMap) *pyjson.OrderedMap {
		// A live row is the source bank's work, and this server's worker would run it.
		if st, _ := row.Get("status"); st == "pending" || st == "processing" {
			return nil
		}
		return without(row, drop...)
	})
	var err error
	if r.res.Operations, err = r.write("async_operations", ops); err != nil {
		return err
	}
	graph := mapRows(r.pinned("data/graph_maintenance_queue.json"), func(row *pyjson.OrderedMap) *pyjson.OrderedMap {
		id := units[textOf(row, "unit_id")]
		if id == "" {
			return nil
		}
		row.Set("unit_id", id)
		row.Set("claimed_at", nil)
		return row
	})
	if r.res.QueueRows, err = r.write("graph_maintenance_queue", graph); err != nil {
		return err
	}
	return inBatches(r.pinned("data/entity_maintenance_queue.json"), func(batch []*pyjson.OrderedMap) error {
		names := make([]string, len(batch))
		for i, row := range batch {
			names[i] = textOf(row, "canonical_name")
		}
		found, err := r.entityIDs(names)
		if err != nil {
			return err
		}
		var rows []*pyjson.OrderedMap
		for i, row := range batch {
			if id := found[names[i]]; id != "" {
				at, _ := row.Get("enqueued_at")
				rows = append(rows, object("bank_id", r.bankID, "entity_id", id, "enqueued_at", at))
			}
		}
		n, err := r.write("entity_maintenance_queue", seqOf(rows))
		r.res.QueueRows += n
		return err
	})
}

func inBatches(rows rowSeq, fn func([]*pyjson.OrderedMap) error) error {
	var batch []*pyjson.OrderedMap
	for row, err := range rows {
		if err != nil {
			return err
		}
		if batch = append(batch, row); len(batch) >= restoreRowBatch {
			if err := fn(batch); err != nil {
				return err
			}
			batch = nil
		}
	}
	if len(batch) == 0 {
		return nil
	}
	return fn(batch)
}

func (r *restore) entityIDs(names []string) (map[string]string, error) {
	recs, err := r.queryRecords(r.ctx, "SELECT id::text AS id, canonical_name FROM "+r.Engine.Names.StoreTable(r.ctx, "entities")+
		" WHERE bank_id = $1 AND canonical_name = ANY($2)", r.bankID, names)
	if err != nil {
		return nil, err
	}
	out := map[string]string{}
	for _, rec := range recs {
		out[rec.Get("canonical_name").(string)] = rec.Get("id").(string)
	}
	return out, nil
}

// invalidated restores the curation archive under fresh ids, its references pointed at the
// restored bank.
func (r *restore) invalidated(units map[string]string) error {
	return inBatches(r.pinned("data/invalidated_memory_units.json"), func(batch []*pyjson.OrderedMap) error {
		var all []string
		names := make([][]any, len(batch))
		for i, row := range batch {
			v, _ := row.Get("entity_names")
			names[i], _ = v.([]any)
			for _, n := range names[i] {
				all = append(all, pyStr(n))
			}
		}
		found, err := r.entityIDs(all)
		if err != nil {
			return err
		}
		rows := make([]*pyjson.OrderedMap, len(batch))
		for i, row := range batch {
			var chunkID any
			doc, _ := row.Get("document_id")
			index, _ := row.Get("chunk_index")
			if n, ok := index.(int64); ok && doc != nil {
				chunkID = chunking.BuildChunkID(r.bankID, pyStr(doc), int(n))
			}
			entities := []any{}
			for _, n := range names[i] {
				if id := found[pyStr(n)]; id != "" {
					entities = append(entities, id)
				}
			}
			causal, _ := row.Get("causal_links")
			out := without(row, "chunk_index", "entity_names")
			out.Set("chunk_id", chunkID)
			out.Set("entity_ids", entities)
			out.Set("causal_links", remapCausalLinks(causal, units))
			out.Set("id", ids.NewUUID().String())
			rows[i] = out
		}
		n, err := r.write("invalidated_memory_units", seqOf(rows))
		r.res.Invalidated += n
		return err
	})
}

// sessions restores the sessions with nothing in flight, their turns and moments; the turns'
// search vectors are this server's own.
func (r *restore) sessions() error {
	rows := mapRows(r.pinned("data/sessions.json"), func(row *pyjson.OrderedMap) *pyjson.OrderedMap {
		if id, _ := row.Get("document_id"); id != nil {
			if _, ok := id.(string); !ok {
				row.Set("document_id", nil)
			}
		}
		for _, k := range []string{"save_plan", "checking_since", "pending_since"} {
			row.Set(k, nil)
		}
		return row
	})
	if _, err := r.write("sessions", rows); err != nil {
		return err
	}
	if _, err := r.write("session_turns", r.pinned("data/session_turns.json")); err != nil {
		return err
	}
	if err := r.indexTurns(); err != nil {
		return err
	}
	_, err := r.write("session_moments", r.pinned("data/session_moments.json"))
	return err
}

func (r *restore) indexTurns() error {
	if r.Engine.Config.Static.TextSearchExtension != "native" {
		return nil
	}
	t := r.Engine.Names.StoreTable(r.ctx, "session_turns")
	for {
		recs, err := r.queryRecords(r.ctx, "SELECT session_id, seq, text FROM "+t+
			" WHERE bank_id = $1 AND text IS NOT NULL AND search_vector IS NULL LIMIT $2", r.bankID, restoreRowBatch)
		if err != nil || len(recs) == 0 {
			return err
		}
		sessionIDs, seqs, texts := make([]string, len(recs)), make([]int64, len(recs)), make([]string, len(recs))
		for i, rec := range recs {
			sessionIDs[i], seqs[i] = rec.Get("session_id").(string), rec.Get("seq").(int64)
			texts[i] = sessions.IndexedText(rec.Get("text").(string))
		}
		if err := r.exec(r.ctx, "UPDATE "+t+` t SET search_vector = to_tsvector('simple', s.text)
            FROM unnest($2::text[], $3::bigint[], $4::text[]) AS s(session_id, seq, text)
            WHERE t.bank_id = $1 AND t.session_id = s.session_id AND t.seq = s.seq`, r.bankID, sessionIDs, seqs, texts); err != nil {
			return err
		}
	}
}

func (s *Service) modelSearchVector() string {
	st := &s.Engine.Config.Static
	return pg.SearchVectorExpr(st.TextSearchExtension, st.TextSearchExtensionNativeLanguage, false, "name", "content")
}

// parentsFirst orders nodes before their children; nodes of a cycle come last, for the foreign
// key to refuse.
func parentsFirst(pages []*page) []*page {
	known := map[string]bool{}
	for _, p := range pages {
		known[p.ID] = true
	}
	placed := map[string]bool{}
	out := make([]*page, 0, len(pages))
	for rest := pages; len(rest) > 0; {
		var ready, later []*page
		for _, p := range rest {
			if p.ParentID == nil || !known[*p.ParentID] || placed[*p.ParentID] {
				ready = append(ready, p)
			} else {
				later = append(later, p)
			}
		}
		if len(ready) == 0 {
			return append(out, later...)
		}
		for _, p := range ready {
			placed[p.ID] = true
		}
		out = append(out, ready...)
		rest = later
	}
	return out
}

// restorePages writes the page tree. Page ids are unique across banks, so one that another bank
// has is replaced.
func (s *Service) restorePages(ctx context.Context, bankID string, pages []*page) (int, error) {
	if len(pages) == 0 {
		return 0, nil
	}
	t := s.Engine.Names.StoreTable(ctx, "knowledge_pages")
	newID := make(map[string]string, len(pages))
	all := make([]string, len(pages))
	for i, p := range pages {
		all[i], newID[p.ID] = p.ID, p.ID
	}
	taken, err := s.queryRecords(ctx, "SELECT id FROM "+t+" WHERE id = ANY($1) AND bank_id <> $2", all, bankID)
	if err != nil {
		return 0, err
	}
	for _, r := range taken {
		newID[r.Get("id").(string)] = ids.NewUUID().String()
	}
	err = s.with(ctx, func(c *pool.Conn) error {
		for _, p := range parentsFirst(pages) {
			var parent *string
			if id, ok := newID[deref(p.ParentID)]; ok && deref(p.ParentID) != "" {
				parent = &id
			}
			if _, err := c.Exec(ctx, "INSERT INTO "+t+`
                    (id, bank_id, parent_id, kind, name, mental_model_id, sort_order, managed, created_at, updated_at)
                VALUES ($1, $2, $3, $4, $5, $6, $7, $8, COALESCE($9, now()), COALESCE($10, now()))
                ON CONFLICT DO NOTHING`, newID[p.ID], bankID, parent, p.Kind, p.Name, p.MentalModelID, p.SortOrder, p.Managed,
				p.CreatedAt, p.UpdatedAt); err != nil {
				return err
			}
		}
		return nil
	})
	return len(pages), err
}

// column is a table column as restoreRows writes it.
type column struct {
	pgType string
	json   bool
}

func (s *Service) columns(ctx context.Context, c *tx.Conn, table string) (map[string]column, error) {
	rows, err := c.Query(ctx, `SELECT column_name, quote_ident(udt_schema) || '.' || quote_ident(udt_name), data_type IN ('json', 'jsonb')
        FROM information_schema.columns WHERE table_schema = $1 AND table_name = $2`, s.Engine.Names.Schema(ctx), table)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]column{}
	for rows.Next() {
		var name string
		var col column
		if err := rows.Scan(&name, &col.pgType, &col.json); err != nil {
			return nil, err
		}
		out[name] = col
	}
	return out, rows.Err()
}

// restoreRows inserts archived rows, leaving out keys that are no column and skipping rows that
// conflict, and returns how many it was given. Without c every statement takes a connection of
// its own. decoded tells JSON columns that hold values from those that hold JSON text.
func (s *Service) restoreRows(ctx context.Context, c *tx.Conn, table string, rows rowSeq, decoded bool) (int, error) {
	run := func(fn func(c *tx.Conn) error) error {
		if c != nil {
			return fn(c)
		}
		return s.with(ctx, func(pc *pool.Conn) error { return fn(pc.Conn) })
	}
	var types map[string]column
	var cols []string
	var batch strings.Builder
	n, pending := 0, 0
	flush := func() error {
		if pending == 0 {
			return nil
		}
		names, defs, values := make([]string, len(cols)), make([]string, len(cols)), make([]string, len(cols))
		for i, k := range cols {
			q := `"` + k + `"`
			names[i], values[i], defs[i] = q, "r."+q, q+" "+types[k].pgType
			if types[k].json {
				defs[i] = q + " text"
				values[i] += "::jsonb"
			}
		}
		sql := "INSERT INTO " + s.Engine.Names.StoreTable(ctx, table) + " (" + strings.Join(names, ", ") + ") SELECT " + strings.Join(values, ", ") +
			" FROM json_to_recordset($1::text::json) AS r(" + strings.Join(defs, ", ") + ") ON CONFLICT DO NOTHING"
		text := "[" + batch.String() + "]"
		batch.Reset()
		pending = 0
		return run(func(c *tx.Conn) error {
			_, err := c.Exec(ctx, sql, text)
			return err
		})
	}
	for row, err := range rows {
		if err != nil {
			return n, err
		}
		if types == nil {
			if err := run(func(c *tx.Conn) (err error) {
				types, err = s.columns(ctx, c, table)
				return err
			}); err != nil {
				return n, err
			}
		}
		out := pyjson.NewOrderedMap()
		for k, v := range row.All() {
			col, ok := types[k]
			if !ok {
				continue
			}
			if _, isText := v.(string); col.json && v != nil && (decoded || !isText) {
				if v, err = pyjson.Dumps(v, pyjson.Options{EnsureASCII: true}); err != nil {
					return n, err
				}
			}
			out.Set(k, v)
		}
		text, err := pyjson.Dumps(out, pyjson.Options{EnsureASCII: true})
		if err != nil {
			return n, err
		}
		if keys := out.Keys(); !slices.Equal(keys, cols) || pending >= restoreRowBatch || batch.Len()+len(text) > restoreByteBatch {
			if err := flush(); err != nil {
				return n, err
			}
			cols = keys
		}
		if pending > 0 {
			batch.WriteByte(',')
		}
		batch.WriteString(text)
		pending++
		n++
	}
	return n, flush()
}

// decodeLayers reads a JSON value stored as JSON text, up to three layers deep.
func decodeLayers(v any) any {
	for range 3 {
		s, ok := v.(string)
		if !ok {
			return v
		}
		d, err := pyjson.LoadsString(s)
		if err != nil || d == any(s) {
			return v
		}
		v = d
	}
	return v
}

// remapEvidence points the based_on evidence of a mental model row, or of the snapshot a
// history row holds, at the restored units.
func remapEvidence(row *pyjson.OrderedMap, units map[string]string) {
	response, _ := row.Get("reflect_response")
	if m, ok := decodeLayers(response).(*pyjson.OrderedMap); ok {
		remapBasedOn(m, units)
		row.Set("reflect_response", m)
	}
	content, _ := row.Get("content")
	m, ok := decodeLayers(content).(*pyjson.OrderedMap)
	if !ok {
		return
	}
	previous, _ := m.Get("previous_reflect_response")
	if p, ok := decodeLayers(previous).(*pyjson.OrderedMap); ok {
		remapBasedOn(p, units)
		m.Set("previous_reflect_response", p)
		row.Set("content", m)
	}
}

func remapBasedOn(response *pyjson.OrderedMap, units map[string]string) {
	v, _ := response.Get("based_on")
	basedOn, ok := v.(*pyjson.OrderedMap)
	if !ok {
		return
	}
	for _, entries := range basedOn.All() {
		l, _ := entries.([]any)
		for _, e := range l {
			if entry, ok := e.(*pyjson.OrderedMap); ok {
				id, _ := entry.Get("id")
				if s, ok := id.(string); ok && units[s] != "" {
					entry.Set("id", units[s])
				}
			}
		}
	}
}

// remapCausalLinks points an invalidated memory's edges at the restored units, dropping an edge
// with an end that did not come back.
func remapCausalLinks(v any, units map[string]string) []any {
	out := []any{}
	if s, ok := v.(string); ok {
		v = pg.ParseJSON(s)
	}
	l, _ := v.([]any)
	for _, e := range l {
		edge, ok := e.(*pyjson.OrderedMap)
		if !ok {
			continue
		}
		from, to := units[textOf(edge, "from_unit_id")], units[textOf(edge, "to_unit_id")]
		if from != "" && to != "" {
			edge.Set("from_unit_id", from)
			edge.Set("to_unit_id", to)
			out = append(out, edge)
		}
	}
	return out
}
