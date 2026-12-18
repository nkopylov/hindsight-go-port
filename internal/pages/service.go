package pages

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/nkopylov/hindsight-go-port/internal/banks"
	"github.com/nkopylov/hindsight-go-port/internal/db/pool"
	"github.com/nkopylov/hindsight-go-port/internal/db/tx"
	"github.com/nkopylov/hindsight-go-port/internal/engine"
	"github.com/nkopylov/hindsight-go-port/internal/entities"
	"github.com/nkopylov/hindsight-go-port/internal/ids"
	"github.com/nkopylov/hindsight-go-port/internal/mentalmodels"
	"github.com/nkopylov/hindsight-go-port/internal/pyfmt"
	"github.com/nkopylov/hindsight-go-port/internal/pyjson"
	pgstore "github.com/nkopylov/hindsight-go-port/internal/store/pg"
	"github.com/nkopylov/hindsight-go-port/internal/tags"
)

// DefaultMaxTokens is a new page's max_tokens when the request leaves it out.
const DefaultMaxTokens = 4096

const (
	rrfK    = "60"
	rrfNorm = "61.0"
)

const kpColumns = "id, bank_id, parent_id, kind, name, mental_model_id, sort_order, managed, created_at, updated_at"

const kpPageSelect = "kp.id, kp.bank_id, kp.parent_id, kp.kind, kp.name, kp.mental_model_id, " +
	"kp.sort_order, kp.managed, kp.created_at, kp.updated_at, " +
	"mm.tags AS mm_tags, mm.source_query AS mm_source_query, " +
	"mm.trigger AS mm_trigger, " +
	"mm.last_refreshed_at AS mm_last_refreshed_at, " +
	"mm.last_refresh_failed_at AS mm_last_refresh_failed_at, " +
	"mm.last_memory_seen_at AS mm_last_memory_seen_at"

// QueryEmbedFunc embeds a search query.
type QueryEmbedFunc func(ctx context.Context, text string) ([]float64, error)

// Service runs the page tree operations over the engine's pool.
type Service struct {
	e          *engine.Engine
	banks      *banks.Service
	mm         *mentalmodels.Service
	ent        *entities.Service
	store      *pgstore.Store
	embedQuery QueryEmbedFunc
}

func New(e *engine.Engine, b *banks.Service, mm *mentalmodels.Service, embedQuery QueryEmbedFunc) *Service {
	return &Service{e: e, banks: b, mm: mm, ent: entities.New(e, b), store: pgstore.New(e.Names), embedQuery: embedQuery}
}

func (s *Service) acquire(ctx context.Context) (*pool.Conn, error) {
	return s.e.Pool.AcquireWithRetry(ctx, time.Duration(s.e.Config.Static.DBPoolSlowAcquireThresholdSeconds*float64(time.Second)))
}

func (s *Service) table(ctx context.Context, name string) string { return s.e.Names.Table(ctx, name) }

func (s *Service) join(ctx context.Context) string {
	return s.table(ctx, "knowledge_pages") + " kp LEFT JOIN " + s.table(ctx, "mental_models") +
		" mm ON mm.id = kp.mental_model_id AND mm.bank_id = kp.bank_id"
}

func valueErr(msg string) error { return &engine.ErrValue{Msg: msg} }

func mergeTrigger(supplied, base *pyjson.OrderedMap) (*pyjson.OrderedMap, error) {
	out, err := mentalmodels.MergeTrigger(supplied, base)
	var tc mentalmodels.TriggerConflictError
	if errors.As(err, &tc) {
		return nil, valueErr(tc.Error())
	}
	return out, err
}

func scanPlain(row pgx.Row) (*Row, error) {
	var r Row
	if err := row.Scan(&r.ID, &r.BankID, &r.ParentID, &r.Kind, &r.Name, &r.MentalModelID, &r.SortOrder, &r.Managed,
		&r.CreatedAt, &r.UpdatedAt); err != nil {
		return nil, err
	}
	return &r, nil
}

func joinedDest(r *Row) []any {
	r.Joined = true
	return []any{&r.ID, &r.BankID, &r.ParentID, &r.Kind, &r.Name, &r.MentalModelID, &r.SortOrder, &r.Managed,
		&r.CreatedAt, &r.UpdatedAt, &r.MMTags, &r.MMSourceQuery, &r.MMTrigger, &r.MMLastRefreshedAt,
		&r.MMLastRefreshFailedAt, &r.MMLastMemorySeenAt}
}

func (s *Service) lockBank(ctx context.Context, c *tx.Conn, bankID string) error {
	rows, err := c.Query(ctx, "SELECT bank_id FROM "+s.table(ctx, "banks")+" WHERE bank_id = $1 FOR NO KEY UPDATE", bankID)
	if err != nil {
		return err
	}
	rows.Close()
	return rows.Err()
}

func (s *Service) assertFolderParent(ctx context.Context, c *tx.Conn, bankID string, parentID *string) error {
	if parentID == nil {
		return nil
	}
	var kind string
	err := c.QueryRow(ctx, "SELECT kind FROM "+s.table(ctx, "knowledge_pages")+" WHERE bank_id = $1 AND id = $2", bankID, *parentID).Scan(&kind)
	if errors.Is(err, pgx.ErrNoRows) {
		return valueErr(fmt.Sprintf("Parent folder '%s' not found", *parentID))
	}
	if err != nil {
		return err
	}
	if kind != "folder" {
		return valueErr(fmt.Sprintf("Parent '%s' is not a folder", *parentID))
	}
	return nil
}

func isPageNameConflict(err error) bool {
	var pgErr *pgconn.PgError
	return errors.As(err, &pgErr) && pgErr.Code == "23505" && pgErr.ConstraintName == "uq_kp_folder_pagename"
}

// CreateFolder creates a folder under parentID (nil: the root), creating the bank when missing.
func (s *Service) CreateFolder(ctx context.Context, rc *engine.RequestContext, bankID, name string, parentID *string) (*Row, error) {
	ctx, err := s.e.Authenticate(ctx, rc)
	if err != nil {
		return nil, err
	}
	folderID := "kf-" + ids.NewHex()
	var row *Row
	err = s.e.Pool.RetryTx(ctx, func(ctx context.Context, c *tx.Conn) error {
		if _, err := s.banks.EnsureBankExists(ctx, rc, bankID, c); err != nil {
			return err
		}
		if err := s.lockBank(ctx, c, bankID); err != nil {
			return err
		}
		if err := s.assertFolderParent(ctx, c, bankID, parentID); err != nil {
			return err
		}
		var err error
		row, err = scanPlain(c.QueryRow(ctx, `
                        INSERT INTO `+s.table(ctx, "knowledge_pages")+` (id, bank_id, parent_id, kind, name, managed)
                        VALUES ($1, $2, $3, 'folder', $4, $5)
                        RETURNING `+kpColumns+`
                        `, folderID, bankID, parentID, name, false))
		return err
	})
	return row, err
}

// CreatePageInput is a new page's fields; nil Tags, MaxTokens and Trigger take the defaults.
type CreatePageInput struct {
	Name        string
	SourceQuery string
	Content     string
	ParentID    *string
	Tags        []string
	MaxTokens   *int64
	Trigger     *pyjson.OrderedMap
}

// CreatePage creates a page and its backing mental model in one transaction; nil when a page of
// that name already sits in the folder.
func (s *Service) CreatePage(ctx context.Context, rc *engine.RequestContext, bankID string, in CreatePageInput) (*Row, error) {
	ctx, err := s.e.Authenticate(ctx, rc)
	if err != nil {
		return nil, err
	}
	mmID := "mm-" + ids.NewHex()
	vec, err := s.mm.EmbeddingVector(ctx, bankID, in.Name, in.Content)
	if err != nil {
		return nil, err
	}
	var embedding *string
	if len(vec) > 0 {
		lit := pyfmt.ReprFloatList(vec)
		embedding = &lit
	}
	maxTokens := int64(DefaultMaxTokens)
	if in.MaxTokens != nil {
		maxTokens = *in.MaxTokens
	}
	cfg, err := s.e.Resolver.BankConfig(ctx, bankID, true)
	if err != nil {
		return nil, err
	}
	var bankDefault *pyjson.OrderedMap
	if v, ok := cfg.Get("page_default_trigger"); ok && v != nil {
		m, ok := v.(*pyjson.OrderedMap)
		if !ok {
			return nil, fmt.Errorf("page_default_trigger: %T is not a mapping", v)
		}
		bankDefault = m
	}
	pageDefault, err := mergeTrigger(bankDefault, nil)
	if err != nil {
		return nil, err
	}
	trigger, err := mergeTrigger(in.Trigger, pageDefault)
	if err != nil {
		return nil, err
	}
	pageID := "kp-" + ids.NewHex()
	var created bool
	var row *Row
	err = s.e.Pool.RetryTx(ctx, func(ctx context.Context, c *tx.Conn) error {
		var err error
		if created, err = s.banks.EnsureBankExists(ctx, rc, bankID, c); err != nil {
			return err
		}
		if err := s.lockBank(ctx, c, bankID); err != nil {
			return err
		}
		if err := s.assertFolderParent(ctx, c, bankID, in.ParentID); err != nil {
			return err
		}
		if _, err := s.mm.InsertPinned(ctx, c, mmID, bankID, in.Name, in.SourceQuery, in.Content, embedding, in.Tags, &maxTokens, trigger); err != nil {
			return err
		}
		row, err = scanPlain(c.QueryRow(ctx, `
                        INSERT INTO `+s.table(ctx, "knowledge_pages")+`
                            (id, bank_id, parent_id, kind, name, mental_model_id, managed)
                        VALUES ($1, $2, $3, 'page', $4, $5, $6)
                        RETURNING `+kpColumns+`
                        `, pageID, bankID, in.ParentID, in.Name, mmID, false))
		return err
	})
	if isPageNameConflict(err) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	if created {
		s.banks.ApplyDefaultTemplate(ctx, rc, bankID)
	}
	slog.InfoContext(ctx, fmt.Sprintf("[MENTAL_MODELS] Created pinned mental model '%s' for bank %s", in.Name, bankID))
	return row, nil
}

func (s *Service) readFilter(ctx context.Context, bankID string, f TagFilter) (TagFilter, error) {
	if err := s.banks.RequireBankExists(ctx, bankID); err != nil {
		return f, err
	}
	groups, err := s.ent.ResolveFuzzyTagGroups(ctx, bankID, f.Groups)
	f.Groups = groups
	return f, err
}

// List is every folder and page of the bank, sorted for the tree and pruned to the filter; with
// staleness each page carries IsStale.
func (s *Service) List(ctx context.Context, rc *engine.RequestContext, bankID string, withStaleness bool, f TagFilter) ([]*Row, map[string]bool, error) {
	ctx, err := s.e.Authenticate(ctx, rc)
	if err != nil {
		return nil, nil, err
	}
	if f, err = s.readFilter(ctx, bankID, f); err != nil {
		return nil, nil, err
	}
	c, err := s.acquire(ctx)
	if err != nil {
		return nil, nil, err
	}
	defer c.Release()
	q, err := c.Query(ctx, `
                SELECT `+kpPageSelect+`
                FROM `+s.join(ctx)+`
                WHERE kp.bank_id = $1
                `, bankID)
	if err != nil {
		return nil, nil, err
	}
	var rows []*Row
	for q.Next() {
		r := &Row{}
		if err := q.Scan(joinedDest(r)...); err != nil {
			q.Close()
			return nil, nil, err
		}
		rows = append(rows, r)
	}
	q.Close()
	if err := q.Err(); err != nil {
		return nil, nil, err
	}
	SortRows(rows)
	if f.Active() {
		if rows, err = PruneRows(rows, f); err != nil {
			return nil, nil, err
		}
	}
	if !withStaleness {
		return rows, nil, nil
	}
	var scopes []mentalmodels.KeyedScope
	for _, r := range rows {
		if r.Kind != "page" {
			continue
		}
		var trig any
		if r.MMTrigger != nil {
			trig = *r.MMTrigger
		}
		sc, err := mentalmodels.MentalModelStaleScope(r.ID, r.MMTags, trig, r.MMLastMemorySeenAt, r.MMLastRefreshedAt)
		if err != nil {
			return nil, nil, err
		}
		scopes = append(scopes, mentalmodels.KeyedScope{Key: r.ID, Scope: sc})
	}
	stale, err := s.mm.ComputeAreStale(ctx, c.Conn, bankID, scopes, nil)
	if err != nil {
		return nil, nil, err
	}
	return rows, stale, nil
}

// Get is a page node with its mental model's content; nil when the bank has no such page.
func (s *Service) Get(ctx context.Context, rc *engine.RequestContext, bankID, pageID string) (*Row, error) {
	ctx, err := s.e.Authenticate(ctx, rc)
	if err != nil {
		return nil, err
	}
	c, err := s.acquire(ctx)
	if err != nil {
		return nil, err
	}
	defer c.Release()
	r := &Row{}
	err = c.QueryRow(ctx, `
                SELECT `+kpPageSelect+`, mm.content AS mm_content
                FROM `+s.join(ctx)+`
                WHERE kp.bank_id = $1 AND kp.id = $2 AND kp.kind = 'page'
                `, bankID, pageID).Scan(append(joinedDest(r), &r.MMContent)...)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return r, nil
}

// Hit is one search result.
type Hit struct {
	ID            string
	Name          string
	MentalModelID *string
	SourceQuery   *string
	Snippet       string
	Score         float64
	UpdatedAt     *time.Time
}

// Search ranks the bank's pages for query: vector similarity on the backing models, fused by
// reciprocal rank with a BM25 arm when the bank has text search on.
func (s *Service) Search(ctx context.Context, rc *engine.RequestContext, bankID, query string, limit int64, f TagFilter) ([]Hit, error) {
	return s.hybridSearch(ctx, rc, bankID, query, limit, f, true)
}

// SearchMentalModels is Search over every mental model of the bank, standalone ones included;
// a hit's ID is the mental model's.
func (s *Service) SearchMentalModels(ctx context.Context, rc *engine.RequestContext, bankID, query string, limit int64, f TagFilter) ([]Hit, error) {
	return s.hybridSearch(ctx, rc, bankID, query, limit, f, false)
}

// hybridSearch ranks pages through the page tree (pagesOnly) or mental models straight off
// mental_models.
func (s *Service) hybridSearch(ctx context.Context, rc *engine.RequestContext, bankID, query string, limit int64, f TagFilter, pagesOnly bool) ([]Hit, error) {
	ctx, err := s.e.Authenticate(ctx, rc)
	if err != nil {
		return nil, err
	}
	if f, err = s.readFilter(ctx, bankID, f); err != nil {
		return nil, err
	}
	if query = pyfmt.Strip(query); query == "" {
		return []Hit{}, nil
	}
	limit = max(1, min(limit, 50))
	fetch := min(max(limit*4, 40), 200)
	vec, err := s.embedQuery(ctx, query)
	if err != nil {
		return nil, err
	}
	var emb *string
	if len(vec) > 0 {
		lit := pyfmt.ReprFloatList(vec)
		emb = &lit
	}
	cfg, err := s.e.Resolver.BankConfig(ctx, bankID, true)
	if err != nil {
		return nil, err
	}
	textSearch := true
	if v, ok := cfg.Get("enable_text_search"); ok {
		textSearch = pyTruthy(v)
	}
	tokens := pgstore.BM25Tokens(query, textSearch)
	withBM25 := len(tokens) > 0
	if !withBM25 && emb == nil {
		return []Hit{}, nil
	}
	c, err := s.acquire(ctx)
	if err != nil {
		return nil, err
	}
	defer c.Release()
	offset := 3
	if emb != nil && withBM25 {
		offset = 4
	}
	tc, err := f.Clause(offset)
	if err != nil {
		return nil, err
	}
	src, key, cols := s.join(ctx), "kp.id", "kp.id, kp.name, kp.mental_model_id"
	scope := func(n int) string { return fmt.Sprintf("kp.bank_id = $%d AND kp.kind = 'page'", n) }
	hydrate := fmt.Sprintf("JOIN %s kp ON kp.id = f.page_id AND kp.bank_id = $2 "+
		"LEFT JOIN %s mm ON mm.id = kp.mental_model_id AND mm.bank_id = kp.bank_id",
		s.table(ctx, "knowledge_pages"), s.table(ctx, "mental_models"))
	if !pagesOnly {
		src, key, cols = s.table(ctx, "mental_models")+" mm", "mm.id", "mm.id, mm.name, mm.id AS mental_model_id"
		scope = func(n int) string { return fmt.Sprintf("mm.bank_id = $%d", n) }
		hydrate = fmt.Sprintf("JOIN %s mm ON mm.id = f.page_id AND mm.bank_id = $2", s.table(ctx, "mental_models"))
	}
	var sql string
	var args []any
	switch {
	case emb != nil && !withBM25:
		sql = fmt.Sprintf(`
                    SELECT %s,
                           mm.content, mm.source_query, mm.last_refreshed_at AS updated_at,
                           %s / (%s + ROW_NUMBER() OVER (ORDER BY mm.embedding <=> $1::vector)) AS score
                    FROM %s
                    WHERE %s AND mm.embedding IS NOT NULL
                          %s
                    ORDER BY mm.embedding <=> $1::vector
                    LIMIT %d
                `, cols, rrfNorm, rrfK, src, scope(2), tc.SQL, limit)
		args = append([]any{*emb, bankID}, tc.Params...)
	case emb != nil:
		text := s.store.BM25Text(ctx, c.Conn, &s.e.Config.Static, tokens, "mental_models", "english")
		orderBy, match := bm25Arm("$3")
		sql = fmt.Sprintf(`
                        WITH vec AS (
                            SELECT %[11]s AS page_id,
                                   ROW_NUMBER() OVER (ORDER BY mm.embedding <=> $1::vector) AS rnk
                            FROM %[1]s
                            WHERE %[12]s AND mm.embedding IS NOT NULL
                                  %[2]s
                            ORDER BY mm.embedding <=> $1::vector
                            LIMIT %[3]d
                        ),
                        bm AS (
                            SELECT %[11]s AS page_id,
                                   ROW_NUMBER() OVER (ORDER BY %[4]s) AS rnk
                            FROM %[1]s
                            WHERE %[12]s
                                  %[5]s
                                  %[2]s
                            ORDER BY %[4]s
                            LIMIT %[3]d
                        ),
                        fused AS (
                            SELECT COALESCE(vec.page_id, bm.page_id) AS page_id,
                                   (%[6]s / 2) * (COALESCE(1.0 / (%[7]s + vec.rnk), 0)
                                                                + COALESCE(1.0 / (%[7]s + bm.rnk), 0)) AS score
                            FROM vec FULL OUTER JOIN bm ON vec.page_id = bm.page_id
                        )
                        SELECT %[13]s,
                               mm.content, mm.source_query, mm.last_refreshed_at AS updated_at, f.score
                        FROM fused f
                        %[8]s
                        ORDER BY f.score DESC
                        LIMIT %[10]d
                    `, src, tc.SQL, fetch, orderBy, match, rrfNorm, rrfK, hydrate, "", limit, key, scope(2), cols)
		args = append([]any{*emb, bankID, text}, tc.Params...)
	default:
		text := s.store.BM25Text(ctx, c.Conn, &s.e.Config.Static, tokens, "mental_models", "english")
		orderBy, match := bm25Arm("$2")
		sql = fmt.Sprintf(`
                        SELECT %s,
                               mm.content, mm.source_query, mm.last_refreshed_at AS updated_at,
                               %s / (%s + ROW_NUMBER() OVER (ORDER BY %s)) AS score
                        FROM %s
                        WHERE %s
                              %s
                              %s
                        ORDER BY %s
                        LIMIT %d
                    `, cols, rrfNorm, rrfK, orderBy, src, scope(1), match, tc.SQL, orderBy, limit)
		args = append([]any{bankID, text}, tc.Params...)
	}
	q, err := c.Query(ctx, sql, args...)
	if err != nil {
		return nil, err
	}
	defer q.Close()
	out := []Hit{}
	for q.Next() {
		var h Hit
		var content *string
		var score pgtype.Numeric
		if err := q.Scan(&h.ID, &h.Name, &h.MentalModelID, &content, &h.SourceQuery, &h.UpdatedAt, &score); err != nil {
			return nil, err
		}
		h.Snippet = Snippet(content)
		if h.Score, err = ScoreFloat(score); err != nil {
			return nil, err
		}
		out = append(out, h)
	}
	return out, q.Err()
}

func bm25Arm(param string) (orderBy, match string) {
	score := "ts_rank_cd(mm.search_vector, to_tsquery('english', " + param + "))"
	return score + " DESC", "AND mm.search_vector @@ to_tsquery('english', " + param + ")"
}

func pyTruthy(v any) bool {
	switch x := v.(type) {
	case nil:
		return false
	case bool:
		return x
	case string:
		return x != ""
	case int64:
		return x != 0
	case float64:
		return x != 0
	case []any:
		return len(x) > 0
	case *pyjson.OrderedMap:
		return x.Len() > 0
	}
	return true
}

// UpdateInput is a node patch: nil fields are not supplied, Move with a nil ParentID moves the
// node to the root.
type UpdateInput struct {
	Name        *string
	Move        bool
	ParentID    *string
	SourceQuery *string
	Tags        *[]string
	MaxTokens   *int64
	Trigger     *pyjson.OrderedMap
}

// Update renames, moves and/or edits a page's options in one transaction; nil when the node is
// missing, or page options were given for a folder.
func (s *Service) Update(ctx context.Context, rc *engine.RequestContext, bankID, nodeID string, in UpdateInput) (*Row, error) {
	ctx, err := s.e.Authenticate(ctx, rc)
	if err != nil {
		return nil, err
	}
	pageOptions := in.SourceQuery != nil || in.Tags != nil || in.MaxTokens != nil || in.Trigger != nil
	if in.Name == nil && !in.Move && !pageOptions {
		return nil, valueErr("Provide name, parent_id, source_query, tags, max_tokens, and/or trigger to update")
	}
	if in.Move && in.ParentID != nil && *in.ParentID == nodeID {
		return nil, valueErr("A node cannot be its own parent")
	}
	c, err := s.acquire(ctx)
	if err != nil {
		return nil, err
	}
	defer c.Release()
	kp := s.table(ctx, "knowledge_pages")
	var out *Row
	err = c.Transaction(ctx, func(ctx context.Context) error {
		if in.Move {
			if err := s.lockBank(ctx, c.Conn, bankID); err != nil {
				return err
			}
		}
		var kind string
		var mmID *string
		err := c.QueryRow(ctx, "SELECT kind, mental_model_id FROM "+kp+" WHERE bank_id = $1 AND id = $2", bankID, nodeID).Scan(&kind, &mmID)
		if errors.Is(err, pgx.ErrNoRows) {
			return nil
		}
		if err != nil {
			return err
		}
		if pageOptions && (kind != "page" || mmID == nil) {
			return nil
		}
		if in.Move {
			if err := s.assertFolderParent(ctx, c.Conn, bankID, in.ParentID); err != nil {
				return err
			}
			if in.ParentID != nil {
				if err := s.checkCycle(ctx, c.Conn, bankID, nodeID, *in.ParentID); err != nil {
					return err
				}
			}
		}
		var updates []string
		params := []any{bankID, nodeID}
		if in.Name != nil {
			params = append(params, *in.Name)
			updates = append(updates, fmt.Sprintf("name = $%d", len(params)))
		}
		if in.Move {
			params = append(params, in.ParentID)
			updates = append(updates, fmt.Sprintf("parent_id = $%d", len(params)))
		}
		if len(updates) > 0 {
			set := ""
			for i, u := range updates {
				if i > 0 {
					set += ", "
				}
				set += u
			}
			if _, err := c.Exec(ctx, "UPDATE "+kp+" "+
				"SET "+set+", updated_at = now() "+
				"WHERE bank_id = $1 AND id = $2", params...); err != nil {
				return err
			}
		}
		if mmID != nil && (in.Name != nil || pageOptions) {
			if _, err := s.mm.Update(ctx, rc, bankID, *mmID, mentalmodels.Update{Name: in.Name, SourceQuery: in.SourceQuery,
				Tags: in.Tags, MaxTokens: in.MaxTokens, Trigger: in.Trigger, Conn: c.Conn}); err != nil {
				var tc mentalmodels.TriggerConflictError
				if errors.As(err, &tc) {
					return valueErr(tc.Error())
				}
				return err
			}
		}
		r := &Row{}
		err = c.QueryRow(ctx, "SELECT "+kpPageSelect+" FROM "+s.join(ctx)+" WHERE kp.bank_id = $1 AND kp.id = $2", bankID, nodeID).
			Scan(joinedDest(r)...)
		if errors.Is(err, pgx.ErrNoRows) {
			return nil
		}
		if err != nil {
			return err
		}
		out = r
		return nil
	})
	if err != nil {
		return nil, err
	}
	return out, nil
}

func (s *Service) checkCycle(ctx context.Context, c *tx.Conn, bankID, nodeID, newParent string) error {
	q, err := c.Query(ctx, "SELECT id, parent_id FROM "+s.table(ctx, "knowledge_pages")+" WHERE bank_id = $1", bankID)
	if err != nil {
		return err
	}
	parents := map[string]*string{}
	for q.Next() {
		var id string
		var parent *string
		if err := q.Scan(&id, &parent); err != nil {
			q.Close()
			return err
		}
		parents[id] = parent
	}
	q.Close()
	if err := q.Err(); err != nil {
		return err
	}
	seen := map[string]bool{}
	cursor := &newParent
	for cursor != nil {
		if *cursor == nodeID {
			return valueErr("Cannot move a node into its own subtree")
		}
		if seen[*cursor] {
			return valueErr(fmt.Sprintf("Page tree for bank '%s' contains a parent cycle", bankID))
		}
		seen[*cursor] = true
		cursor = parents[*cursor]
	}
	return nil
}

// Delete removes a node, its subtree and every backing mental model in it; false when the bank
// has no such node.
func (s *Service) Delete(ctx context.Context, rc *engine.RequestContext, bankID, nodeID string) (bool, error) {
	ctx, err := s.e.Authenticate(ctx, rc)
	if err != nil {
		return false, err
	}
	c, err := s.acquire(ctx)
	if err != nil {
		return false, err
	}
	defer c.Release()
	kp := s.table(ctx, "knowledge_pages")
	found := false
	err = c.Transaction(ctx, func(ctx context.Context) error {
		if err := s.lockBank(ctx, c.Conn, bankID); err != nil {
			return err
		}
		type node struct {
			id, mmID string
			parent   *string
		}
		q, err := c.Query(ctx, "SELECT id, parent_id, mental_model_id FROM "+kp+" WHERE bank_id = $1", bankID)
		if err != nil {
			return err
		}
		var all []node
		for q.Next() {
			var n node
			var mm *string
			if err := q.Scan(&n.id, &n.parent, &mm); err != nil {
				q.Close()
				return err
			}
			if mm != nil {
				n.mmID = *mm
			}
			all = append(all, n)
		}
		q.Close()
		if err := q.Err(); err != nil {
			return err
		}
		const rootKey = "\x00"
		byParent := map[string][]node{}
		var root *node
		for i, n := range all {
			key := rootKey
			if n.parent != nil {
				key = "\x01" + *n.parent
			}
			byParent[key] = append(byParent[key], n)
			if root == nil && n.id == nodeID {
				root = &all[i]
			}
		}
		if root == nil {
			return nil
		}
		found = true
		stack := []node{*root}
		visited := map[string]bool{}
		var mmIDs []string
		for len(stack) > 0 {
			n := stack[len(stack)-1]
			stack = stack[:len(stack)-1]
			if visited[n.id] {
				continue
			}
			visited[n.id] = true
			stack = append(stack, byParent["\x01"+n.id]...)
			if n.mmID != "" {
				mmIDs = append(mmIDs, n.mmID)
			}
		}
		for _, id := range mmIDs {
			if _, err := c.Exec(ctx, "DELETE FROM "+s.table(ctx, "mental_models")+" WHERE bank_id = $1 AND id = $2", bankID, id); err != nil {
				return err
			}
		}
		_, err = c.Exec(ctx, "DELETE FROM "+kp+" WHERE bank_id = $1 AND id = $2", bankID, nodeID)
		return err
	})
	return found, err
}

// ExportPage is one page of an export: its node, the page with content, and its history.
type ExportPage struct {
	Page    *Row
	History []*pyjson.OrderedMap
}

// Export gathers every node and, per page, its content and refresh history.
func (s *Service) Export(ctx context.Context, rc *engine.RequestContext, bankID string) ([]*Row, []ExportPage, error) {
	ctx, err := s.e.Authenticate(ctx, rc)
	if err != nil {
		return nil, nil, err
	}
	if err := s.banks.RequireBankExists(ctx, bankID); err != nil {
		return nil, nil, err
	}
	nodes, _, err := s.List(ctx, rc, bankID, false, TagFilter{Match: tags.Any})
	if err != nil {
		return nil, nil, err
	}
	var pages []ExportPage
	for _, n := range nodes {
		if n.Kind != "page" {
			continue
		}
		page, err := s.Get(ctx, rc, bankID, n.ID)
		if err != nil {
			return nil, nil, err
		}
		if page == nil {
			continue
		}
		var history []*pyjson.OrderedMap
		if n.MentalModelID != nil && *n.MentalModelID != "" {
			h, _, err := s.mm.History(ctx, rc, bankID, *n.MentalModelID)
			if err != nil {
				return nil, nil, err
			}
			history = h
		}
		pages = append(pages, ExportPage{Page: page, History: history})
	}
	return nodes, pages, nil
}
