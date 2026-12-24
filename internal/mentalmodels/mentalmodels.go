package mentalmodels

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"math/big"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/nkopylov/hindsight-go-port/internal/banks"
	"github.com/nkopylov/hindsight-go-port/internal/db/pool"
	"github.com/nkopylov/hindsight-go-port/internal/db/tx"
	"github.com/nkopylov/hindsight-go-port/internal/doc"
	"github.com/nkopylov/hindsight-go-port/internal/engine"
	"github.com/nkopylov/hindsight-go-port/internal/ids"
	"github.com/nkopylov/hindsight-go-port/internal/llm"
	"github.com/nkopylov/hindsight-go-port/internal/pyfmt"
	"github.com/nkopylov/hindsight-go-port/internal/pyjson"
	"github.com/nkopylov/hindsight-go-port/internal/pyval"
	pgstore "github.com/nkopylov/hindsight-go-port/internal/store/pg"
	"github.com/nkopylov/hindsight-go-port/internal/tags"
	"github.com/nkopylov/hindsight-go-port/internal/tasks"
	"github.com/nkopylov/hindsight-go-port/internal/tokenizer"
	"github.com/nkopylov/hindsight-go-port/plugin"
)

// Detail levels of a mental model read.
const (
	DetailMetadata = "metadata"
	DetailConfig   = "config"
	DetailContent  = "content"
	DetailFull     = "full"
)

// HistoryKindFailure marks a history row recording a refresh that refused to write.
const HistoryKindFailure = "refresh_failed"

// RefreshPausedSQL is true for a model whose last refresh failed after its last success.
const RefreshPausedSQL = "last_refresh_failed_at IS NOT NULL AND (last_refreshed_at IS NULL OR last_refresh_failed_at > last_refreshed_at)"

const rowColumns = `id, bank_id, name, source_query, content, tags,
                       last_refreshed_at, last_memory_seen_at, last_refresh_failed_at, last_full_refreshed_at, created_at, reflect_response,
                       max_tokens, trigger, structured_content`

// Row is one mental_models row as the reads select it. IsPage is set only by List and Get.
type Row struct {
	ID                  string
	BankID              string
	Name                string
	SourceQuery         *string
	Content             *string
	Tags                []string
	LastRefreshedAt     *time.Time
	LastMemorySeenAt    *time.Time
	LastRefreshFailedAt *time.Time
	LastFullRefreshedAt *time.Time
	CreatedAt           *time.Time
	ReflectResponse     *string
	MaxTokens           *int32
	Trigger             *string
	StructuredContent   *string
	IsPage              *int32
}

func scanRow(row pgx.Row, withPage bool) (*Row, error) {
	var r Row
	dest := []any{&r.ID, &r.BankID, &r.Name, &r.SourceQuery, &r.Content, &r.Tags, &r.LastRefreshedAt, &r.LastMemorySeenAt,
		&r.LastRefreshFailedAt, &r.LastFullRefreshedAt, &r.CreatedAt, &r.ReflectResponse, &r.MaxTokens, &r.Trigger, &r.StructuredContent}
	if withPage {
		dest = append(dest, &r.IsPage)
	}
	if err := row.Scan(dest...); err != nil {
		return nil, err
	}
	return &r, nil
}

func iso(t *time.Time) any {
	if t == nil {
		return nil
	}
	return pyfmt.Isoformat(t.UTC())
}

func loadJSON(s *string) any {
	if s == nil {
		return nil
	}
	v, err := pyjson.LoadsString(*s)
	if err != nil {
		return nil
	}
	return v
}

func strOrNil(s *string) any {
	if s == nil {
		return nil
	}
	return *s
}

// Dict is the model at a detail level as the API layer reads it: metadata, then config
// (source_query, max_tokens, trigger), then content, then (full) reflect_response and
// structured_content.
func (r *Row) Dict(detail string) *pyjson.OrderedMap {
	m := pyjson.NewOrderedMap()
	m.Set("id", r.ID)
	m.Set("bank_id", r.BankID)
	m.Set("name", r.Name)
	tagList := make([]any, len(r.Tags))
	for i, t := range r.Tags {
		tagList[i] = t
	}
	m.Set("tags", tagList)
	m.Set("last_refreshed_at", iso(r.LastRefreshedAt))
	m.Set("last_memory_seen_at", iso(r.LastMemorySeenAt))
	m.Set("last_refresh_failed_at", iso(r.LastRefreshFailedAt))
	m.Set("last_full_refreshed_at", iso(r.LastFullRefreshedAt))
	m.Set("created_at", iso(r.CreatedAt))
	if r.IsPage != nil {
		m.Set("is_page", *r.IsPage != 0)
		m.Set("is_knowledge_page", *r.IsPage != 0)
	}
	if detail == DetailMetadata {
		return m
	}
	m.Set("source_query", strOrNil(r.SourceQuery))
	if r.MaxTokens != nil {
		m.Set("max_tokens", int64(*r.MaxTokens))
	} else {
		m.Set("max_tokens", nil)
	}
	m.Set("trigger", loadJSON(r.Trigger))
	if detail == DetailConfig {
		return m
	}
	m.Set("content", strOrNil(r.Content))
	if detail == DetailFull {
		m.Set("reflect_response", loadJSON(r.ReflectResponse))
		m.Set("structured_content", loadJSON(r.StructuredContent))
	}
	return m
}

// Model is a mental model read through the API: its row as a dict, and IsStale when computed.
type Model struct {
	Row     *Row
	Dict    *pyjson.OrderedMap
	IsStale *bool
}

// EmbedFunc embeds documents, one vector per text.
type EmbedFunc func(ctx context.Context, texts []string) ([][]float64, error)

// Service runs the mental model operations over the engine's pool.
type Service struct {
	e     *engine.Engine
	banks *banks.Service
	store *pgstore.Store
	embed EmbedFunc
}

func New(e *engine.Engine, b *banks.Service, embed EmbedFunc) *Service {
	return &Service{e: e, banks: b, store: pgstore.New(e.Names), embed: embed}
}

func (s *Service) acquire(ctx context.Context) (*pool.Conn, error) {
	return s.e.Pool.AcquireWithRetry(ctx, time.Duration(s.e.Config.Static.DBPoolSlowAcquireThresholdSeconds*float64(time.Second)))
}

func (s *Service) table(ctx context.Context, name string) string { return s.e.Names.Table(ctx, name) }

func (s *Service) backsPageSQL(ctx context.Context) string {
	return "EXISTS (SELECT 1 FROM " + s.table(ctx, "knowledge_pages") + " kp WHERE kp.bank_id = mm.bank_id AND kp.mental_model_id = mm.id)"
}

// EmbeddingVector embeds "{name} {content}", the text a model is searched by, under a
// mental_model_write run; nil when the backend returned no vector.
func (s *Service) EmbeddingVector(ctx context.Context, bankID, name, content string) ([]float64, error) {
	ctx = llm.OperationRun(ctx, &bankID, "mental_model_write")
	vecs, err := s.embed(ctx, []string{name + " " + content})
	if err != nil {
		return nil, err
	}
	if len(vecs) == 0 || len(vecs[0]) == 0 {
		return nil, nil
	}
	return vecs[0], nil
}

func vectorLiteral(v []float64) *string {
	if len(v) == 0 {
		return nil
	}
	s := pyfmt.ReprFloatList(v)
	return &s
}

// ListOptions filters and pages List. A nil Limit returns every match.
type ListOptions struct {
	Tags          []string
	TagsMatch     string
	Detail        string
	Limit         *int64
	Offset        *big.Int
	WithStaleness bool
	ExcludePages  bool
}

// Page is one page of a list and the number of models the filter matches.
type Page struct {
	Items []Model
	Total int64
}

func offsetArg(n *big.Int, argNum int) (int64, error) {
	if n == nil {
		return 0, nil
	}
	if !n.IsInt64() {
		return 0, fmt.Errorf("invalid input for query argument $%d: %v (value out of int64 range)", argNum, n)
	}
	return n.Int64(), nil
}

// List is a page of the bank's mental models, most recently refreshed first, ties by id.
func (s *Service) List(ctx context.Context, rc *engine.RequestContext, bankID string, o ListOptions) (*Page, error) {
	ctx, scope, err := s.e.Scoped(ctx, rc, bankID, plugin.ListMentalModels)
	if err != nil {
		return nil, err
	}
	if err := s.banks.RequireBankExists(ctx, bankID); err != nil {
		return nil, err
	}
	c, err := s.acquire(ctx)
	if err != nil {
		return nil, err
	}
	defer c.Release()

	tagFilter := ""
	params := []any{bankID}
	if len(o.Tags) > 0 {
		switch o.TagsMatch {
		case "all":
			tagFilter = " AND tags @> $2::varchar[]"
		case "exact":
			tagFilter = " AND (tags @> $2::varchar[] AND tags <@ $2::varchar[])"
		default:
			tagFilter = " AND tags && $2::varchar[]"
		}
		params = append(params, o.Tags)
	}
	groups, err := tags.GroupsWhereClause(scope.Read, len(params)+1, "")
	if err != nil {
		return nil, err
	}
	tagFilter += " " + groups.SQL
	params = append(params, groups.Params...)
	if o.ExcludePages {
		tagFilter += " AND NOT " + s.backsPageSQL(ctx)
	}
	table := s.table(ctx, "mental_models")

	var total *int64
	if err := c.QueryRow(ctx, `
                SELECT COUNT(*)
                FROM `+table+` mm
                WHERE bank_id = $1 `+tagFilter+`
                `, params...).Scan(&total); err != nil {
		return nil, err
	}

	pageParams := append([]any{}, params...)
	pagination := ""
	switch {
	case o.Limit != nil:
		off, err := offsetArg(o.Offset, len(pageParams)+2)
		if err != nil {
			return nil, err
		}
		pagination = fmt.Sprintf("LIMIT $%d OFFSET $%d", len(pageParams)+1, len(pageParams)+2)
		pageParams = append(pageParams, *o.Limit, off)
	case o.Offset != nil && o.Offset.Sign() != 0:
		off, err := offsetArg(o.Offset, len(pageParams)+1)
		if err != nil {
			return nil, err
		}
		pagination = fmt.Sprintf("OFFSET $%d", len(pageParams)+1)
		pageParams = append(pageParams, off)
	}
	rows, err := c.Query(ctx, `
                SELECT `+rowColumns+`,
                       CASE WHEN `+s.backsPageSQL(ctx)+` THEN 1 ELSE 0 END AS is_page
                FROM `+table+` mm
                WHERE bank_id = $1 `+tagFilter+`
                ORDER BY last_refreshed_at DESC, id DESC
                `+pagination+`
                `, pageParams...)
	if err != nil {
		return nil, err
	}
	var list []*Row
	for rows.Next() {
		r, err := scanRow(rows, true)
		if err != nil {
			rows.Close()
			return nil, err
		}
		list = append(list, r)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, err
	}

	page := &Page{Items: make([]Model, len(list))}
	for i, r := range list {
		page.Items[i] = Model{Row: r, Dict: r.Dict(o.Detail)}
		if text, _ := get(page.Items[i].Dict, "content").(string); Written(text) {
			s.TellRead(ctx, rc, bankID, r.ID, text)
		}
	}
	if o.WithStaleness {
		scopes := make([]KeyedScope, len(list))
		for i, r := range list {
			sc, err := r.StaleScope(r.ID)
			if err != nil {
				return nil, err
			}
			scopes[i] = KeyedScope{Key: r.ID, Scope: sc}
		}
		stale, err := s.ComputeAreStale(ctx, c.Conn, bankID, scopes, nil)
		if err != nil {
			return nil, err
		}
		for i := range page.Items {
			v := stale[page.Items[i].Row.ID]
			page.Items[i].IsStale = &v
		}
	}
	if total != nil {
		page.Total = *total
	}
	return page, nil
}

// Get is one model at a detail level, nil when the bank has none with that id; with full detail
// it carries its staleness.
func (s *Service) Get(ctx context.Context, rc *engine.RequestContext, bankID, id, detail string) (*Model, error) {
	ctx, scope, err := s.e.Scoped(ctx, rc, bankID, engine.OwnHook)
	if err == nil {
		err = s.e.AskModelGet(ctx, rc, bankID, id)
	}
	if err != nil {
		return nil, err
	}
	c, err := s.acquire(ctx)
	if err != nil {
		return nil, err
	}
	defer c.Release()
	r, err := scanRow(c.QueryRow(ctx, `
                SELECT `+rowColumns+`,
                       CASE WHEN `+s.backsPageSQL(ctx)+` THEN 1 ELSE 0 END AS is_page
                FROM `+s.table(ctx, "mental_models")+` mm
                WHERE bank_id = $1 AND id = $2
                `, bankID, id), true)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	if !scope.Reads(r.Tags) {
		return nil, nil
	}
	m := &Model{Row: r, Dict: r.Dict(detail)}
	if detail == DetailFull {
		v, err := s.ComputeIsStale(ctx, c.Conn, bankID, r)
		if err != nil {
			return nil, err
		}
		m.IsStale = &v
	}
	text, _ := get(m.Dict, "content").(string)
	s.TellRead(ctx, rc, bankID, id, text)
	return m, nil
}

// LegacyPendingPlaceholder is the body older versions stored on a model before its first refresh.
const LegacyPendingPlaceholder = "Generating content..."

// Written is whether a model has a text of its own: before its first refresh it is empty or has the placeholder of old
// versions.
func Written(content string) bool {
	c := pyfmt.Strip(content)
	return c != "" && c != LegacyPendingPlaceholder
}

// TellRead tells the operation validator that the caller got the text of a model.
func (s *Service) TellRead(ctx context.Context, rc *engine.RequestContext, bankID, id, content string) {
	if s.e.Validator == nil || rc.Internal || engine.IsAuthorized(ctx) {
		return
	}
	n := 0
	if Written(content) {
		n = s.CountTokens(content)
	}
	s.e.Tell(ctx, "mental_model_get", func(v plugin.OperationValidator) error {
		return v.OnMentalModelGetComplete(ctx, &plugin.MentalModelRead{By: engine.Actor(ctx, rc), Bank: bankID, Model: id, OutputTokens: n})
	})
}

// CountTokens is the length of a text as the hooks report it.
func (s *Service) CountTokens(text string) int {
	enc, err := tokenizer.Get(s.e.Config.Static.TokenizerEncoding)
	if err != nil {
		return 0
	}
	return enc.Count(text)
}

// History is the model's history entries, newest first (version snapshots and refresh failures);
// ok is false when the bank has no such model.
func (s *Service) History(ctx context.Context, rc *engine.RequestContext, bankID, id string) ([]*pyjson.OrderedMap, bool, error) {
	ctx, scope, err := s.e.Scoped(ctx, rc, bankID, plugin.GetMentalModelHistory)
	if err != nil {
		return nil, false, err
	}
	c, err := s.acquire(ctx)
	if err != nil {
		return nil, false, err
	}
	defer c.Release()
	var gotID string
	var gotTags []string
	err = c.QueryRow(ctx, "SELECT id, tags FROM "+s.table(ctx, "mental_models")+" WHERE bank_id = $1 AND id = $2", bankID, id).
		Scan(&gotID, &gotTags)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, false, nil
	}
	if err != nil {
		return nil, false, err
	}
	if !scope.Reads(gotTags) {
		return nil, false, nil
	}
	rows, err := c.Query(ctx, `
                SELECT content, changed_at
                FROM `+s.table(ctx, "mental_model_history")+`
                WHERE mental_model_id = $1 AND bank_id = $2
                ORDER BY changed_at DESC, id DESC
                `, id, bankID)
	if err != nil {
		return nil, false, err
	}
	defer rows.Close()
	out := []*pyjson.OrderedMap{}
	for rows.Next() {
		var content string
		var changedAt time.Time
		if err := rows.Scan(&content, &changedAt); err != nil {
			return nil, false, err
		}
		var blob *pyjson.OrderedMap
		if v, err := pyjson.LoadsString(content); err == nil {
			blob, _ = v.(*pyjson.OrderedMap)
		}
		e := pyjson.NewOrderedMap()
		e.Set("previous_content", get(blob, "previous_content"))
		e.Set("previous_reflect_response", get(blob, "previous_reflect_response"))
		e.Set("changed_at", pyfmt.Isoformat(changedAt.UTC()))
		if get(blob, "kind") == HistoryKindFailure {
			e.Set("kind", HistoryKindFailure)
			e.Set("outcome", get(blob, "outcome"))
			e.Set("failure_reason", get(blob, "failure_reason"))
			e.Set("error_message", get(blob, "error_message"))
		}
		out = append(out, e)
	}
	return out, true, rows.Err()
}

// CheckID refuses (as invalid input) a caller-chosen mental model id that cannot name a URL segment.
func CheckID(id string) error {
	if p := banks.IDProblem(id, "Mental model id"); p != "" {
		return &engine.ErrValue{Msg: p}
	}
	return nil
}

// Create is a new model's fields. A nil ID gets "mm-<hex>"; a nil Trigger takes the column default.
type Create struct {
	ID          *string
	Name        string
	SourceQuery string
	Content     string
	Tags        []string
	MaxTokens   *int64
	Trigger     *pyjson.OrderedMap
}

// Create stores a pinned model, creating the bank in the same transaction when it is missing. A
// taken id is a 409.
func (s *Service) Create(ctx context.Context, rc *engine.RequestContext, bankID string, in Create) (*Row, error) {
	if in.ID != nil && *in.ID != "" {
		if err := CheckID(*in.ID); err != nil {
			return nil, err
		}
	}
	ctx, scope, err := s.e.Scoped(ctx, rc, bankID, plugin.CreateMentalModel)
	if err != nil {
		return nil, err
	}
	if err := CheckNewTags(scope, in.Tags, "a mental model"); err != nil {
		return nil, err
	}
	if in.Trigger, err = ScopeTrigger(in.Trigger, scope.Read); err != nil {
		return nil, err
	}
	vec, err := s.EmbeddingVector(ctx, bankID, in.Name, in.Content)
	if err != nil {
		return nil, err
	}
	id := "mm-" + ids.NewHex()
	if in.ID != nil && *in.ID != "" {
		id = *in.ID
	}
	var row *Row
	err = s.banks.WriteInBank(ctx, rc, bankID, func(ctx context.Context, c *tx.Conn) error {
		var err error
		row, err = s.InsertPinned(ctx, c, id, bankID, in.Name, in.SourceQuery, in.Content, vectorLiteral(vec), in.Tags, in.MaxTokens, in.Trigger)
		return err
	})
	var pgErr *pgconn.PgError
	if errors.As(err, &pgErr) && pgErr.Code == "23505" && pgErr.TableName == "mental_models" {
		return nil, &engine.ErrValidation{Status: 409, Reason: fmt.Sprintf("Mental model '%s' already exists in bank '%s'", id, bankID)}
	}
	if err != nil {
		return nil, err
	}
	slog.InfoContext(ctx, fmt.Sprintf("[MENTAL_MODELS] Created pinned mental model '%s' for bank %s", in.Name, bankID))
	return row, nil
}

// InsertPinned inserts a pinned model on the caller's transaction, its content stored as the
// render of its own structure.
func (s *Service) InsertPinned(ctx context.Context, c *tx.Conn, id, bankID, name, sourceQuery, content string, embedding *string,
	tagList []string, maxTokens *int64, trigger *pyjson.OrderedMap) (*Row, error) {
	canon := doc.CanonicalDocument(content)
	structure, err := pyjson.Dumps(canon.Structure.ModelDump(), pyjson.Options{EnsureASCII: true})
	if err != nil {
		return nil, err
	}
	var trig *string
	if trigger != nil && trigger.Len() > 0 {
		t, err := pyjson.Dumps(trigger, pyjson.Options{EnsureASCII: true})
		if err != nil {
			return nil, err
		}
		trig = &t
	}
	if tagList == nil {
		tagList = []string{}
	}
	return scanRow(c.QueryRow(ctx, `
            INSERT INTO `+s.table(ctx, "mental_models")+`
            (id, bank_id, subtype, name, description, source_query, content, embedding, tags, max_tokens,
             trigger, structured_content)
            VALUES ($1, $2, 'pinned', $3::text, ' ', $4, $5, $6, $7, COALESCE($8, 2048),
                    COALESCE($9, '{"refresh_after_consolidation": false}'::jsonb), $10)
            RETURNING `+rowColumns+`
            `, id, bankID, name, sourceQuery, canon.Markdown, embedding, tagList, maxTokens, trig, structure), false)
}

// Update is the fields of a model to change; nil leaves a field. Content without
// StructuredContent is canonicalized. Conn joins the caller's transaction.
type Update struct {
	Name                     *string
	Content                  *string
	SourceQuery              *string
	MaxTokens                *int64
	Tags                     *[]string
	Trigger                  *pyjson.OrderedMap
	ReflectResponse          *pyjson.OrderedMap
	LastRefreshedSourceQuery *string
	RefreshWatermark         *time.Time
	RefreshCompleted         bool
	FullRefreshCompleted     bool
	StructuredContent        *pyjson.OrderedMap
	// RefreshBaseline is set by a refresh only: the stripped content it started from. The update
	// writes only while the stored content is still that text, else it is a *tasks.DeferOperation.
	RefreshBaseline *string
	Conn            *tx.Conn
}

func (s *Service) refuseIfMoved(id string, baseline, content *string) error {
	cur := ""
	if content != nil {
		cur = *content
	}
	if baseline == nil || pyfmt.Strip(cur) == *baseline {
		return nil
	}
	return &tasks.DeferOperation{At: s.e.Clock.Now().UTC(),
		Reason: fmt.Sprintf("mental model %s changed while its refresh ran; rerunning on the new content", id)}
}

func storedTrigger(raw *string) *pyjson.OrderedMap {
	if raw == nil {
		return pyjson.NewOrderedMap()
	}
	v, err := pyjson.LoadsString(*raw)
	if err != nil {
		return pyjson.NewOrderedMap()
	}
	if m, ok := v.(*pyjson.OrderedMap); ok {
		return m
	}
	return pyjson.NewOrderedMap()
}

func (s *Service) useConn(ctx context.Context, c *tx.Conn, fn func(c *tx.Conn) error) error {
	if c != nil {
		return fn(c)
	}
	ac, err := s.acquire(ctx)
	if err != nil {
		return err
	}
	defer ac.Release()
	return fn(ac.Conn)
}

// Update applies u and returns the updated model, nil when the bank has no such model or nothing
// was to change. A name or content change re-embeds "{name} {content}" (again under the row lock
// when the other half moved meanwhile); a content change appends a history snapshot.
func (s *Service) Update(ctx context.Context, rc *engine.RequestContext, bankID, id string, u Update) (*Row, error) {
	ctx, scope, err := s.e.Scoped(ctx, rc, bankID, plugin.UpdateMentalModel)
	if err != nil {
		return nil, err
	}
	trigger := u.Trigger
	if scope.Limited() {
		ok, err := s.writable(ctx, u.Conn, scope, bankID, id)
		if err != nil || !ok {
			return nil, err
		}
		if u.Tags != nil {
			if err := CheckNewTags(scope, *u.Tags, "a mental model"); err != nil {
				return nil, err
			}
		}
		if trigger == nil {
			trigger = pyjson.NewOrderedMap() // so that the scope is recorded below
		}
	}
	content := u.Content
	structured := u.StructuredContent
	if content != nil && structured == nil {
		canon := doc.CanonicalDocument(*content)
		md := canon.Markdown
		content = &md
		structured = canon.Structure.ModelDump()
	}
	table := s.table(ctx, "mental_models")

	documentChanged := u.Name != nil || content != nil
	var curName, curContent *string
	var vec []float64
	if documentChanged || u.RefreshBaseline != nil {
		found := true
		err := s.useConn(ctx, u.Conn, func(c *tx.Conn) error {
			err := c.QueryRow(ctx, "SELECT name, content FROM "+table+" WHERE bank_id = $1 AND id = $2", bankID, id).Scan(&curName, &curContent)
			if errors.Is(err, pgx.ErrNoRows) {
				found = false
				return nil
			}
			return err
		})
		if err != nil {
			return nil, err
		}
		if !found {
			return nil, nil
		}
		if err := s.refuseIfMoved(id, u.RefreshBaseline, curContent); err != nil {
			return nil, err
		}
	}
	if documentChanged {
		if vec, err = s.EmbeddingVector(ctx, bankID, orStr(u.Name, curName), orStr(content, curContent)); err != nil {
			return nil, err
		}
	}

	var out *Row
	err = s.useConn(ctx, u.Conn, func(c *tx.Conn) error {
		body := func(ctx context.Context) error {
			var prevContent *string
			var prevRR any
			if trigger != nil || documentChanged {
				var lTrig, lName, lContent, lRR *string
				var lTags []string
				err := c.QueryRow(ctx, "SELECT trigger, tags, name, content, reflect_response FROM "+table+" "+
					"WHERE bank_id = $1 AND id = $2 FOR UPDATE", bankID, id).Scan(&lTrig, &lTags, &lName, &lContent, &lRR)
				if errors.Is(err, pgx.ErrNoRows) {
					return nil
				}
				if err != nil {
					return err
				}
				if err := s.refuseIfMoved(id, u.RefreshBaseline, lContent); err != nil {
					return err
				}
				if trigger != nil {
					merged, err := MergeTrigger(trigger, storedTrigger(lTrig))
					if err != nil {
						return err
					}
					if trigger, err = ScopeTrigger(merged, scope.Read); err != nil {
						return err
					}
				}
				if content != nil {
					prevContent = lContent
					prevRR = loadJSON(lRR)
				}
				if documentChanged && ((u.Name == nil && !sameStr(lName, curName)) || (content == nil && !sameStr(lContent, curContent))) {
					v, err := s.EmbeddingVector(ctx, bankID, orStr(u.Name, lName), orStr(content, lContent))
					if err != nil {
						return err
					}
					vec = v
				}
			}

			var updates []string
			params := []any{bankID, id}
			set := func(expr string, v any) {
				params = append(params, v)
				updates = append(updates, fmt.Sprintf(expr, len(params)))
			}
			recordHistory := false
			var slim any
			if u.Name != nil {
				set("name = $%d::text", *u.Name)
			}
			if content != nil {
				set("content = $%d", *content)
				if s.e.Config.Static.EnableMentalModelHistory {
					if rr, ok := prevRR.(*pyjson.OrderedMap); ok {
						sl := pyjson.NewOrderedMap()
						if b, ok := rr.Get("based_on"); ok && b != nil {
							sl.Set("based_on", b)
						}
						if t, ok := rr.Get("trace"); ok && t != nil {
							sl.Set("trace", t)
						}
						if sl.Len() > 0 {
							slim = sl
						}
					} else if prevRR != nil {
						return fmt.Errorf("'%s' object has no attribute 'get'", pyTypeName(prevRR))
					}
					recordHistory = true
				}
			}
			if documentChanged {
				set("embedding = $%d", vectorLiteral(vec))
			}
			if content != nil || u.RefreshCompleted {
				updates = append(updates, "last_refreshed_at = NOW()", "last_refresh_failed_at = NULL")
			}
			if u.FullRefreshCompleted {
				updates = append(updates, "last_full_refreshed_at = NOW()")
			}
			if u.RefreshWatermark != nil {
				set("last_memory_seen_at = $%d", *u.RefreshWatermark)
			}
			if u.ReflectResponse != nil {
				j, err := pyjson.Dumps(u.ReflectResponse, pyjson.Options{EnsureASCII: true})
				if err != nil {
					return err
				}
				set("reflect_response = $%d", j)
			}
			if u.SourceQuery != nil {
				set("source_query = $%d", *u.SourceQuery)
			}
			if u.MaxTokens != nil {
				set("max_tokens = $%d", *u.MaxTokens)
			}
			if u.Tags != nil {
				t := *u.Tags
				if t == nil {
					t = []string{}
				}
				set("tags = $%d", t)
			}
			if trigger != nil {
				j, err := pyjson.Dumps(trigger, pyjson.Options{EnsureASCII: true})
				if err != nil {
					return err
				}
				set("trigger = $%d", j)
			}
			if u.LastRefreshedSourceQuery != nil {
				set("last_refreshed_source_query = $%d", *u.LastRefreshedSourceQuery)
			}
			if structured != nil {
				j, err := pyjson.Dumps(structured, pyjson.Options{EnsureASCII: true})
				if err != nil {
					return err
				}
				set("structured_content = $%d", j)
			}
			if len(updates) == 0 {
				return nil
			}
			row, err := scanRow(c.QueryRow(ctx, `
                UPDATE `+table+`
                SET `+joinComma(updates)+`
                WHERE bank_id = $1 AND id = $2
                RETURNING `+rowColumns+`
            `, params...), false)
			if errors.Is(err, pgx.ErrNoRows) {
				return nil
			}
			if err != nil {
				return err
			}
			if recordHistory {
				blob := pyjson.NewOrderedMap()
				blob.Set("previous_content", strOrNil(prevContent))
				blob.Set("previous_reflect_response", slim)
				j, err := pyjson.Dumps(blob, pyjson.Options{EnsureASCII: true})
				if err != nil {
					return err
				}
				if err := s.InsertHistoryRow(ctx, c, bankID, id, j, s.e.Config.Static.MentalModelHistoryMaxEntries, false); err != nil {
					return err
				}
			}
			out = row
			return nil
		}
		if trigger != nil || documentChanged {
			return c.Transaction(ctx, body)
		}
		return body(ctx)
	})
	return out, err
}

// CheckNewTags refuses tags a limited caller may not give a model or page: one they could not then see, or not write.
func CheckNewTags(scope engine.Scope, t []string, what string) error {
	if !scope.Reads(t) {
		return &engine.ErrValidation{Status: 403, Reason: fmt.Sprintf("Tags %s are outside your tag scope",
			pyval.ReprStrings(slices.Sorted(slices.Values(t))))}
	}
	return scope.CheckWrite(t, what)
}

// writable is false for a model a limited caller does not see, and a 403 for one the caller only sees.
func (s *Service) writable(ctx context.Context, conn *tx.Conn, scope engine.Scope, bankID, id string) (bool, error) {
	if !scope.Limited() {
		return true, nil
	}
	var t []string
	err := s.useConn(ctx, conn, func(c *tx.Conn) error {
		return c.QueryRow(ctx, "SELECT tags FROM "+s.table(ctx, "mental_models")+" WHERE bank_id = $1 AND id = $2", bankID, id).Scan(&t)
	})
	if errors.Is(err, pgx.ErrNoRows) || err == nil && !scope.Reads(t) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	return true, scope.CheckWrite(t, "mental model '"+id+"'")
}

func orStr(a, b *string) string {
	if a != nil {
		return *a
	}
	if b != nil {
		return *b
	}
	return ""
}

func sameStr(a, b *string) bool {
	if a == nil || b == nil {
		return a == b
	}
	return *a == *b
}

func joinComma(xs []string) string {
	out := ""
	for i, x := range xs {
		if i > 0 {
			out += ", "
		}
		out += x
	}
	return out
}

// InsertHistoryRow inserts one history row and trims that row's kind (failures or versions) to
// the newest maxEntries; maxEntries <= 0 keeps every row.
func (s *Service) InsertHistoryRow(ctx context.Context, c *tx.Conn, bankID, id, contentJSON string, maxEntries int, isFailure bool) error {
	table := s.table(ctx, "mental_model_history")
	if _, err := c.Exec(ctx, `
            INSERT INTO `+table+` (mental_model_id, bank_id, content, changed_at)
            VALUES ($1, $2, $3::jsonb, now())
            `, id, bankID, contentJSON); err != nil {
		return err
	}
	if maxEntries <= 0 {
		return nil
	}
	kind := "(content->>'kind' IS NULL OR content->>'kind' <> '" + HistoryKindFailure + "')"
	if isFailure {
		kind = "content->>'kind' = '" + HistoryKindFailure + "'"
	}
	_, err := c.Exec(ctx, `
                DELETE FROM `+table+`
                WHERE mental_model_id = $1 AND bank_id = $2
                  AND `+kind+`
                  AND id NOT IN (
                      SELECT id FROM `+table+`
                      WHERE mental_model_id = $1 AND bank_id = $2
                        AND `+kind+`
                      ORDER BY changed_at DESC, id DESC
                      LIMIT $3
                  )
                `, id, bankID, maxEntries)
	return err
}

// Clear empties a model's content and structure so the next refresh runs in full, re-embedding
// it from its name alone; nil when the bank has no such model.
func (s *Service) Clear(ctx context.Context, rc *engine.RequestContext, bankID, id string) (*Row, error) {
	ctx, scope, err := s.e.Scoped(ctx, rc, bankID, plugin.ClearMentalModel)
	if err != nil {
		return nil, err
	}
	if ok, err := s.writable(ctx, nil, scope, bankID, id); err != nil || !ok {
		return nil, err
	}
	table := s.table(ctx, "mental_models")
	var name *string
	var tagList []string
	found := true
	err = s.useConn(ctx, nil, func(c *tx.Conn) error {
		err := c.QueryRow(ctx, "SELECT name, tags FROM "+table+" WHERE bank_id = $1 AND id = $2", bankID, id).Scan(&name, &tagList)
		if errors.Is(err, pgx.ErrNoRows) {
			found = false
			return nil
		}
		return err
	})
	if err != nil || !found {
		return nil, err
	}
	vec, err := s.EmbeddingVector(ctx, bankID, orStr(name, nil), "")
	if err != nil {
		return nil, err
	}
	var out *Row
	err = s.useConn(ctx, nil, func(c *tx.Conn) error {
		row, err := scanRow(c.QueryRow(ctx, `
                UPDATE `+table+`
                SET content = '',
                    structured_content = NULL,
                    last_refreshed_source_query = NULL,
                    last_refresh_failed_at = NULL,
                    embedding = $3
                WHERE bank_id = $1 AND id = $2
                RETURNING `+rowColumns+`
                `, bankID, id, vectorLiteral(vec)), false)
		if errors.Is(err, pgx.ErrNoRows) {
			return nil
		}
		out = row
		return err
	})
	return out, err
}

// Delete removes a model and reports whether one was there.
func (s *Service) Delete(ctx context.Context, rc *engine.RequestContext, bankID, id string) (bool, error) {
	ctx, scope, err := s.e.Scoped(ctx, rc, bankID, plugin.DeleteMentalModel)
	if err != nil {
		return false, err
	}
	if ok, err := s.writable(ctx, nil, scope, bankID, id); err != nil || !ok {
		return false, err
	}
	c, err := s.acquire(ctx)
	if err != nil {
		return false, err
	}
	defer c.Release()
	tag, err := c.Exec(ctx, "DELETE FROM "+s.table(ctx, "mental_models")+" WHERE bank_id = $1 AND id = $2 ", bankID, id)
	if err != nil {
		return false, err
	}
	return tag.String() == "DELETE 1", nil
}

// StaleScope is the row's staleness scope under key (nil: never refreshed).
func (r *Row) StaleScope(key string) (*StaleScope, error) {
	var trig any
	if r.Trigger != nil {
		trig = *r.Trigger
	}
	return MentalModelStaleScope(key, r.Tags, trig, r.LastMemorySeenAt, r.LastRefreshedAt)
}

// Watermark is the scope as the store's staleness question.
func (sc *StaleScope) Watermark() pgstore.ScopeWatermark {
	return pgstore.ScopeWatermark{Key: sc.Key, Since: sc.Since, FactTypes: sc.FactTypes, Tags: sc.Tags,
		TagsMatch: tags.Match(sc.TagsMatch), TagGroups: sc.TagGroups}
}

// CitedFactIDs are the memory ids a stored reflect_response's based_on cites, first occurrence
// order; malformed entries are skipped.
func CitedFactIDs(reflectResponse any) []string {
	rr, _ := reflectResponse.(*pyjson.OrderedMap)
	basedOn, _ := get(rr, "based_on").(*pyjson.OrderedMap)
	if basedOn == nil {
		return nil
	}
	var out []string
	seen := map[string]bool{}
	for factType, facts := range basedOn.All() {
		list, ok := facts.([]any)
		if !ok || (factType != "world" && factType != "experience" && factType != "observation") {
			continue
		}
		for _, f := range list {
			fact, ok := f.(*pyjson.OrderedMap)
			if !ok {
				continue
			}
			idv, _ := fact.Get("id")
			if !truthy(idv) {
				continue
			}
			sid, ok := idv.(string)
			if !ok {
				sid = fmt.Sprint(idv)
			}
			if !seen[sid] {
				seen[sid] = true
				out = append(out, sid)
			}
		}
	}
	return out
}

// ComputeIsStale is whether a memory in the model's scope was written after its watermark, or
// its grounding cites a memory that no longer exists; a never-refreshed model is stale.
func (s *Service) ComputeIsStale(ctx context.Context, c *tx.Conn, bankID string, r *Row) (bool, error) {
	sc, err := r.StaleScope("")
	if err != nil {
		return false, err
	}
	if sc == nil {
		return true, nil
	}
	return s.store.MentalModelIsStale(ctx, c, bankID, sc.Watermark(), CitedFactIDs(loadJSON(r.ReflectResponse)))
}

// KeyedScope is one model's staleness scope (nil: never refreshed) under its answer key.
type KeyedScope struct {
	Key   string
	Scope *StaleScope
}

// ComputeAreStale is ComputeIsStale for a set, without the grounding check: a nil scope is stale,
// a scope at or past the bank watermark is fresh, the rest are asked in one batch. A non-nil
// watermark must be live; nil reads it.
func (s *Service) ComputeAreStale(ctx context.Context, c *tx.Conn, bankID string, scopes []KeyedScope, watermark *time.Time) (map[string]bool, error) {
	answers := map[string]bool{}
	if watermark == nil {
		for _, ks := range scopes {
			if ks.Scope != nil {
				var err error
				if watermark, err = s.store.LatestMemoryWriteAt(ctx, c, bankID); err != nil {
					return nil, err
				}
				break
			}
		}
	}
	var pending []pgstore.ScopeWatermark
	for _, ks := range scopes {
		if ks.Scope == nil {
			answers[ks.Key] = true
			continue
		}
		since := ks.Scope.Since
		if !pgstore.WatermarkMayPostdate(&since, watermark) {
			answers[ks.Key] = false
			continue
		}
		w := ks.Scope.Watermark()
		w.Key = ks.Key
		pending = append(pending, w)
	}
	if len(pending) > 0 {
		got, err := s.store.AnyMemoryUpdatedSinceBatch(ctx, c, bankID, pending)
		if err != nil {
			return nil, err
		}
		for k, v := range got {
			answers[k] = v
		}
	}
	return answers, nil
}

// AutomaticRefreshPaused is whether the model's last refresh failed after its last success.
func (s *Service) AutomaticRefreshPaused(ctx context.Context, c *tx.Conn, bankID, id string) (bool, error) {
	var one int
	err := c.QueryRow(ctx, "SELECT 1 FROM "+s.table(ctx, "mental_models")+" WHERE bank_id = $1 AND id = $2 AND "+RefreshPausedSQL,
		bankID, id).Scan(&one)
	if errors.Is(err, pgx.ErrNoRows) {
		return false, nil
	}
	return err == nil, err
}
