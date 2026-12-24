package banktemplate

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"math/big"
	"strings"

	"github.com/nkopylov/hindsight-go-port/internal/banks"
	"github.com/nkopylov/hindsight-go-port/internal/directives"
	"github.com/nkopylov/hindsight-go-port/internal/engine"
	"github.com/nkopylov/hindsight-go-port/internal/httpapi/binding"
	"github.com/nkopylov/hindsight-go-port/internal/mentalmodels"
	"github.com/nkopylov/hindsight-go-port/internal/operations/submit"
	"github.com/nkopylov/hindsight-go-port/internal/pyjson"
	"github.com/nkopylov/hindsight-go-port/internal/pyval"
	"github.com/nkopylov/hindsight-go-port/internal/tags"
	"github.com/nkopylov/hindsight-go-port/plugin"
)

// Service applies and exports templates over the engine's pool.
type Service struct {
	e     *engine.Engine
	banks *banks.Service
	mm    *mentalmodels.Service
	dirs  *directives.Service
}

func New(e *engine.Engine, b *banks.Service, mm *mentalmodels.Service, d *directives.Service) *Service {
	return &Service{e: e, banks: b, mm: mm, dirs: d}
}

// PersistConflictError is a validated config update whose bank disappeared before it was stored.
type PersistConflictError struct{ BankID string }

func (e *PersistConflictError) Error() string {
	return fmt.Sprintf("Bank '%s' changed or was deleted during template import; retry the import.", e.BankID)
}

func persistConflict(bankID string, err error) error {
	var pe *pyval.Exception
	if errors.As(err, &pe) && pe.Class == "ValueError" &&
		pe.Msg == "Cannot update config for bank '"+bankID+"': the bank does not exist" {
		return &PersistConflictError{BankID: bankID}
	}
	return banks.AsEngineError(err)
}

func (s *Service) listMentalModels(ctx context.Context, rc *engine.RequestContext, bankID string) (map[string]*pyjson.OrderedMap, error) {
	page, err := s.mm.List(ctx, rc, bankID, mentalmodels.ListOptions{Detail: mentalmodels.DetailConfig})
	if err != nil {
		return nil, err
	}
	out := make(map[string]*pyjson.OrderedMap, len(page.Items))
	for _, it := range page.Items {
		out[it.Row.ID] = it.Dict
	}
	return out, nil
}

// listDirectiveRows is every directive of the bank, active or not, in the list order.
func (s *Service) listDirectiveRows(ctx context.Context, rc *engine.RequestContext, bankID string) ([]directives.Directive, error) {
	page, err := s.dirs.List(ctx, rc, bankID, directives.ListOptions{Match: tags.Any})
	if err != nil {
		return nil, err
	}
	return page.Items, nil
}

// listDirectives keys the bank's directives by name; a later one of the same name wins.
func (s *Service) listDirectives(ctx context.Context, rc *engine.RequestContext, bankID string) (map[string]*directives.Directive, error) {
	rows, err := s.listDirectiveRows(ctx, rc, bankID)
	if err != nil {
		return nil, err
	}
	out := make(map[string]*directives.Directive, len(rows))
	for i := range rows {
		out[rows[i].Name] = &rows[i]
	}
	return out, nil
}

// Apply imports a client manifest into bankID: the config update is validated (against the
// default template's config when the bank does not exist yet), the bank is created, the config
// persisted, then each mental model and directive created or updated.
func (s *Service) Apply(ctx context.Context, rc *engine.RequestContext, bankID string, m *Manifest) (*ImportResult, error) {
	updates := m.ConfigUpdates()
	hasUpdates := updates != nil && updates.Len() > 0
	ctx, err := s.e.BankWide(ctx, rc, "import a bank template", bankID, plugin.GetBankProfile)
	if err != nil {
		return nil, err
	}
	p, err := s.banks.ProfileIfExists(ctx, bankID)
	if err != nil {
		return nil, err
	}
	have, haveDirs := map[string]bool{}, map[string]bool{}
	if p != nil && len(m.MentalModels) > 0 {
		page, err := s.mm.List(ctx, rc, bankID, mentalmodels.ListOptions{Detail: mentalmodels.DetailMetadata})
		if err != nil {
			return nil, err
		}
		for _, x := range page.Items {
			have[x.Row.ID] = true
		}
	}
	if p != nil && len(m.Directives) > 0 {
		rows, err := s.listDirectiveRows(ctx, rc, bankID)
		if err != nil {
			return nil, err
		}
		for _, d := range rows {
			haveDirs[d.Name] = true
		}
	}
	var persist func() error
	if hasUpdates {
		v, err := s.e.Resolver.ValidateForBank(ctx, bankID, updates, p != nil)
		if err != nil {
			return nil, banks.AsEngineError(err)
		}
		persist = func() error { return s.e.Resolver.Persist(ctx, bankID, v) }
	}
	asked, err := s.ask(ctx, rc, bankID, m, hasUpdates, p != nil, have, haveDirs)
	if err != nil {
		return nil, err
	}
	if len(m.MentalModels) > 0 && s.e.Config.Static.LLMProvider == "none" {
		return nil, submit.LLMNotAvailableError{}
	}
	if _, err := s.banks.EnsureBankExists(ctx, rc, bankID, nil); err != nil {
		return nil, err
	}
	caller := ctx
	ctx = engine.Authorized(ctx)
	var existingMM map[string]*pyjson.OrderedMap
	if len(m.MentalModels) > 0 {
		if existingMM, err = s.listMentalModels(ctx, rc, bankID); err != nil {
			return nil, err
		}
	}
	var existingDirs map[string]*directives.Directive
	if len(m.Directives) > 0 {
		if existingDirs, err = s.listDirectives(ctx, rc, bankID); err != nil {
			return nil, err
		}
	}
	// A model or directive that appeared or went away in the meantime needs an answer of its own.
	for _, x := range m.MentalModels {
		if err := asked.one(caller, s.e, rc, bankID, modelWrite(existingMM[x.ID] != nil), x.ID); err != nil {
			return nil, err
		}
	}
	for _, x := range m.Directives {
		if err := asked.one(caller, s.e, rc, bankID, directiveWrite(existingDirs[x.Name] != nil), x.Name); err != nil {
			return nil, err
		}
	}
	if persist != nil {
		if err := persist(); err != nil {
			return nil, persistConflict(bankID, err)
		}
	}
	return s.applyResources(ctx, rc, bankID, m, existingMM, existingDirs, hasUpdates)
}

type write struct {
	op     plugin.BankWrite
	target string
}

type askedWrites map[write]bool

// one asks about a write unless that was done.
func (a askedWrites) one(ctx context.Context, e *engine.Engine, rc *engine.RequestContext, bankID string, op plugin.BankWrite, target string) error {
	w := write{op, target}
	if a[w] {
		return nil
	}
	a[w] = true
	return e.AskBank(ctx, rc, bankID, op)
}

func modelWrite(exists bool) plugin.BankWrite {
	if exists {
		return plugin.UpdateMentalModel
	}
	return plugin.CreateMentalModel
}

func directiveWrite(exists bool) plugin.BankWrite {
	if exists {
		return plugin.UpdateDirective
	}
	return plugin.CreateDirective
}

// ask asks the operation validator about everything the manifest writes, before the bank is created. What a new bank
// gets from the default template is asked about both ways, because applying that template may fail.
func (s *Service) ask(ctx context.Context, rc *engine.RequestContext, bankID string, m *Manifest, config, bankExists bool, have, haveDirs map[string]bool) (askedWrites, error) {
	asked := askedWrites{}
	if s.e.Validator == nil {
		return asked, nil
	}
	both, bothDirs := map[string]bool{}, map[string]bool{}
	if !bankExists {
		if d, err := s.DefaultManifest(); err == nil && d != nil {
			for _, x := range d.MentalModels {
				both[x.ID] = true
			}
			for _, x := range d.Directives {
				bothDirs[x.Name] = true
			}
		}
	}
	var writes []write
	if config {
		writes = append(writes, write{op: plugin.UpdateBankConfig})
	}
	for _, x := range m.MentalModels {
		if both[x.ID] {
			writes = append(writes, write{plugin.UpdateMentalModel, x.ID})
		}
		writes = append(writes, write{modelWrite(have[x.ID]), x.ID})
	}
	for _, x := range m.Directives {
		if bothDirs[x.Name] {
			writes = append(writes, write{plugin.UpdateDirective, x.Name})
		}
		writes = append(writes, write{directiveWrite(haveDirs[x.Name]), x.Name})
	}
	for _, w := range writes {
		if err := asked.one(ctx, s.e, rc, bankID, w.op, w.target); err != nil {
			return nil, err
		}
	}
	for _, x := range m.MentalModels {
		if err := s.e.AskModelRefresh(ctx, rc, bankID, x.ID); err != nil {
			return nil, err
		}
		if err := s.e.AskModelGet(ctx, rc, bankID, x.ID); err != nil {
			return nil, err
		}
	}
	return asked, nil
}

func (s *Service) applyResources(ctx context.Context, rc *engine.RequestContext, bankID string, m *Manifest,
	existingMM map[string]*pyjson.OrderedMap, existingDirs map[string]*directives.Directive, configApplied bool) (*ImportResult, error) {
	res := &ImportResult{BankID: bankID, ConfigApplied: configApplied}
	for _, mm := range m.MentalModels {
		var tagList []string
		if len(mm.Tags) > 0 {
			tagList = mm.Tags
		}
		maxTokens := mm.MaxTokens
		id := mm.ID
		if stored, ok := existingMM[mm.ID]; ok {
			if mentalModelMatches(stored, &mm) {
				continue
			}
			u := mentalmodels.Update{Name: &mm.Name, SourceQuery: &mm.SourceQuery, MaxTokens: &maxTokens, Trigger: mm.TriggerDump}
			if tagList != nil {
				u.Tags = &tagList
			}
			if _, err := s.mm.Update(ctx, rc, bankID, mm.ID, u); err != nil {
				return nil, err
			}
			r, err := submit.RefreshMentalModel(ctx, s.e, rc, bankID, mm.ID, submit.RefreshOptions{})
			if err != nil {
				return nil, err
			}
			res.OperationIDs = append(res.OperationIDs, r.OperationID)
			res.MentalModelsUpdated = append(res.MentalModelsUpdated, mm.ID)
			continue
		}
		row, err := s.mm.Create(ctx, rc, bankID, mentalmodels.Create{ID: &id, Name: mm.Name, SourceQuery: mm.SourceQuery,
			Tags: tagList, MaxTokens: &maxTokens, Trigger: mm.TriggerDump})
		if err != nil {
			return nil, err
		}
		r, err := submit.RefreshMentalModel(ctx, s.e, rc, bankID, row.ID, submit.RefreshOptions{})
		if err != nil {
			return nil, err
		}
		res.OperationIDs = append(res.OperationIDs, r.OperationID)
		res.MentalModelsCreated = append(res.MentalModelsCreated, mm.ID)
	}
	for _, d := range m.Directives {
		var tagList []string
		if len(d.Tags) > 0 {
			tagList = d.Tags
		}
		if stored, ok := existingDirs[d.Name]; ok {
			if directiveMatches(stored, &d) {
				continue
			}
			u := directives.Update{Name: &d.Name, Content: &d.Content, Priority: &d.Priority, IsActive: &d.IsActive}
			if tagList != nil {
				u.Tags = &tagList
			}
			if _, err := s.dirs.Update(ctx, rc, bankID, stored.ID, u); err != nil {
				return nil, err
			}
			res.DirectivesUpdated = append(res.DirectivesUpdated, d.Name)
			continue
		}
		if _, err := s.dirs.Create(ctx, rc, bankID, directives.Create{Name: d.Name, Content: d.Content, Priority: d.Priority,
			IsActive: d.IsActive, Tags: tagList}); err != nil {
			return nil, err
		}
		res.DirectivesCreated = append(res.DirectivesCreated, d.Name)
	}
	return res, nil
}

// mentalModelMatches reports whether re-applying mm would leave the stored model as it is: empty
// manifest tags never count as a difference, and a stored trigger that no longer validates does.
func mentalModelMatches(stored *pyjson.OrderedMap, mm *MentalModel) bool {
	raw, _ := stored.Get("trigger")
	if !pyval.Truthy(raw) {
		raw = pyjson.NewOrderedMap()
	}
	ts, err := triggerSchema()
	if err != nil {
		return false
	}
	v, err := binding.Validate(ts, raw)
	if err != nil {
		return false
	}
	name, _ := stored.Get("name")
	sq, _ := stored.Get("source_query")
	mt, _ := stored.Get("max_tokens")
	if name != mm.Name || sq != mm.SourceQuery || !pyEqual(mt, mm.MaxTokens) {
		return false
	}
	if len(mm.Tags) > 0 {
		st, _ := stored.Get("tags")
		if !sameSet(strList(st), mm.Tags) {
			return false
		}
	}
	return pyEqual(v.(*binding.Model).Dump(), mm.TriggerDump)
}

func directiveMatches(stored *directives.Directive, d *Directive) bool {
	return stored.Content == d.Content && int64(stored.Priority) == d.Priority && stored.IsActive == d.IsActive &&
		(len(d.Tags) == 0 || sameSet(stored.Tags, d.Tags))
}

func triggerSchema() (*binding.Schema, error) {
	s, err := modelSchema("BankTemplateMentalModel")
	if err != nil {
		return nil, err
	}
	t := fieldSchema(s, "trigger")
	if t == nil {
		return nil, errors.New("banktemplate: no trigger field")
	}
	return t, nil
}

func sameSet(a, b []string) bool {
	in := func(x []string) map[string]bool {
		m := make(map[string]bool, len(x))
		for _, s := range x {
			m[s] = true
		}
		return m
	}
	ma, mb := in(a), in(b)
	if len(ma) != len(mb) {
		return false
	}
	for k := range ma {
		if !mb[k] {
			return false
		}
	}
	return true
}

func number(v any) (*big.Float, bool) {
	switch x := v.(type) {
	case bool:
		if x {
			return big.NewFloat(1), true
		}
		return big.NewFloat(0), true
	case int64:
		return new(big.Float).SetInt64(x), true
	case int:
		return new(big.Float).SetInt64(int64(x)), true
	case *big.Int:
		return new(big.Float).SetInt(x), true
	case float64:
		if x != x {
			return nil, false
		}
		return big.NewFloat(x), true
	}
	return nil, false
}

// pyEqual is Python's == on JSON-like values: numbers (bools included) compare by value, dicts
// ignore key order.
func pyEqual(a, b any) bool {
	if na, ok := number(a); ok {
		nb, ok := number(b)
		return ok && na.Cmp(nb) == 0
	}
	switch x := a.(type) {
	case nil:
		return b == nil
	case string:
		y, ok := b.(string)
		return ok && x == y
	case []any:
		y, ok := b.([]any)
		if !ok || len(x) != len(y) {
			return false
		}
		for i := range x {
			if !pyEqual(x[i], y[i]) {
				return false
			}
		}
		return true
	case *pyjson.OrderedMap:
		y, ok := b.(*pyjson.OrderedMap)
		if !ok || x.Len() != y.Len() {
			return false
		}
		for k, v := range x.All() {
			w, ok := y.Get(k)
			if !ok || !pyEqual(v, w) {
				return false
			}
		}
		return true
	}
	return false
}

// DefaultManifest is the configured default bank template, nil when none is set (or it is {}).
// A refused template is a *SchemaError, or a ValueError with the semantic errors.
func (s *Service) DefaultManifest() (*Manifest, error) {
	raw := s.e.Config.Static.DefaultBankTemplate
	if len(raw) == 0 {
		return nil, nil
	}
	v, err := pyjson.Loads(raw)
	if err != nil {
		return nil, err
	}
	if !pyval.Truthy(v) {
		return nil, nil
	}
	m, err := Parse(v)
	if err != nil {
		return nil, err
	}
	if errs := Validate(m); len(errs) > 0 {
		return nil, pyval.ValueError(strings.Join(errs, "; "))
	}
	return m, nil
}

// DefaultConfigUpdates is the default template's config, the base a config update of a bank
// that does not exist yet is validated on; nil when there is none or it does not validate.
func (s *Service) DefaultConfigUpdates() *pyjson.OrderedMap {
	m, err := s.DefaultManifest()
	if err != nil || m == nil {
		return nil
	}
	return m.ConfigUpdates()
}

// ApplyDefault applies the default template to a bank that was just created: its config, then its
// mental models and directives. Every failure is logged and swallowed.
func (s *Service) ApplyDefault(ctx context.Context, rc *engine.RequestContext, bankID string) {
	m, err := s.DefaultManifest()
	var se *SchemaError
	switch {
	case errors.As(err, &se):
		slog.ErrorContext(ctx, "HINDSIGHT_API_DEFAULT_BANK_TEMPLATE failed schema validation "+
			fmt.Sprintf("and will be ignored for bank '%s': %s", bankID, strings.Join(se.Errors, "; ")))
		return
	case err != nil:
		slog.ErrorContext(ctx, "HINDSIGHT_API_DEFAULT_BANK_TEMPLATE failed semantic validation "+
			fmt.Sprintf("and will be ignored for bank '%s': %s", bankID, err.Error()))
		return
	case m == nil:
		return
	}
	if err := s.applyDefault(ctx, rc, bankID, m); err != nil {
		slog.ErrorContext(ctx, fmt.Sprintf("Failed to apply HINDSIGHT_API_DEFAULT_BANK_TEMPLATE to bank '%s': %s", bankID, err.Error()))
		return
	}
	slog.InfoContext(ctx, fmt.Sprintf("Applied HINDSIGHT_API_DEFAULT_BANK_TEMPLATE to newly-created bank '%s'", bankID))
}

func (s *Service) applyDefault(ctx context.Context, rc *engine.RequestContext, bankID string, m *Manifest) error {
	if updates := m.ConfigUpdates(); updates != nil && updates.Len() > 0 {
		v, err := s.e.Resolver.Validate(ctx, bankID, updates, nil)
		if err != nil {
			return err
		}
		if err := s.e.Resolver.Persist(ctx, bankID, v); err != nil {
			return err
		}
	}
	var existingMM map[string]*pyjson.OrderedMap
	var err error
	if len(m.MentalModels) > 0 {
		if existingMM, err = s.listMentalModels(ctx, rc, bankID); err != nil {
			return err
		}
	}
	var existingDirs map[string]*directives.Directive
	if len(m.Directives) > 0 {
		if existingDirs, err = s.listDirectives(ctx, rc, bankID); err != nil {
			return err
		}
	}
	_, err = s.applyResources(ctx, rc, bankID, m, existingMM, existingDirs, false)
	return err
}

// Install makes the engine apply the default template to every bank it creates, and validate a
// config update for a bank that does not exist yet on top of the default template's config.
func (s *Service) Install() {
	s.e.DefaultBankTemplate = s.ApplyDefault
	s.e.Resolver.DefaultTemplateUpdates = s.DefaultConfigUpdates
}
