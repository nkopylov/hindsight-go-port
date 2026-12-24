package admin

import (
	"context"
	"fmt"
	"io"
	"slices"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/nkopylov/hindsight-go-port/internal/attachments"
	"github.com/nkopylov/hindsight-go-port/internal/db/fq"
	dbschema "github.com/nkopylov/hindsight-go-port/internal/db/schema"
	"github.com/nkopylov/hindsight-go-port/internal/db/tx"
	"github.com/nkopylov/hindsight-go-port/internal/filestore"
	"github.com/nkopylov/hindsight-go-port/internal/store/pg"
)

// RepairOptions configures RepairBanks.
type RepairOptions struct {
	Schemas     []string
	Bank        string // "" is every bank
	DryRun      bool
	Attachments bool // also delete attachments their document does not reference
	// Bucket has the files of the attachments; nil means the database has them.
	Bucket *filestore.Bucket
	// FilesLost accepts attachments without bytes in the database.
	FilesLost bool
	// MinRows is HINDSIGHT_API_VECTOR_INDEX_MIN_ROWS.
	MinRows     int
	Now         time.Time
	Out, ErrOut io.Writer
}

// RepairCounts are the figures of one schema or of the whole run.
type RepairCounts struct {
	Banks              int
	Indexes            dbschema.BankIndexResult
	OrphanObservations int
	Attachments        int64
}

func (r *RepairCounts) add(o *RepairCounts) {
	r.Banks += o.Banks
	r.addIndexes(&o.Indexes)
	r.OrphanObservations += o.OrphanObservations
	r.Attachments += o.Attachments
}

func (r *RepairCounts) addIndexes(o *dbschema.BankIndexResult) {
	r.Indexes.AlreadyPresent += o.AlreadyPresent
	r.Indexes.Created += o.Created
	r.Indexes.Dropped += o.Dropped
	r.Indexes.ToCreate += o.ToCreate
	r.Indexes.WouldDrop += o.WouldDrop
	r.Indexes.Failed += o.Failed
	r.Indexes.FailedIndexes = append(r.Indexes.FailedIndexes, o.FailedIndexes...)
}

// Tail is the part of a report line after the index counts of the schema.
func (r *RepairCounts) Tail(o RepairOptions) string {
	removed, rebuilt := "removed", "rebuilt"
	if o.DryRun {
		removed, rebuilt = "to remove (dry-run)", "to rebuild (dry-run)"
	}
	// Only VectorChord has observation keyword indexes to rebuild.
	s := fmt.Sprintf("%d to-create (dry-run), %d to-drop (dry-run), %d failed, %d orphan observation(s) %s, 0 observation keyword index(es) %s",
		r.Indexes.ToCreate, r.Indexes.WouldDrop, r.Indexes.Failed, r.OrphanObservations, removed, rebuilt)
	if o.Attachments {
		s += fmt.Sprintf(", %d unreferenced attachment(s) %s", r.Attachments, removed)
	}
	return s
}

// RepairSweep is what RepairBanks did. A schema that failed partway counts its finished banks and
// is in Skipped too.
type RepairSweep struct {
	RepairCounts
	Skipped []string
}

// RepairBanks makes the per-bank vector indexes of each schema what they should be and removes
// observations that cite a memory that no longer exists. conn must not be in a transaction.
func RepairBanks(ctx context.Context, conn *pgx.Conn, o RepairOptions) (*RepairSweep, error) {
	c := tx.New(conn, 0)
	sweep := &RepairSweep{}
	for i, schema := range o.Schemas {
		counts, total, err := repairSchema(ctx, c, schema, o)
		sweep.add(counts)
		if ctx.Err() != nil {
			return sweep, ctx.Err()
		}
		if err != nil {
			done := ""
			if counts.Banks > 0 {
				done = fmt.Sprintf(", %d of %d bank(s) done", counts.Banks, total)
			}
			_, _ = fmt.Fprintf(o.ErrOut, "  schema '%s': skipped (%v)%s\n", schema, err, done)
			sweep.Skipped = append(sweep.Skipped, schema)
			if conn.IsClosed() {
				if rest := o.Schemas[i+1:]; len(rest) > 0 {
					_, _ = fmt.Fprintf(o.ErrOut, "  stopping: the shared connection is gone, so %d further schema(s) were not attempted.\n", len(rest))
					sweep.Skipped = append(sweep.Skipped, rest...)
				}
				break
			}
			continue
		}
		if o.Bank == "" {
			orphans, err := dbschema.DropOrphanedBankIndexes(ctx, c, schema, o.DryRun)
			if ctx.Err() != nil {
				return sweep, ctx.Err()
			}
			if err != nil {
				_, _ = fmt.Fprintf(o.ErrOut, "  schema '%s': banks repaired, but orphan collection failed (%v)\n", schema, err)
			} else if len(orphans) > 0 {
				what := "dropped"
				if o.DryRun {
					what = "to drop (dry-run)"
				}
				_, _ = fmt.Fprintf(o.Out, "  schema '%s': %d orphaned index(es) %s (no matching bank)\n", schema, len(orphans), what)
			}
		}
		_, _ = fmt.Fprintf(o.Out, "  schema '%s': %d bank(s) scanned, %d present, %d created, %d dropped, %s\n", schema, counts.Banks,
			counts.Indexes.AlreadyPresent, counts.Indexes.Created, counts.Indexes.Dropped, counts.Tail(o))
	}
	return sweep, nil
}

func repairSchema(ctx context.Context, c *tx.Conn, schema string, o RepairOptions) (done *RepairCounts, total int, err error) {
	done = &RepairCounts{}
	banks := []string{o.Bank}
	if o.Bank == "" {
		if banks, err = bankIDs(ctx, c, schema); err != nil {
			return done, 0, err
		}
	}
	if o.Attachments && !o.FilesLost && o.Bucket == nil {
		if err := refuseAttachmentsElsewhere(ctx, c, schema, o.Bank); err != nil {
			return done, len(banks), err
		}
	}
	for _, bank := range banks {
		res, err := dbschema.ReconcileBankVectorIndexes(ctx, c, schema, bank, "embedding", o.MinRows, o.DryRun)
		if res != nil {
			done.addIndexes(res)
		}
		if err != nil {
			return done, len(banks), err
		}
		n, err := sweepOrphanObservations(ctx, c, schema, bank, o.DryRun)
		if err != nil {
			return done, len(banks), err
		}
		done.OrphanObservations += n
		if o.Attachments {
			n, err := attachments.Reclaim(ctx, c, o.Bucket, schema, bank, time.Time{}, o.Now.Add(-attachments.ReclaimGrace), o.DryRun)
			done.Attachments += n
			if err != nil {
				return done, len(banks), err
			}
		}
		done.Banks++
	}
	return done, len(banks), nil
}

func bankIDs(ctx context.Context, c *tx.Conn, schema string) ([]string, error) {
	return queryStrings(ctx, c, "SELECT bank_id FROM "+storeTable(schema, "banks")+" ORDER BY bank_id")
}

// sweepOrphanObservations hands the sources that observations of the bank cite but that no longer
// exist to the sweep a live delete runs, and returns how many observations went (dryRun: would go).
func sweepOrphanObservations(ctx context.Context, c *tx.Conn, schema, bankID string, dryRun bool) (int, error) {
	mu := storeTable(schema, "memory_units")
	rows, err := c.Query(ctx, `
        SELECT o.id, array_agg(src) AS missing
        FROM `+mu+` o CROSS JOIN LATERAL unnest(o.source_memory_ids) AS src
        WHERE o.bank_id = $1 AND o.fact_type = 'observation'
          AND NOT EXISTS (SELECT 1 FROM `+mu+` s WHERE s.id = src AND s.bank_id = $1)
        GROUP BY o.id
        `, bankID)
	if err != nil {
		return 0, err
	}
	defer rows.Close()
	n := 0
	var missing []uuid.UUID
	for rows.Next() {
		var id uuid.UUID
		var ids []uuid.UUID
		if err := rows.Scan(&id, &ids); err != nil {
			return 0, err
		}
		n++
		missing = append(missing, ids...)
	}
	if err := rows.Err(); err != nil || n == 0 || dryRun {
		return n, err
	}
	slices.SortFunc(missing, func(a, b uuid.UUID) int { return slices.Compare(a[:], b[:]) })
	missing = slices.Compact(missing)
	store := pg.New(fq.Names{Configured: schema})
	deleted := 0
	err = c.Transaction(ctx, func(ctx context.Context) error {
		deleted, err = store.DeleteStaleObservationsForMemories(ctx, c, bankID, missing, nil)
		return err
	})
	return deleted, err
}

func queryStrings(ctx context.Context, c *tx.Conn, sql string, args ...any) ([]string, error) {
	rows, err := c.Query(ctx, sql, args...)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowTo[string])
}
