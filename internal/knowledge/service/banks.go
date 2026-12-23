package service

import (
	"context"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/nkopylov/hindsight-go-port/internal/banks"
	"github.com/nkopylov/hindsight-go-port/internal/clock"
	"github.com/nkopylov/hindsight-go-port/internal/db/tx"
	"github.com/nkopylov/hindsight-go-port/internal/engine"
	"github.com/nkopylov/hindsight-go-port/internal/ids"
	"github.com/nkopylov/hindsight-go-port/internal/knowledge/kb"
	"github.com/nkopylov/hindsight-go-port/internal/pyjson"
)

// deleteWait is how long a bank delete waits on documents a running ingest still holds before the
// cascade of the banks row takes what is left.
var deleteWait = 60 * time.Second

// BankInfo is a knowledge bank with its counters.
type BankInfo struct {
	BankID    string
	CreatedAt *time.Time
	Stats     kb.BankStats
}

// BankPage is one page of banks; Total counts every match.
type BankPage struct {
	Banks []BankInfo
	Total int
}

// Config is a bank's ingest settings as it splits files with them, and which of them it overrides.
type Config struct {
	BankID    string
	Settings  kb.Settings
	Overrides Overrides
}

// CreateBank creates the bank, or answers the one that exists.
func (s *Service) CreateBank(ctx context.Context, rc *engine.RequestContext, bankID string) (*BankInfo, error) {
	ctx, err := s.ready(ctx, rc)
	if err != nil {
		return nil, err
	}
	kind, err := s.Banks.Kind(ctx, bankID)
	if err != nil {
		return nil, err
	}
	if kind != nil && *kind == "memory" {
		return nil, refuse(409, "'%s' is already a memory bank", bankID)
	}
	if kind == nil {
		if err := banks.ValidateNewBankID(bankID); err != nil {
			return nil, err
		}
		if err := s.insertBank(ctx, bankID); err != nil {
			return nil, err
		}
	}
	if err := s.Store.BankCreated(ctx, bankID); err != nil {
		return nil, err
	}
	return s.getBank(ctx, bankID)
}

func (s *Service) insertBank(ctx context.Context, bankID string) error {
	d := banks.DefaultDisposition
	disposition := pyjson.NewOrderedMap()
	disposition.Set("skepticism", int64(d.Skepticism))
	disposition.Set("literalism", int64(d.Literalism))
	disposition.Set("empathy", int64(d.Empathy))
	text, err := pyjson.Dumps(disposition, pyjson.Options{EnsureASCII: true})
	if err != nil {
		return err
	}
	c, err := s.acquire(ctx)
	if err != nil {
		return err
	}
	defer c.Release()
	return c.Transaction(ctx, func(ctx context.Context) error {
		if err := s.Banks.RefuseAliasAsBankID(ctx, c.Conn, bankID); err != nil {
			return err
		}
		_, err := c.Exec(ctx, `
                    INSERT INTO `+s.table(ctx, "banks")+` (bank_id, name, disposition, mission, internal_id, kind)
                    VALUES ($1, $2, $3::jsonb, '', $4, $5)
                    ON CONFLICT (bank_id) DO NOTHING
                    `, bankID, bankID, text, ids.NewUUID().String(), kindKnowledge)
		return err
	})
}

// ListBanks is newest first; q matches part of the bank id, case-insensitively.
func (s *Service) ListBanks(ctx context.Context, rc *engine.RequestContext, limit, offset int, q *string) (*BankPage, error) {
	ctx, err := s.ready(ctx, rc)
	if err != nil {
		return nil, err
	}
	if q != nil && *q == "" {
		q = nil
	}
	page, err := s.listBankRows(ctx, max(limit, 0), max(offset, 0), q)
	if err != nil {
		return nil, err
	}
	bankIDs := make([]string, len(page.Banks))
	for i, b := range page.Banks {
		bankIDs[i] = b.BankID
	}
	stats, err := s.Store.BankStats(ctx, bankIDs)
	if err != nil {
		return nil, err
	}
	for i := range page.Banks {
		page.Banks[i].Stats = stats[page.Banks[i].BankID]
	}
	return page, nil
}

func (s *Service) listBankRows(ctx context.Context, limit, offset int, q *string) (*BankPage, error) {
	c, err := s.acquire(ctx)
	if err != nil {
		return nil, err
	}
	defer c.Release()
	from := " FROM " + s.table(ctx, "banks") + " WHERE kind = $1 AND ($2::text IS NULL OR strpos(lower(bank_id), lower($2)) > 0)"
	rows, err := c.Query(ctx, "SELECT bank_id, created_at, count(*) OVER () AS total"+from+
		" ORDER BY created_at DESC, bank_id LIMIT $3 OFFSET $4", kindKnowledge, q, limit, offset)
	if err != nil {
		return nil, err
	}
	page := &BankPage{}
	for rows.Next() {
		var b BankInfo
		if err := rows.Scan(&b.BankID, &b.CreatedAt, &page.Total); err != nil {
			rows.Close()
			return nil, err
		}
		page.Banks = append(page.Banks, b)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, err
	}
	if len(page.Banks) == 0 {
		err = c.QueryRow(ctx, "SELECT count(*)"+from, kindKnowledge, q).Scan(&page.Total)
	}
	return page, err
}

// GetBank is the bank with its counters.
func (s *Service) GetBank(ctx context.Context, rc *engine.RequestContext, bankID string) (*BankInfo, error) {
	ctx, err := s.ready(ctx, rc)
	if err != nil {
		return nil, err
	}
	return s.getBank(ctx, bankID)
}

func (s *Service) getBank(ctx context.Context, bankID string) (*BankInfo, error) {
	info := &BankInfo{}
	err := s.queryRow(ctx, "SELECT bank_id, created_at FROM "+s.table(ctx, "banks")+" WHERE bank_id = $1 AND kind = $2",
		[]any{bankID, kindKnowledge}, &info.BankID, &info.CreatedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, bankNotFound(bankID)
	}
	if err != nil {
		return nil, err
	}
	stats, err := s.Store.BankStats(ctx, []string{bankID})
	if err != nil {
		return nil, err
	}
	info.Stats = stats[bankID]
	return info, nil
}

func (s *Service) queryRow(ctx context.Context, sql string, args []any, dest ...any) error {
	c, err := s.acquire(ctx)
	if err != nil {
		return err
	}
	defer c.Release()
	return c.QueryRow(ctx, sql, args...).Scan(dest...)
}

// DeleteBank cancels the bank's queued ingests, deletes its documents a batch per transaction, then its row
// and files.
func (s *Service) DeleteBank(ctx context.Context, rc *engine.RequestContext, bankID string) error {
	ctx, err := s.openBankWithoutVectors(ctx, rc, bankID)
	if err != nil {
		return err
	}
	if err := s.cancelOperations(ctx, bankID); err != nil {
		return err
	}
	if err := s.deleteDocumentsInBatches(ctx, bankID); err != nil {
		return err
	}
	if _, err := s.Banks.DeleteKnowledgeBank(ctx, rc, bankID); err != nil {
		return err
	}
	if err := s.Store.BankDeleted(ctx, bankID); err != nil {
		return err
	}
	_, err = s.Files.DeletePrefix(ctx, s.storagePrefix(ctx, bankID))
	return err
}

func (s *Service) cancelOperations(ctx context.Context, bankID string) error {
	c, err := s.acquire(ctx)
	if err != nil {
		return err
	}
	defer c.Release()
	_, err = c.Exec(ctx, "UPDATE "+s.table(ctx, "async_operations")+" SET status = 'cancelled', updated_at = now() "+
		"WHERE bank_id = $1 AND status IN ('pending', 'processing')", bankID)
	return err
}

func (s *Service) deleteDocumentsInBatches(ctx context.Context, bankID string) error {
	for start := clock.MonoNow(); clock.Since(start) < deleteWait; {
		n, err := s.Store.DeleteSomeDocuments(ctx, bankID, deleteBatchDocuments)
		if err != nil {
			return err
		}
		if n > 0 {
			continue
		}
		left, err := s.Store.ListDocuments(ctx, bankID, kb.DocumentFilter{Limit: 1})
		if err != nil {
			return err
		}
		if len(left.Documents) == 0 {
			return nil
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(time.Second):
		}
	}
	return nil
}

func (s *Service) readStoredConfig(ctx context.Context, bankID string) (string, error) {
	var raw *string
	err := s.queryRow(ctx, "SELECT config::text FROM "+s.table(ctx, "banks")+" WHERE bank_id = $1 AND kind = $2",
		[]any{bankID, kindKnowledge}, &raw)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", nil
	}
	return deref(raw), err
}

func (s *Service) overrides(ctx context.Context, bankID string) (Overrides, error) {
	raw, err := s.storedConfig(ctx, bankID)
	if err != nil {
		return Overrides{}, err
	}
	return s.BankConfig.Stored(raw)
}

func (s *Service) bankSettings(ctx context.Context, bankID string) (kb.Settings, error) {
	o, err := s.overrides(ctx, bankID)
	if err != nil {
		return kb.Settings{}, err
	}
	return s.BankConfig.Resolve(o), nil
}

func (s *Service) configOf(bankID string, o Overrides) *Config {
	return &Config{BankID: bankID, Settings: s.BankConfig.Resolve(o), Overrides: o}
}

// GetConfig is the bank's ingest settings.
func (s *Service) GetConfig(ctx context.Context, rc *engine.RequestContext, bankID string) (*Config, error) {
	ctx, err := s.openBank(ctx, rc, bankID)
	if err != nil {
		return nil, err
	}
	o, err := s.overrides(ctx, bankID)
	if err != nil {
		return nil, err
	}
	return s.configOf(bankID, o), nil
}

// UpdateConfig merges updates into the bank's overrides (null clears one) with the bank row locked.
func (s *Service) UpdateConfig(ctx context.Context, rc *engine.RequestContext, bankID string, updates *pyjson.OrderedMap) (*Config, error) {
	ctx, err := s.openBank(ctx, rc, bankID)
	if err != nil {
		return nil, err
	}
	c, err := s.acquire(ctx)
	if err != nil {
		return nil, err
	}
	defer c.Release()
	var merged Overrides
	err = c.Transaction(ctx, func(ctx context.Context) error {
		var raw *string
		err := c.QueryRow(ctx, "SELECT config::text FROM "+s.table(ctx, "banks")+" WHERE bank_id = $1 AND kind = $2 FOR UPDATE",
			bankID, kindKnowledge).Scan(&raw)
		if err != nil && !errors.Is(err, pgx.ErrNoRows) {
			return err
		}
		current, err := s.BankConfig.Stored(deref(raw))
		if err == nil {
			merged, err = s.BankConfig.Validate(current, updates)
		}
		if err != nil {
			if IsValueError(err) {
				return refuse(400, "%s", err)
			}
			return err
		}
		return s.writeOverrides(ctx, c.Conn, bankID, merged)
	})
	if err != nil {
		return nil, err
	}
	return s.configOf(bankID, merged), nil
}

// ResetConfig drops the bank's overrides.
func (s *Service) ResetConfig(ctx context.Context, rc *engine.RequestContext, bankID string) (*Config, error) {
	ctx, err := s.openBank(ctx, rc, bankID)
	if err != nil {
		return nil, err
	}
	c, err := s.acquire(ctx)
	if err != nil {
		return nil, err
	}
	defer c.Release()
	if err := s.writeOverrides(ctx, c.Conn, bankID, Overrides{}); err != nil {
		return nil, err
	}
	return s.configOf(bankID, Overrides{}), nil
}

type storedSetting struct {
	key   string
	value any
}

// stored lists every setting a bank may override, by its key in banks.config; a nil value is not overridden.
func (o Overrides) stored() []storedSetting {
	number := func(p *int) any {
		if p == nil {
			return nil
		}
		return int64(*p)
	}
	var bands, disabled any
	if o.PDFBands != nil {
		bands = *o.PDFBands
	}
	if o.DisabledMediaTypes != nil {
		list := []any{}
		for _, t := range *o.DisabledMediaTypes {
			list = append(list, string(t))
		}
		disabled = list
	}
	return []storedSetting{
		{"kb_text_passage_tokens", number(o.TextPassageTokens)}, {"kb_pdf_page_pixels", number(o.PDFPagePixels)},
		{"kb_pdf_bands", bands}, {"kb_image_tokens", number(o.ImageTokens)},
		{"kb_audio_window_seconds", number(o.AudioWindowSeconds)}, {"kb_video_window_seconds", number(o.VideoWindowSeconds)},
		{"kb_media_overlap_seconds", number(o.MediaOverlapSeconds)}, {"kb_max_media_seconds", number(o.MaxMediaSeconds)},
		{"kb_max_pdf_pages", number(o.MaxPDFPages)}, {"kb_disabled_media_types", disabled},
	}
}

// writeOverrides replaces this bank's knowledge keys only: the rest of the column stays.
func (s *Service) writeOverrides(ctx context.Context, c *tx.Conn, bankID string, o Overrides) error {
	keys, set := []string{}, pyjson.NewOrderedMap()
	for _, f := range o.stored() {
		keys = append(keys, f.key)
		if f.value != nil {
			set.Set(f.key, f.value)
		}
	}
	text, err := pyjson.Dumps(set, pyjson.Options{EnsureASCII: true})
	if err != nil {
		return err
	}
	_, err = c.Exec(ctx, `
            UPDATE `+s.table(ctx, "banks")+`
            SET config = (COALESCE(config, '{}'::jsonb) - $1::text[]) || $2::jsonb, updated_at = now()
            WHERE bank_id = $3 AND kind = $4
            `, keys, text, bankID, kindKnowledge)
	return err
}
