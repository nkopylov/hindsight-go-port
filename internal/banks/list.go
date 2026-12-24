package banks

import (
	"context"
	"github.com/nkopylov/hindsight-go-port/internal/db/like"
	"slices"
	"strings"
	"time"

	"github.com/nkopylov/hindsight-go-port/internal/engine"
	"github.com/nkopylov/hindsight-go-port/internal/pyfmt"
	"github.com/nkopylov/hindsight-go-port/internal/store/pg"
	"github.com/nkopylov/hindsight-go-port/plugin"
)

// ListItem is one bank of a bank list. Times are isoformat strings, nil when unknown.
type ListItem struct {
	BankID         string
	Name           *string
	Disposition    Disposition
	Mission        string
	CreatedAt      *string
	UpdatedAt      *string
	FactCount      int64
	LastDocumentAt *string
	LastWriteAt    *string
	DisplayAlias   *string
	MatchedAliases []string
}

// List is one page of banks and the number matching before paging.
type List struct {
	Banks         []ListItem
	Total         int
	Limit, Offset int
}

var unixEpoch = time.Unix(0, 0).UTC()

func isoPtr(t *time.Time) *string {
	if t == nil {
		return nil
	}
	s := pyfmt.Isoformat(*t)
	return &s
}

func timeVal(v any) *time.Time {
	if t, ok := v.(time.Time); ok {
		return &t
	}
	return nil
}

// aliasesExplaining is the aliases worth reporting for a search hit: none when the bank's own id
// or name already contains the search text.
func aliasesExplaining(bankID string, name *string, search string, matched map[string][]string) []string {
	if search == "" {
		return []string{}
	}
	needle := pyfmt.Upper(search)
	n := ""
	if name != nil {
		n = *name
	}
	if strings.Contains(pyfmt.Upper(bankID), needle) || strings.Contains(pyfmt.Upper(n), needle) {
		return []string{}
	}
	if m := matched[bankID]; m != nil {
		return m
	}
	return []string{}
}

// rankedBanks is every memory bank matching search (id, name or alias, case-insensitive), most
// recently written first: by the newest document or fact write, else creation, ties by bank_id.
func (s *Service) rankedBanks(ctx context.Context, search string) ([]ListItem, error) {
	where := "WHERE b.kind = 'memory'"
	var params []any
	if search != "" {
		where = "WHERE b.kind = 'memory' AND (UPPER(b.bank_id) LIKE UPPER($1) ESCAPE '!' OR UPPER(COALESCE(b.name, '')) LIKE UPPER($2) ESCAPE '!' " +
			"OR EXISTS (SELECT 1 FROM " + s.e.Names.Table(ctx, "bank_aliases") + " a " +
			"WHERE a.bank_id = b.bank_id AND UPPER(a.alias) LIKE UPPER($3) ESCAPE '!'))"
		pat := "%" + like.Escape(search) + "%"
		params = []any{pat, pat, pat}
	}
	c, err := s.acquire(ctx)
	if err != nil {
		return nil, err
	}
	defer c.Release()
	rows, err := s.store.ListBankRows(ctx, c.Conn, where, params...)
	if err != nil {
		return nil, err
	}
	matched := map[string][]string{}
	if search != "" {
		ar, err := c.Query(ctx, "SELECT bank_id, alias FROM "+s.e.Names.Table(ctx, "bank_aliases")+" "+
			"WHERE UPPER(alias) LIKE UPPER($1) ESCAPE '!' ORDER BY alias", "%"+like.Escape(search)+"%")
		if err != nil {
			return nil, err
		}
		for ar.Next() {
			var bankID, alias string
			if err := ar.Scan(&bankID, &alias); err != nil {
				ar.Close()
				return nil, err
			}
			matched[bankID] = append(matched[bankID], alias)
		}
		ar.Close()
		if err := ar.Err(); err != nil {
			return nil, err
		}
	}
	items := make([]ListItem, 0, len(rows))
	keys := make([]time.Time, 0, len(rows))
	for _, r := range rows {
		item, key, err := listItem(r)
		if err != nil {
			return nil, err
		}
		item.MatchedAliases = aliasesExplaining(item.BankID, item.Name, search, matched)
		items = append(items, item)
		keys = append(keys, key)
	}
	idx := make([]int, len(items))
	for i := range idx {
		idx[i] = i
	}
	slices.SortStableFunc(idx, func(a, b int) int { return keys[b].Compare(keys[a]) })
	out := make([]ListItem, len(items))
	for i, j := range idx {
		out[i] = items[j]
	}
	return out, nil
}

func listItem(r pg.Record) (ListItem, time.Time, error) {
	item := ListItem{BankID: r.Get("bank_id").(string), FactCount: 0}
	if n, ok := r.Get("name").(string); ok {
		item.Name = &n
	}
	text, _ := r.Get("disposition").(string)
	d, err := parseDisposition(text)
	if err != nil {
		return ListItem{}, time.Time{}, err
	}
	item.Disposition = d
	if m, ok := r.Get("mission").(string); ok {
		item.Mission = m
	}
	created, updated := timeVal(r.Get("created_at")), timeVal(r.Get("updated_at"))
	lastDoc := timeVal(r.Get("last_document_at"))
	var lastWrite *time.Time
	for _, t := range []*time.Time{timeVal(r.Get("last_document_write_at")), timeVal(r.Get("last_fact_at"))} {
		if t != nil && (lastWrite == nil || t.After(*lastWrite)) {
			lastWrite = t
		}
	}
	item.CreatedAt, item.UpdatedAt = isoPtr(created), isoPtr(updated)
	item.LastDocumentAt, item.LastWriteAt = isoPtr(lastDoc), isoPtr(lastWrite)
	key := unixEpoch
	switch {
	case lastWrite != nil:
		key = *lastWrite
	case created != nil:
		key = *created
	}
	return item, key, nil
}

// visible are the banks that the operation validator lets the caller see.
func (s *Service) visible(ctx context.Context, rc *engine.RequestContext, all []ListItem) ([]ListItem, error) {
	if s.e.Validator == nil {
		return all, nil
	}
	ids := make([]string, len(all))
	for i, b := range all {
		ids[i] = b.BankID
	}
	var keep []string
	err := s.e.Ask(ctx, "filter_bank_list", func(v plugin.OperationValidator) (err error) {
		keep, err = v.FilterBankList(ctx, engine.Actor(ctx, rc), ids)
		return err
	})
	if err != nil {
		return nil, err
	}
	out := []ListItem{}
	for _, b := range all {
		if slices.Contains(keep, b.BankID) {
			out = append(out, b)
		}
	}
	return out, nil
}

// ListBanks is one page of memory banks, most recently written first, with their fact counts,
// display alias and config-overlaid disposition and mission.
func (s *Service) ListBanks(ctx context.Context, rc *engine.RequestContext, search *string, limit, offset int) (*List, error) {
	ctx, _, err := s.e.Scoped(ctx, rc, "", engine.NoBank)
	if err != nil {
		return nil, err
	}
	limit, offset = max(limit, 0), max(offset, 0)
	q := ""
	if search != nil {
		q = *search
	}
	var page []ListItem
	var total int
	if q == "" && offset+limit <= 0 && s.e.Validator == nil {
		if total, err = s.countBanks(ctx); err != nil {
			return nil, err
		}
		page = []ListItem{}
	} else {
		all, err := s.rankedBanks(ctx, q)
		if err != nil {
			return nil, err
		}
		if all, err = s.visible(ctx, rc, all); err != nil {
			return nil, err
		}
		total = len(all)
		lo := min(offset, len(all))
		page = all[lo:min(lo+limit, len(all))]
	}
	if err := s.applyFactCounts(ctx, page); err != nil {
		return nil, err
	}
	bankIDs := make([]string, len(page))
	for i := range page {
		bankIDs[i] = page[i].BankID
	}
	configs, err := s.e.Resolver.BankConfigs(ctx, bankIDs)
	if err != nil {
		return nil, asEngineError(err)
	}
	display, err := s.primaryAliases(ctx, bankIDs)
	if err != nil {
		return nil, err
	}
	for i := range page {
		b := &page[i]
		if a, ok := display[b.BankID]; ok {
			b.DisplayAlias = &a
		}
		b.Disposition, b.Mission = overlay(b.Disposition, b.Mission, configs[b.BankID])
	}
	return &List{Banks: page, Total: total, Limit: limit, Offset: offset}, nil
}

func (s *Service) countBanks(ctx context.Context) (int, error) {
	c, err := s.acquire(ctx)
	if err != nil {
		return 0, err
	}
	defer c.Release()
	var n int64
	err = c.QueryRow(ctx, "SELECT COUNT(*) AS n FROM "+s.e.Names.Table(ctx, "banks")+" WHERE kind = 'memory'").Scan(&n)
	return int(n), err
}

func (s *Service) applyFactCounts(ctx context.Context, page []ListItem) error {
	if len(page) == 0 {
		return nil
	}
	ids := make([]string, len(page))
	for i := range page {
		ids[i] = page[i].BankID
	}
	c, err := s.acquire(ctx)
	if err != nil {
		return err
	}
	counts, err := s.store.BankFactCounts(ctx, c.Conn, ids)
	c.Release()
	if err != nil {
		return err
	}
	for i := range page {
		page[i].FactCount = counts[page[i].BankID]
	}
	return nil
}
