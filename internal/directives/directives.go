// Package directives stores a bank's directives: hard rules reflect injects into its prompts,
// either bank-wide (untagged) or scoped to the tags of an operation.
package directives

import (
	"context"
	"fmt"
	"log/slog"
	"math/big"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/nkopylov/hindsight-go-port/internal/banks"
	"github.com/nkopylov/hindsight-go-port/internal/db/pool"
	"github.com/nkopylov/hindsight-go-port/internal/db/tx"
	"github.com/nkopylov/hindsight-go-port/internal/engine"
	"github.com/nkopylov/hindsight-go-port/internal/operations"
	"github.com/nkopylov/hindsight-go-port/internal/tags"
	"github.com/nkopylov/hindsight-go-port/plugin"
)

// The bounds of the INT priority column.
const (
	PriorityMin = -(1 << 31)
	PriorityMax = 1<<31 - 1
)

// Directive is one stored directive.
type Directive struct {
	ID        string
	BankID    string
	Name      string
	Content   string
	Priority  int
	IsActive  bool
	Tags      []string
	CreatedAt *time.Time
	UpdatedAt *time.Time
}

// Page is one page of a list and the number of directives the filter matches.
type Page struct {
	Items []Directive
	Total int64
}

// ListOptions filters and pages List. Untagged directives pass every tag filter; with neither
// Tags nor Groups, IsolationMode keeps only the untagged ones. A nil Limit returns every match.
type ListOptions struct {
	Tags          []string
	Match         tags.Match
	Groups        []tags.Group
	ActiveOnly    bool
	Limit         *int64
	Offset        *big.Int
	IsolationMode bool
}

// Create is a new directive's fields.
type Create struct {
	Name     string
	Content  string
	Priority int64
	IsActive bool
	Tags     []string
}

// Update changes the non-nil fields; Tags nil leaves the tags, a non-nil empty slice clears them.
type Update struct {
	Name     *string
	Content  *string
	Priority *int64
	IsActive *bool
	Tags     *[]string
}

// Service runs the directive operations over the engine's pool.
type Service struct {
	e     *engine.Engine
	banks *banks.Service
}

func New(e *engine.Engine, b *banks.Service) *Service {
	return &Service{e: e, banks: b}
}

const columns = "id, bank_id, name, content, priority, is_active, tags, created_at, updated_at"

// CheckPriority refuses (as invalid input) a priority the INT column cannot hold.
func CheckPriority(p int64) error {
	if p < PriorityMin || p > PriorityMax {
		return &engine.ErrValue{Msg: fmt.Sprintf("Invalid priority: %d is outside %d..%d", p, PriorityMin, PriorityMax)}
	}
	return nil
}

func parseID(id string) (string, error) {
	u, ok := operations.ParseUUID(id)
	if !ok {
		return "", &engine.ErrValue{Msg: fmt.Sprintf("Invalid directive_id: '%s' is not a valid UUID", id)}
	}
	return u.String(), nil
}

func (s *Service) acquire(ctx context.Context) (*pool.Conn, error) {
	return s.e.Pool.AcquireWithRetry(ctx, time.Duration(s.e.Config.Static.DBPoolSlowAcquireThresholdSeconds*float64(time.Second)))
}

func (s *Service) table(ctx context.Context) string { return s.e.Names.Table(ctx, "directives") }

func scanDirective(row pgx.Row) (*Directive, error) {
	var d Directive
	var id uuid.UUID
	var priority int32
	if err := row.Scan(&id, &d.BankID, &d.Name, &d.Content, &priority, &d.IsActive, &d.Tags, &d.CreatedAt, &d.UpdatedAt); err != nil {
		return nil, err
	}
	d.ID, d.Priority = id.String(), int(priority)
	if d.Tags == nil {
		d.Tags = []string{}
	}
	return &d, nil
}

// scopedClause strips the leading "AND " of a tag clause and wraps it so untagged directives
// still pass.
func scopedClause(sql string) string {
	return fmt.Sprintf("((tags IS NULL OR tags = '{}') OR (%s))", strings.Replace(sql, "AND ", "", 1))
}

// List is a page of the bank's directives, highest priority first, then newest, then by id.
func (s *Service) List(ctx context.Context, rc *engine.RequestContext, bankID string, o ListOptions) (*Page, error) {
	ctx, scope, err := s.e.Scoped(ctx, rc, bankID, plugin.ListDirectives)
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

	// Untagged directives still apply, as without a limit.
	if len(o.Tags) > 0 || len(o.Groups) > 0 || !o.IsolationMode {
		o.Groups = scope.Narrow(o.Groups)
	}
	filters := []string{"bank_id = $1"}
	params := []any{bankID}
	paramIdx := 2
	if o.ActiveOnly {
		filters = append(filters, "is_active = TRUE")
	}
	if len(o.Tags) > 0 {
		built, err := tags.WhereClause(o.Tags, paramIdx, "", o.Match)
		if err != nil {
			return nil, err
		}
		paramIdx = built.Next
		if built.SQL != "" {
			filters = append(filters, scopedClause(built.SQL))
			params = append(params, built.Params...)
		}
	}
	if len(o.Groups) > 0 {
		built, err := tags.GroupsWhereClause(o.Groups, paramIdx, "")
		if err != nil {
			return nil, err
		}
		paramIdx = built.Next
		if built.SQL != "" {
			filters = append(filters, scopedClause(built.SQL))
			params = append(params, built.Params...)
		}
	}
	if len(o.Tags) == 0 && len(o.Groups) == 0 && o.IsolationMode {
		filters = append(filters, "(tags IS NULL OR tags = '{}')")
	}
	where := strings.Join(filters, " AND ")
	table := s.table(ctx)

	var total *int64
	if err := c.QueryRow(ctx, `
                SELECT COUNT(*)
                FROM `+table+`
                WHERE `+where+`
                `, params...).Scan(&total); err != nil {
		return nil, err
	}

	pagination := ""
	switch {
	case o.Limit != nil:
		off, err := offsetArg(o.Offset, paramIdx+1)
		if err != nil {
			return nil, err
		}
		pagination = fmt.Sprintf("LIMIT $%d OFFSET $%d", paramIdx, paramIdx+1)
		params = append(params, *o.Limit, off)
	case o.Offset != nil && o.Offset.Sign() != 0:
		off, err := offsetArg(o.Offset, paramIdx)
		if err != nil {
			return nil, err
		}
		pagination = fmt.Sprintf("OFFSET $%d", paramIdx)
		params = append(params, off)
	}
	rows, err := c.Query(ctx, `
                SELECT `+columns+`
                FROM `+table+`
                WHERE `+where+`
                ORDER BY priority DESC, created_at DESC, id DESC
                `+pagination+`
                `, params...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	page := &Page{Items: []Directive{}}
	for rows.Next() {
		d, err := scanDirective(rows)
		if err != nil {
			return nil, err
		}
		page.Items = append(page.Items, *d)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	if total != nil {
		page.Total = *total
	}
	return page, nil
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

// Get is one directive, or nil when the bank has none with that id. An id that is not a UUID is
// invalid input.
func (s *Service) Get(ctx context.Context, rc *engine.RequestContext, bankID, directiveID string) (*Directive, error) {
	id, err := parseID(directiveID)
	if err != nil {
		return nil, err
	}
	ctx, scope, err := s.e.Scoped(ctx, rc, bankID, plugin.GetDirective)
	if err != nil {
		return nil, err
	}
	c, err := s.acquire(ctx)
	if err != nil {
		return nil, err
	}
	defer c.Release()
	d, err := scanDirective(c.QueryRow(ctx, `
                SELECT `+columns+`
                FROM `+s.table(ctx)+`
                WHERE bank_id = $1 AND id = $2
                `, bankID, id))
	if err == pgx.ErrNoRows {
		return nil, nil
	}
	if err == nil && !visible(scope, d.Tags) {
		return nil, nil
	}
	return d, err
}

// Create stores a new directive, creating the bank in the same transaction when it is missing.
func (s *Service) Create(ctx context.Context, rc *engine.RequestContext, bankID string, in Create) (*Directive, error) {
	if err := CheckPriority(in.Priority); err != nil {
		return nil, err
	}
	ctx, scope, err := s.e.Scoped(ctx, rc, bankID, plugin.CreateDirective)
	if err != nil {
		return nil, err
	}
	if err := scope.CheckWrite(in.Tags, "a directive"); err != nil {
		return nil, err
	}
	tagList := in.Tags
	if tagList == nil {
		tagList = []string{}
	}
	var d *Directive
	err = s.banks.WriteInBank(ctx, rc, bankID, func(ctx context.Context, c *tx.Conn) error {
		var err error
		d, err = scanDirective(c.QueryRow(ctx, `
                        INSERT INTO `+s.table(ctx)+`
                        (bank_id, name, content, priority, is_active, tags)
                        VALUES ($1, $2, $3, $4, $5, $6)
                        RETURNING `+columns+`
                        `, bankID, in.Name, in.Content, in.Priority, in.IsActive, tagList))
		return err
	})
	if err != nil {
		return nil, err
	}
	slog.InfoContext(ctx, fmt.Sprintf("[DIRECTIVES] Created directive '%s' for bank %s", in.Name, bankID))
	return d, nil
}

// Update changes the given fields and stamps updated_at; nil when the bank has no such directive.
func (s *Service) Update(ctx context.Context, rc *engine.RequestContext, bankID, directiveID string, u Update) (*Directive, error) {
	if u.Priority != nil {
		if err := CheckPriority(*u.Priority); err != nil {
			return nil, err
		}
	}
	id, err := parseID(directiveID)
	if err != nil {
		return nil, err
	}
	ctx, scope, err := s.e.Scoped(ctx, rc, bankID, plugin.UpdateDirective)
	if err != nil {
		return nil, err
	}
	if u.Tags != nil {
		if err := scope.CheckWrite(*u.Tags, "a directive"); err != nil {
			return nil, err
		}
	}
	updates := []string{"updated_at = now()"}
	var params []any
	paramIdx := 1
	set := func(col string, v any) {
		updates = append(updates, fmt.Sprintf("%s = $%d", col, paramIdx))
		params = append(params, v)
		paramIdx++
	}
	if u.Name != nil {
		set("name", *u.Name)
	}
	if u.Content != nil {
		set("content", *u.Content)
	}
	if u.Priority != nil {
		set("priority", *u.Priority)
	}
	if u.IsActive != nil {
		set("is_active", *u.IsActive)
	}
	if u.Tags != nil {
		t := *u.Tags
		if t == nil {
			t = []string{}
		}
		set("tags", t)
	}
	params = append(params, bankID, id)

	c, err := s.acquire(ctx)
	if err != nil {
		return nil, err
	}
	defer c.Release()
	if ok, err := s.writable(ctx, c.Conn, scope, bankID, id); err != nil || !ok {
		return nil, err
	}
	d, err := scanDirective(c.QueryRow(ctx, fmt.Sprintf(`
                UPDATE %s
                SET %s
                WHERE bank_id = $%d AND id = $%d
                RETURNING `+columns+`
                `, s.table(ctx), strings.Join(updates, ", "), paramIdx, paramIdx+1), params...))
	if err == pgx.ErrNoRows {
		return nil, nil
	}
	return d, err
}

// Delete removes a directive and reports whether one was there.
func (s *Service) Delete(ctx context.Context, rc *engine.RequestContext, bankID, directiveID string) (bool, error) {
	id, err := parseID(directiveID)
	if err != nil {
		return false, err
	}
	ctx, scope, err := s.e.Scoped(ctx, rc, bankID, plugin.DeleteDirective)
	if err != nil {
		return false, err
	}
	c, err := s.acquire(ctx)
	if err != nil {
		return false, err
	}
	defer c.Release()
	if ok, err := s.writable(ctx, c.Conn, scope, bankID, id); err != nil || !ok {
		return false, err
	}
	tag, err := c.Exec(ctx, "DELETE FROM "+s.table(ctx)+" WHERE bank_id = $1 AND id = $2", bankID, id)
	if err != nil {
		return false, err
	}
	return tag.String() == "DELETE 1", nil
}

// visible is whether the caller sees a directive: an untagged one applies to everybody.
func visible(scope engine.Scope, t []string) bool { return len(t) == 0 || scope.Reads(t) }

// writable is false for a directive the caller does not see, and a 403 for one the caller only sees.
func (s *Service) writable(ctx context.Context, c *tx.Conn, scope engine.Scope, bankID, id string) (bool, error) {
	if !scope.Limited() {
		return true, nil
	}
	var t []string
	err := c.QueryRow(ctx, "SELECT tags FROM "+s.table(ctx)+" WHERE bank_id = $1 AND id = $2", bankID, id).Scan(&t)
	if err == pgx.ErrNoRows || err == nil && !visible(scope, t) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	return true, scope.CheckWrite(t, "directive '"+id+"'")
}
