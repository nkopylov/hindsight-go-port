package banktemplate

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"sort"
	"strings"

	"github.com/nkopylov/hindsight-go-port/internal/engine"
	"github.com/nkopylov/hindsight-go-port/internal/httpapi/binding"
	"github.com/nkopylov/hindsight-go-port/internal/mentalmodels"
	"github.com/nkopylov/hindsight-go-port/internal/pyjson"
	"github.com/nkopylov/hindsight-go-port/internal/pyval"
	"github.com/nkopylov/hindsight-go-port/plugin"
)

// ConfigFromOverrides is the exportable config of a bank's stored overrides: the template's
// fields, dropping (with a warning) every field the template model refuses; nil when none is left.
func ConfigFromOverrides(overrides *pyjson.OrderedMap) (*binding.Model, error) {
	s, err := modelSchema("BankTemplateConfig")
	if err != nil {
		return nil, err
	}
	fields := map[string]bool{}
	for f := s; f != nil; f = f.Schema {
		if f.Type == "model-fields" {
			for _, fd := range f.Fields {
				fields[fd.Name] = true
			}
			break
		}
	}
	filtered := pyjson.NewOrderedMap()
	for k, v := range overrides.All() {
		if fields[k] {
			filtered.Set(k, v)
		}
	}
	for filtered.Len() > 0 {
		out, err := binding.Validate(s, filtered)
		if err == nil {
			return out.(*binding.Model), nil
		}
		var ve *binding.ValidationError
		if !errors.As(err, &ve) {
			return nil, err
		}
		invalid := map[string]bool{}
		for _, d := range ve.Errors {
			if len(d.Loc) > 0 {
				k := fmt.Sprint(d.Loc[0])
				if _, ok := filtered.Get(k); ok {
					invalid[k] = true
				}
			}
		}
		if len(invalid) == 0 {
			return nil, err
		}
		names := make([]string, 0, len(invalid))
		for k := range invalid {
			names = append(names, k)
		}
		sort.Strings(names)
		slog.Warn("Bank template export: dropping stored config field(s) the template model rejects: " + strings.Join(names, ", "))
		next := pyjson.NewOrderedMap()
		for k, v := range filtered.All() {
			if !invalid[k] {
				next.Set(k, v)
			}
		}
		filtered = next
	}
	return nil, nil
}

// Export is a bank's stored config overrides, mental models (pages left out) and directives as a
// manifest, in the response's field order; 404 for a bank that does not exist.
func (s *Service) Export(ctx context.Context, rc *engine.RequestContext, bankID string) (*pyjson.OrderedMap, error) {
	ctx, err := s.e.BankWide(ctx, rc, "export the bank template", bankID, plugin.GetBankProfile)
	if err != nil {
		return nil, err
	}
	p, err := s.banks.ProfileIfExists(ctx, bankID)
	if err != nil {
		return nil, err
	}
	if p == nil {
		return nil, &engine.ErrValidation{Status: 404, Reason: fmt.Sprintf("Bank '%s' not found", bankID)}
	}
	overrides, err := s.e.Resolver.LoadOverrides(ctx, bankID, false)
	if err != nil {
		return nil, err
	}
	cfg, err := ConfigFromOverrides(overrides)
	if err != nil {
		return nil, err
	}
	mmSchema, err := modelSchema("BankTemplateMentalModel")
	if err != nil {
		return nil, err
	}
	page, err := s.mm.List(ctx, rc, bankID, mentalmodels.ListOptions{Detail: mentalmodels.DetailConfig, ExcludePages: true})
	if err != nil {
		return nil, err
	}
	var mms []any
	for _, it := range page.Items {
		d := it.Dict
		in := pyjson.NewOrderedMap()
		for _, k := range []string{"id", "name", "source_query", "tags", "max_tokens"} {
			v, _ := d.Get(k)
			in.Set(k, v)
		}
		trig, _ := d.Get("trigger")
		if !pyval.Truthy(trig) {
			trig = pyjson.NewOrderedMap()
		}
		in.Set("trigger", trig)
		v, err := binding.Validate(mmSchema, in)
		if err != nil {
			return nil, err
		}
		mms = append(mms, v.(*binding.Model).Dump())
	}
	dirSchema, err := modelSchema("BankTemplateDirective")
	if err != nil {
		return nil, err
	}
	dirs, err := s.listDirectiveRows(ctx, rc, bankID)
	if err != nil {
		return nil, err
	}
	var ds []any
	for _, d := range dirs {
		in := pyjson.NewOrderedMap()
		in.Set("name", d.Name)
		in.Set("content", d.Content)
		in.Set("priority", int64(d.Priority))
		in.Set("is_active", d.IsActive)
		in.Set("tags", anyList(d.Tags))
		v, err := binding.Validate(dirSchema, in)
		if err != nil {
			return nil, err
		}
		ds = append(ds, v.(*binding.Model).Dump())
	}
	out := pyjson.NewOrderedMap()
	out.Set("version", CurrentVersion)
	if cfg != nil {
		out.Set("bank", cfg.Dump())
	} else {
		out.Set("bank", nil)
	}
	if len(mms) > 0 {
		out.Set("mental_models", mms)
	} else {
		out.Set("mental_models", nil)
	}
	if len(ds) > 0 {
		out.Set("directives", ds)
	} else {
		out.Set("directives", nil)
	}
	return out, nil
}
