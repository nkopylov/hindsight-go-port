package pg

import (
	"context"
	"strconv"
	"strings"

	"github.com/nkopylov/hindsight-go-port/internal/db/tx"
	"github.com/nkopylov/hindsight-go-port/internal/tags"
)

// ScanAllPage is the page a full memories scan reads at a time.
const ScanAllPage = 1000

// ScanAllMemories is every memory of the bank of factTypes (all when empty) that the tag filter
// lets through, in (created_at, id) order, read in pages of ScanAllPage rows. f.Groups must be
// resolved.
func (s *Store) ScanAllMemories(ctx context.Context, c *tx.Conn, bankID string, factTypes []string, f TagFilter) ([]Record, error) {
	var out []Record
	offset := 0
	for {
		where := []string{"bank_id = $1"}
		params := []any{bankID}
		if len(factTypes) > 0 {
			params = append(params, factTypes)
			where = append(where, "fact_type = ANY($"+strconv.Itoa(len(params))+")")
		}
		tagsClause, err := tags.WhereClauseSimple(f.Tags, len(params)+1, "", f.Match)
		if err != nil {
			return nil, err
		}
		if len(f.Tags) > 0 {
			params = append(params, f.Tags)
		}
		groups, err := tags.GroupsWhereClause(f.Groups, len(params)+1, "")
		if err != nil {
			return nil, err
		}
		params = append(params, groups.Params...)
		params = append(params, ScanAllPage, offset)
		rows, err := c.Query(ctx, `
        SELECT `+storedMemoryColumns+`
        FROM `+s.Table(ctx, "memory_units")+`
        WHERE `+strings.Join(where, " AND ")+` `+tagsClause+` `+groups.SQL+`
        ORDER BY created_at, id
        LIMIT $`+strconv.Itoa(len(params)-1)+` OFFSET $`+strconv.Itoa(len(params))+`
        `, params...)
		if err != nil {
			return nil, err
		}
		recs, err := CollectRecords(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, recs...)
		if len(recs) < ScanAllPage {
			return out, nil
		}
		offset += len(recs)
	}
}
