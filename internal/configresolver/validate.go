package configresolver

import (
	"context"
	"fmt"
	"math"
	"math/big"
	"slices"
	"strings"

	"github.com/nkopylov/hindsight-go-port/internal/memorydefense"
	"github.com/nkopylov/hindsight-go-port/internal/pyfmt"
	"github.com/nkopylov/hindsight-go-port/internal/pyjson"
	"github.com/nkopylov/hindsight-go-port/internal/pyval"
)

// OperationError is a request error with its own HTTP status.
type OperationError struct {
	Status int
	Reason string
}

func (e *OperationError) Error() string { return e.Reason }

// Validated is a normalized config update ready to persist.
type Validated struct {
	// Updates are the overrides to merge into banks.config; JSON null clears a key.
	Updates *pyjson.OrderedMap
	// parent is the global configuration the update is re-validated against under the row
	// lock; nil when the update touches no cross-field constrained field.
	parent map[string]any
}

// ValidateForBank validates a client config update for bankID: the memory_defense policy (a
// bad one is a 422 OperationError), then the updates on top of the bank's overrides, or for a
// bank that does not exist yet, on top of the default bank template's config.
func (r *Resolver) ValidateForBank(ctx context.Context, bankID string, updates *pyjson.OrderedMap, bankExists bool) (*Validated, error) {
	if raw, ok := updates.Get("memory_defense"); ok && raw != nil {
		if _, err := memorydefense.ParsePolicy(raw); err != nil {
			if isValueError(err) {
				return nil, &OperationError{Status: 422, Reason: "invalid memory_defense policy: " + err.Error()}
			}
			return nil, err
		}
	}
	var projected *pyjson.OrderedMap
	if !bankExists && r.DefaultTemplateUpdates != nil {
		if def := r.DefaultTemplateUpdates(); def != nil && def.Len() > 0 {
			v, err := r.Validate(ctx, bankID, def, pyjson.NewOrderedMap())
			if err != nil {
				return nil, err
			}
			projected = v.Updates
		}
	}
	return r.validate(ctx, bankID, updates, projected, true)
}

func isValueError(err error) bool {
	e, ok := err.(*pyval.Exception)
	return ok && e.Class == "ValueError"
}

// Validate normalizes and validates bank config overrides. Keys may be field names or
// HINDSIGHT_API_* names; only configurable, non-credential fields are accepted. projected, when
// non-nil, replaces the bank's stored overrides as the base of the cross-field checks.
func (r *Resolver) Validate(ctx context.Context, bankID string, updates, projected *pyjson.OrderedMap) (*Validated, error) {
	return r.validate(ctx, bankID, updates, projected, false)
}

// validate is Validate; a client's update may only have fields that the client is allowed to change.
func (r *Resolver) validate(ctx context.Context, bankID string, updates, projected *pyjson.OrderedMap, client bool) (*Validated, error) {
	norm := NormalizeDict(updates)
	keys := norm.Keys()

	var creds, invalid, static []string
	for _, k := range keys {
		if credential[k] {
			creds = append(creds, k)
		}
		if !configurable[k] {
			invalid = append(invalid, k)
			if allFields[k] {
				static = append(static, k)
			}
		}
	}
	if len(creds) > 0 {
		return nil, valueErrorf("Cannot set credential fields via API: %s. Credentials (API keys, base URLs) must be set at server level only.", sortedRepr(creds))
	}
	if len(static) > 0 {
		return nil, valueErrorf("Cannot override static (server-level) fields: %s. Only configurable fields can be overridden per-bank. "+
			"Configurable fields include: %s... (total: %d fields)", sortedRepr(static), pyval.ReprStrings(configurableHead), len(configurable))
	}
	if len(invalid) > 0 {
		return nil, valueErrorf("Unknown configuration fields: %s. Valid configurable fields: %s...", sortedRepr(invalid), pyval.ReprStrings(configurableHead))
	}

	if client {
		if err := r.checkAllowed(ctx, bankID, keys); err != nil {
			return nil, err
		}
	}
	if err := validateValueTypes(norm); err != nil {
		return nil, err
	}
	if err := validateRetainChunking(norm); err != nil {
		return nil, err
	}
	if v, _ := norm.Get("entity_labels"); v != nil {
		if err := parseEntityLabels(v); err != nil {
			return nil, pyval.ValueError("Invalid entity_labels format: " + err.Error())
		}
	}
	if v, _ := norm.Get("page_default_trigger"); v != nil {
		if err := runModel(func() error {
			return validateAgainstModel("page_default_trigger", v.(*pyjson.OrderedMap), mentalModelTriggerModel, "trigger")
		}); err != nil {
			return nil, err
		}
	}
	if v, _ := norm.Get("reflect_default_options"); v != nil {
		if err := validateAgainstModel("reflect_default_options", v.(*pyjson.OrderedMap), reflectDefaultOptionsModel, "options"); err != nil {
			return nil, err
		}
	}
	if v, ok := norm.Get("retain_strategies"); ok && pyval.Truthy(v) {
		if err := validateRetainStrategies(v.(*pyjson.OrderedMap)); err != nil {
			return nil, err
		}
	}
	if v, _ := norm.Get("consolidation_strategies"); v != nil {
		if err := validateConsolidationStrategies(v); err != nil {
			return nil, err
		}
	}
	if v, _ := norm.Get("default_observation_scopes"); v != nil {
		if err := validateObservationScopes(v, "default_observation_scopes"); err != nil {
			return nil, err
		}
	}
	if err := validateRecallBudgetUpdates(norm); err != nil {
		return nil, err
	}
	if v, _ := norm.Get("session_retention_days"); v != nil {
		if n, ok := pyval.BigInt(v); !ok || n.Sign() < 0 {
			return nil, valueErrorf("session_retention_days (%s) must be an integer >= 0 (0 keeps sessions forever)", pyval.Repr(v))
		}
	}
	if v, ok := norm.Get("mcp_server_instructions"); ok {
		if s, isStr := v.(string); isStr && pyfmt.Len(s) > mcpServerInstructionsMaxChars {
			return nil, valueErrorf("mcp_server_instructions must be at most %d characters, got %d", mcpServerInstructionsMaxChars, pyfmt.Len(s))
		}
	}
	if v, _ := norm.Get("default_timezone"); v != nil && !zoneLoadable(v.(string)) {
		return nil, pyval.ValueError("default_timezone must be an IANA zone name such as 'Europe/Rome', got " + pyval.Repr(v))
	}
	if err := validateDispositionUpdates(norm); err != nil {
		return nil, err
	}
	if err := validateKBSearchMediaTypes(norm); err != nil {
		return nil, err
	}

	out := &Validated{Updates: norm}
	if slices.ContainsFunc(keys, func(k string) bool { return crossFieldConstrained[k] }) {
		out.parent = r.base(ctx)
		current := projected
		if current == nil {
			var err error
			if current, err = r.LoadOverrides(ctx, bankID, true); err != nil {
				return nil, err
			}
		} else {
			current = copyMap(current)
		}
		if err := r.validateProjected(out.parent, current, norm); err != nil {
			return nil, err
		}
	}
	return out, nil
}

func valueErrorf(format string, args ...any) error {
	return pyval.ValueError(fmt.Sprintf(format, args...))
}

func sortedRepr(l []string) string {
	return pyval.ReprStrings(slices.Compact(slices.Sorted(slices.Values(l))))
}

func validateValueTypes(m *pyjson.OrderedMap) error {
	for k, v := range m.All() {
		types, ok := typesOf[k]
		if !ok || v == nil || valueMatchesType(v, types) {
			continue
		}
		return valueErrorf("%s must be %s, got %s", k, describeTypes(types), pyval.TypeName(v))
	}
	return nil
}

// runModel runs a model validation, turning an exception a validator raised (other than a
// ValueError, which becomes a validation error) into the returned error.
func runModel(f func() error) (err error) {
	defer func() {
		if p := recover(); p != nil {
			fe, ok := p.(fatal)
			if !ok {
				panic(p)
			}
			err = fe.err
		}
	}()
	return f()
}

type fatal struct{ err error }

func parseEntityLabels(raw any) error {
	var items []any
	switch x := raw.(type) {
	case []any:
		items = x
	case *pyjson.OrderedMap:
		attrs, _ := x.Get("attributes")
		if !pyval.Truthy(attrs) {
			return nil
		}
		var err error
		if items, err = pyval.Iter(attrs); err != nil {
			return err
		}
	default:
		return nil
	}
	for _, a := range items {
		if _, errs := labelGroupModel.validate(migrateLabelGroup(a), nil); len(errs) > 0 {
			return pyval.ValueError(validationErrorString("LabelGroup", errs))
		}
	}
	return nil
}

func migrateLabelGroup(raw any) any {
	m, ok := raw.(*pyjson.OrderedMap)
	if !ok {
		return raw
	}
	if _, has := m.Get("type"); has {
		return raw
	}
	t := "value"
	if fv, _ := m.Get("free_values"); pyval.Truthy(fv) {
		t = "text"
	} else if mv, _ := m.Get("multi_value"); pyval.Truthy(mv) {
		t = "multi-values"
	}
	out := without(m, "free_values", "multi_value")
	out.Set("type", t)
	return out
}

func validateRetainStrategies(strategies *pyjson.OrderedMap) error {
	for _, name := range strategies.Keys() {
		if pyfmt.Strip(name) == "" {
			return pyval.ValueError("Strategy names must not be empty strings. Remove entries with empty names before saving.")
		}
	}
	for name, overrides := range strategies.All() {
		m, ok := overrides.(*pyjson.OrderedMap)
		if !ok {
			return pyval.ValueError("Invalid retain strategy " + pyval.Repr(name) + ": must be an object")
		}
		norm := NormalizeDict(m)
		err := validateValueTypes(norm)
		if err == nil {
			err = validateRetainChunking(norm)
		}
		if v, _ := norm.Get("default_observation_scopes"); err == nil && v != nil {
			err = validateObservationScopes(v, "default_observation_scopes")
		}
		if err != nil {
			return pyval.ValueError("Invalid retain strategy " + pyval.Repr(name) + ": " + err.Error())
		}
	}
	return nil
}

func validateRetainChunking(m *pyjson.OrderedMap) error {
	v, _ := m.Get("retain_chunking")
	if v == nil || v == "fixed" || v == "scan" {
		return nil
	}
	return pyval.ValueError("Invalid retain_chunking " + pyval.Repr(v) + ": must be one of ('fixed', 'scan')")
}

func validateConsolidationStrategies(value any) error {
	l, ok := value.([]any)
	if !ok {
		return pyval.ValueError("consolidation_strategies must be a list, got " + pyval.TypeName(value))
	}
	for i, entry := range l {
		if _, errs := strictStrategySpecModel.validate(entry, nil); len(errs) > 0 {
			loc := joinLoc(errs[0].loc)
			if loc == "" {
				loc = "entry"
			}
			return valueErrorf("Invalid consolidation strategy at index %d: %s: %s", i, loc, errs[0].msg)
		}
	}
	return nil
}

func validateObservationScopes(value any, name string) error {
	if s, ok := value.(string); ok && slices.Contains(observationScopesModes, s) {
		return nil
	}
	if l, ok := value.([]any); ok && !slices.ContainsFunc(l, func(scope any) bool {
		tags, ok := scope.([]any)
		return !ok || slices.ContainsFunc(tags, func(t any) bool { _, isStr := t.(string); return !isStr })
	}) {
		return nil
	}
	return pyval.ValueError(name + " must be one of " + strings.Join(observationScopesModes, ", ") +
		` or a list of tag lists (e.g. [["topic:*"]]), got ` + pyval.Repr(value))
}

var (
	recallBudgetFixedKeys    = []string{"recall_budget_fixed_low", "recall_budget_fixed_mid", "recall_budget_fixed_high"}
	recallBudgetAdaptiveKeys = []string{"recall_budget_adaptive_low", "recall_budget_adaptive_mid", "recall_budget_adaptive_high"}
	dispositionKeys          = []string{"disposition_skepticism", "disposition_literalism", "disposition_empathy"}
)

func positiveInt(v any) bool {
	n, ok := v.(int64)
	if ok {
		return n >= 1
	}
	b, ok := v.(*big.Int)
	return ok && b.Sign() > 0
}

func validateRecallBudgetUpdates(m *pyjson.OrderedMap) error {
	if f, ok := m.Get("recall_budget_function"); ok {
		if s, isStr := f.(string); !isStr || !slices.Contains(recallBudgetFunctions, pyfmt.Lower(s)) {
			return pyval.ValueError("recall_budget_function must be one of " + pyval.ReprStrings(slices.Sorted(slices.Values(recallBudgetFunctions))) + ", got " + pyval.Repr(f))
		}
	}
	for _, k := range recallBudgetFixedKeys {
		if v, ok := m.Get(k); ok && !positiveInt(v) {
			return pyval.ValueError(k + " must be a positive integer, got " + pyval.Repr(v))
		}
	}
	for _, k := range recallBudgetAdaptiveKeys {
		if v, ok := m.Get(k); ok && !positiveNumber(v) {
			return pyval.ValueError(k + " must be a positive number, got " + pyval.Repr(v))
		}
	}
	for _, k := range []string{"recall_budget_min", "recall_budget_max"} {
		if v, ok := m.Get(k); ok && !positiveInt(v) {
			return pyval.ValueError(k + " must be a positive integer, got " + pyval.Repr(v))
		}
	}
	lo, hasLo := m.Get("recall_budget_min")
	hi, hasHi := m.Get("recall_budget_max")
	if hasLo && hasHi {
		return validateRecallBudgetBounds(lo, hi)
	}
	return nil
}

func positiveNumber(v any) bool {
	switch x := v.(type) {
	case float64:
		return !(x <= 0)
	case int64, *big.Int:
		return positiveInt(x)
	}
	return false
}

func validateRecallBudgetBounds(lo, hi any) error {
	if lo == nil || hi == nil {
		return nil
	}
	if compareNumbers(lo, hi) > 0 {
		return valueErrorf("recall_budget_min (%s) must be <= recall_budget_max (%s)", pyStr(lo), pyStr(hi))
	}
	return nil
}

// compareNumbers compares two Python numbers (bool, int or finite float).
func compareNumbers(a, b any) int {
	return toBigFloat(a).Cmp(toBigFloat(b))
}

func toBigFloat(v any) *big.Float {
	if f, ok := v.(float64); ok {
		return big.NewFloat(f)
	}
	n, _ := pyval.BigInt(v)
	return new(big.Float).SetInt(n)
}

func validateDispositionUpdates(m *pyjson.OrderedMap) error {
	for _, k := range dispositionKeys {
		v, ok := m.Get(k)
		if !ok || v == nil {
			continue
		}
		if n, isInt := v.(int64); !isInt || n < 1 || n > 5 {
			return pyval.ValueError(k + " must be an integer between 1 and 5, got " + pyval.Repr(v))
		}
	}
	return nil
}

func validateKBSearchMediaTypes(m *pyjson.OrderedMap) error {
	v, _ := m.Get("reflect_kb_search_media_types")
	if v == nil {
		return nil
	}
	items, err := pyval.Iter(v)
	if err != nil {
		return err
	}
	var unknown []any
	seen := map[string]bool{}
	kinds := map[string]bool{}
	for _, it := range items {
		if err := pyval.Hashable(it); err != nil {
			return err
		}
		if s, ok := it.(string); ok && slices.Contains(mediaTypes, s) {
			continue
		}
		key := pyval.TypeName(it) + ":" + pyval.Repr(it)
		if n, ok := pyval.BigInt(it); ok {
			key = "num:" + n.String()
		} else if f, ok := it.(float64); ok && f == math.Trunc(f) && !math.IsInf(f, 0) {
			key = "num:" + toBigFloat(f).Text('f', 0)
		}
		if seen[key] {
			continue
		}
		seen[key] = true
		unknown = append(unknown, it)
		switch it.(type) {
		case string:
			kinds["str"] = true
		case nil:
			kinds["NoneType"] = true
		default:
			kinds["number"] = true
		}
	}
	if len(unknown) == 0 {
		return nil
	}
	if len(kinds) > 1 || (kinds["NoneType"] && len(unknown) > 1) {
		return &pyval.Exception{Class: "TypeError", Msg: "'<' not supported between instances of mixed types"}
	}
	slices.SortStableFunc(unknown, func(a, b any) int {
		if sa, ok := a.(string); ok {
			return strings.Compare(sa, b.(string))
		}
		return compareNumbers(a, b)
	})
	return pyval.ValueError("reflect_kb_search_media_types: unknown media types " + pyval.Repr(unknown) +
		" (expected some of " + pyval.ReprStrings(mediaTypes) + ")")
}

func (r *Resolver) validateProjected(parent map[string]any, current, updates *pyjson.OrderedMap) error {
	projected := copyMap(current)
	for k, v := range updates.All() {
		if !configurable[k] {
			continue
		}
		if v == nil {
			projected = without(projected, k)
		} else {
			projected.Set(k, v)
		}
	}
	base := withOverrides(parent, projected)
	if err := r.validateChunking(base); err != nil {
		return err
	}
	if err := r.validateStrategyChunking(base); err != nil {
		return err
	}
	return validateRecallBudgetBounds(base["recall_budget_min"], base["recall_budget_max"])
}

func withOverrides(base map[string]any, overrides *pyjson.OrderedMap) map[string]any {
	out := make(map[string]any, len(base))
	for k, v := range base {
		out[k] = v
	}
	if overrides != nil {
		for k, v := range overrides.All() {
			out[k] = v
		}
	}
	return out
}

func chunkingInt(name string, v any) error {
	if !pyval.IsInt(v) {
		return pyval.ValueError(name + " must be an integer, got " + pyval.Repr(v))
	}
	if n, _ := pyval.BigInt(v); n.Sign() < 1 {
		return pyval.ValueError(name + " must be >= 1, got " + pyStr(v))
	}
	return nil
}

func (r *Resolver) validateChunking(c map[string]any) error {
	if err := chunkingInt("retain_chunk_size", c["retain_chunk_size"]); err != nil {
		return err
	}
	if s := c["retain_structured_chunk_size"]; s != nil {
		if err := chunkingInt("retain_structured_chunk_size", s); err != nil {
			return err
		}
	}
	return chunkingInt("retain_max_attachments_per_chunk", c["retain_max_attachments_per_chunk"])
}

func (r *Resolver) validateStrategyChunking(base map[string]any) error {
	strategies, ok := base["retain_strategies"].(*pyjson.OrderedMap)
	if !ok {
		return nil
	}
	for name, overrides := range strategies.All() {
		m, ok := overrides.(*pyjson.OrderedMap)
		if !ok {
			return pyval.ValueError("Invalid retain strategy " + pyval.Repr(name) + ": must be an object")
		}
		filtered := pyjson.NewOrderedMap()
		for k, v := range m.All() {
			if configurable[k] {
				filtered.Set(k, v)
			}
		}
		if filtered.Len() == 0 {
			continue
		}
		resolved := withOverrides(base, filtered)
		err := r.validateChunking(resolved)
		if err == nil {
			err = r.validateCompletionBudget(resolved["retain_chunk_size"])
		}
		if err != nil {
			return pyval.ValueError("Invalid retain strategy " + pyval.Repr(name) + ": " + err.Error())
		}
	}
	return nil
}

func (r *Resolver) validateCompletionBudget(chunkSize any) error {
	s := r.static
	maxTokens := big.NewInt(int64(s.RetainMaxCompletionTokens))
	size, _ := pyval.BigInt(chunkSize)
	tokens := new(big.Int).Neg(new(big.Int).Div(new(big.Int).Neg(size), big.NewInt(4)))
	if s.LLMProvider == "none" || maxTokens.Cmp(tokens) > 0 {
		return nil
	}
	model, provider := s.LLMModel, s.LLMProvider
	if s.RetainLLMModel != nil && *s.RetainLLMModel != "" {
		model = *s.RetainLLMModel
	}
	if s.RetainLLMProvider != nil && *s.RetainLLMProvider != "" {
		provider = *s.RetainLLMProvider
	}
	n, c, t := s.RetainMaxCompletionTokens, size.String(), tokens.String()
	return valueErrorf("Invalid configuration: retain_max_completion_tokens (%d) must be greater than retain_chunk_size (%s chars ≈ %s tokens). "+
		"\n\nYou have two options to fix this:"+
		"\n  1. Increase retain_max_completion_tokens to a value > %s"+
		"\n  2. Use a model that supports at least %d output tokens"+
		"\n     (current model: %s, provider: %s)", n, c, t, t, n, model, provider)
}
