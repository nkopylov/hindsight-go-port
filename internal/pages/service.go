package pages

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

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
	"github.com/nkopylov/hindsight-go-port/plugin"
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
	ctx, scope, err := s.e.Scoped(ctx, rc, bankID, plugin.CreateKnowledgeFolder)
	if err != nil {
		return nil, err
	}
	folderID := "kf-" + ids.NewHex()
	var row *Row
	err = s.banks.WriteInBank(ctx, rc, bankID, func(ctx context.Context, c *tx.Conn) error {
		if err := s.lockBank(ctx, c, bankID); err != nil {
			return err
		}
		if err := s.checkNodes(ctx, c, scope, bankID, []string{deref(parentID)}, nil); err != nil {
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
	ctx, scope, err := s.e.Scoped(ctx, rc, bankID, plugin.CreateKnowledgePage)
	if err != nil {
		return nil, err
	}
	if err := mentalmodels.CheckNewTags(scope, in.Tags, "a page"); err != nil {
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
	if trigger, err = mentalmodels.ScopeTrigger(trigger, scope.Read); err != nil {
		return nil, err
	}
	pageID := "kp-" + ids.NewHex()
	var row *Row
	err = s.banks.WriteInBank(ctx, rc, bankID, func(ctx context.Context, c *tx.Conn) error {
		if err := s.lockBank(ctx, c, bankID); err != nil {
			return err
		}
		if err := s.checkNodes(ctx, c, scope, bankID, []string{deref(in.ParentID)}, nil); err != nil {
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
	slog.InfoContext(ctx, fmt.Sprintf("[MENTAL_MODELS] Created pinned mental model '%s' for bank %s", in.Name, bankID))
	return row, nil
}

func (s *Service) readFilter(ctx context.Context, rc *engine.RequestContext, bankID string, op plugin.BankRead, f TagFilter) (TagFilter, error) {
	ask := plugin.BankReadRequest{Bank: bankID, Operation: op, Tags: f.Tags, TagsMatch: string(f.Match), TagGroups: f.Groups}
	if err := s.e.AskPages(ctx, rc, &ask); err != nil {
		return f, err
	}
	f = TagFilter{Tags: ask.Tags, Match: tags.Match(ask.TagsMatch), Groups: ask.TagGroups}
	if err := s.banks.RequireBankExists(ctx, bankID); err != nil {
		return f, err
	}
	groups, err := s.ent.ResolveFuzzyTagGroups(ctx, bankID, f.Groups)
	f.Groups = groups
	return f, err
}

// allRows is every folder and page of the bank, unsorted.
func (s *Service) allRows(ctx context.Context, c *tx.Conn, bankID string) ([]*Row, error) {
	q, err := c.Query(ctx, `
                SELECT `+kpPageSelect+`
                FROM `+s.join(ctx)+`
                WHERE kp.bank_id = $1
                `, bankID)
	if err != nil {
		return nil, err
	}
	var rows []*Row
	for q.Next() {
		r := &Row{}
		if err := q.Scan(joinedDest(r)...); err != nil {
			q.Close()
			return nil, err
		}
		rows = append(rows, r)
	}
	q.Close()
	if err := q.Err(); err != nil {
		return nil, err
	}
	return rows, nil
}

// checkNodes refuses a write that names a node a limited caller does not see (404), or that changes a page they may
// not write, itself or under a changed folder (403). An empty id is the tree's root.
func (s *Service) checkNodes(ctx context.Context, c *tx.Conn, scope engine.Scope, bankID string, named, changed []string) error {
	if !scope.Limited() {
		return nil
	}
	rows, err := s.allRows(ctx, c, bankID)
	if err != nil {
		return err
	}
	seen := RowsInScope(rows, scope.Read)
	for _, id := range named {
		if id != "" && !slices.ContainsFunc(seen, func(r *Row) bool { return r.ID == id }) {
			return &engine.ErrValidation{Status: 404, Reason: fmt.Sprintf("Page node '%s' not found", id)}
		}
	}
	for _, id := range changed {
		if id == "" {
			continue
		}
		for _, r := range subtree(rows, id) {
			if r.Kind == "page" {
				if err := scope.CheckWrite(r.MMTags, "page '"+name(r)+"'"); err != nil {
					return err
				}
			}
		}
	}
	return nil
}

func deref(s *string) string {
	if s == nil {
		return ""
	}
	return *s
}

// List is every folder and page of the bank, sorted for the tree and pruned to the filter; with
// staleness each page carries IsStale.
func (s *Service) List(ctx context.Context, rc *engine.RequestContext, bankID string, withStaleness bool, f TagFilter) ([]*Row, map[string]bool, error) {
	ctx, scope, err := s.e.Scoped(ctx, rc, bankID, engine.OwnHook)
	if err != nil {
		return nil, nil, err
	}
	if f, err = s.readFilter(ctx, rc, bankID, plugin.GetKnowledgeBaseTree, f); err != nil {
		return nil, nil, err
	}
	c, err := s.acquire(ctx)
	if err != nil {
		return nil, nil, err
	}
	defer c.Release()
	rows, err := s.allRows(ctx, c.Conn, bankID)
	if err != nil {
		return nil, nil, err
	}
	SortRows(rows)
	if f.Active() {
		if rows, err = PruneRows(rows, f); err != nil {
			return nil, nil, err
		}
	}
	if scope.Limited() {
		rows = RowsInScope(rows, scope.Read)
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
	ctx, scope, err := s.e.Scoped(ctx, rc, bankID, plugin.GetKnowledgePage)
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
	if !scope.Reads(r.MMTags) {
		return nil, nil
	}
	if id := deref(r.MentalModelID); id != "" {
		if err := s.e.AskModelGet(ctx, rc, bankID, id); err != nil {
			return nil, err
		}
		s.mm.TellRead(ctx, rc, bankID, id, deref(r.MMContent))
	}
	return r, nil
}

// Search ranks the bank's pages for query: vector similarity on the backing models, fused by
// reciprocal rank with a BM25 arm when the bank has text search on, each arm under its min_scores
// floor.
func (s *Service) Search(ctx context.Context, rc *engine.RequestContext, bankID, query string, limit int64, f TagFilter, ms *MinScores) ([]Hit, error) {
	return s.hybridSearch(ctx, rc, bankID, query, limit, f, ms, true)
}

// SearchMentalModels is Search over every mental model of the bank, standalone ones included;
// a hit's ID is the mental model's.
func (s *Service) SearchMentalModels(ctx context.Context, rc *engine.RequestContext, bankID, query string, limit int64, f TagFilter, ms *MinScores) ([]Hit, error) {
	return s.hybridSearch(ctx, rc, bankID, query, limit, f, ms, false)
}

// Ranker is the service's ranking, for reflect's page search.
func (s *Service) Ranker() Ranker {
	return Ranker{Names: s.e.Names, Store: s.store, Static: &s.e.Config.Static}
}

// hybridSearch ranks pages through the page tree (pagesOnly) or mental models straight off
// mental_models.
func (s *Service) hybridSearch(ctx context.Context, rc *engine.RequestContext, bankID, query string, limit int64, f TagFilter, ms *MinScores, pagesOnly bool) ([]Hit, error) {
	if err := CheckMinScores(ms); err != nil {
		return nil, err
	}
	ctx, scope, err := s.e.Scoped(ctx, rc, bankID, engine.OwnHook)
	if err != nil {
		return nil, err
	}
	op := plugin.SearchMentalModels
	if pagesOnly {
		op = plugin.SearchKnowledgeBase
	}
	if f, err = s.readFilter(ctx, rc, bankID, op, f); err != nil {
		return nil, err
	}
	f.Groups = scope.Narrow(f.Groups)
	if query = pyfmt.Strip(query); query == "" {
		return []Hit{}, nil
	}
	vec, err := s.embedQuery(ctx, query)
	if err != nil {
		return nil, err
	}
	cfg, err := s.e.Resolver.BankConfig(ctx, bankID, true)
	if err != nil {
		return nil, err
	}
	textSearch := true
	if v, ok := cfg.Get("enable_text_search"); ok {
		textSearch = pyTruthy(v)
	}
	c, err := s.acquire(ctx)
	if err != nil {
		return nil, err
	}
	defer c.Release()
	return s.Ranker().Rank(ctx, c.Conn, bankID, query, vec, RankOptions{Limit: max(1, min(limit, 50)), Filter: f,
		PagesOnly: pagesOnly, TextSearch: textSearch, MinScores: ms})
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
	ctx, scope, err := s.e.Scoped(ctx, rc, bankID, engine.OwnHook)
	if err != nil {
		return nil, err
	}
	pageOptions := in.SourceQuery != nil || in.Tags != nil || in.MaxTokens != nil || in.Trigger != nil
	if in.Name == nil && !in.Move && !pageOptions {
		return nil, valueErr("Provide name, parent_id, source_query, tags, max_tokens, and/or trigger to update")
	}
	var ops []engine.Op
	if in.Name != nil {
		ops = append(ops, plugin.RenameKnowledgeNode)
	}
	if in.Move {
		ops = append(ops, plugin.MoveKnowledgeNode)
	}
	if pageOptions {
		ops = append(ops, plugin.UpdateKnowledgePage)
	}
	if err := s.e.AskBank(ctx, rc, bankID, ops...); err != nil {
		return nil, err
	}
	if in.Move && in.ParentID != nil && *in.ParentID == nodeID {
		return nil, valueErr("A node cannot be its own parent")
	}
	c, err := s.acquire(ctx)
	if err != nil {
		return nil, err
	}
	defer c.Release()
	parent := ""
	if in.Move {
		parent = deref(in.ParentID)
	}
	if err := s.checkNodes(ctx, c.Conn, scope, bankID, []string{nodeID, parent}, []string{nodeID, parent}); err != nil {
		return nil, err
	}
	kp := s.table(ctx, "knowledge_pages")
	var out *Row
	targetName := in.Name
	err = c.Transaction(ctx, func(ctx context.Context) error {
		if in.Move {
			if err := s.lockBank(ctx, c.Conn, bankID); err != nil {
				return err
			}
		}
		var kind string
		var name, mmID *string
		err := c.QueryRow(ctx, "SELECT kind, name, mental_model_id FROM "+kp+" "+
			"WHERE bank_id = $1 AND id = $2", bankID, nodeID).Scan(&kind, &name, &mmID)
		if errors.Is(err, pgx.ErrNoRows) {
			return nil
		}
		if err != nil {
			return err
		}
		if targetName == nil {
			targetName = name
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
			if _, err := s.mm.Update(engine.Authorized(ctx), rc, bankID, *mmID, mentalmodels.Update{Name: in.Name, SourceQuery: in.SourceQuery,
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
	if isPageNameConflict(err) {
		taken := "None"
		if targetName != nil {
			taken = *targetName
		}
		return nil, &engine.ErrValidation{Status: 409, Reason: fmt.Sprintf("A page named '%s' already exists in this folder", taken)}
	}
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
	ctx, scope, err := s.e.Scoped(ctx, rc, bankID, plugin.DeleteKnowledgeNode)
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
		if scope.Limited() {
			rows, err := s.allRows(ctx, c.Conn, bankID)
			if err != nil {
				return err
			}
			seen := RowsInScope(rows, scope.Read)
			under := subtree(rows, nodeID)
			if len(under) == 0 || !slices.Contains(seen, under[0]) {
				return nil
			}
			if err := s.checkNodes(ctx, c.Conn, scope, bankID, nil, []string{nodeID}); err != nil {
				return err
			}
			for _, r := range under {
				if !slices.Contains(seen, r) {
					return &engine.ErrValidation{Status: 403, Reason: fmt.Sprintf("Page node '%s' holds pages outside your tag scope", nodeID)}
				}
			}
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
	ctx, _, err := s.e.Scoped(ctx, rc, bankID, plugin.ExportKnowledgeBase)
	if err != nil {
		return nil, nil, err
	}
	if err := s.banks.RequireBankExists(ctx, bankID); err != nil {
		return nil, nil, err
	}
	ctx = engine.Authorized(ctx)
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
