package binding

import "slices"

func init() {
	functions["hindsight_api.api.http.UpdateMemoryRequest._require_an_edit"] = memoryEdit
}

func memoryEdit(_ *Function, in any) (any, []ErrorDetail) {
	m, ok := in.(*Model)
	if !ok {
		return in, nil
	}
	edits := false
	for _, f := range []string{"text", "context", "occurred_start", "occurred_end", "mentioned_at", "fact_type", "entities", "state"} {
		v, _ := m.Fields.Get(f)
		edits = edits || v != nil
	}
	for _, f := range []string{"occurred_start", "occurred_end", "mentioned_at"} {
		edits = edits || slices.Contains(m.Set, f)
	}
	if !edits {
		return nil, valueError(in, "Provide at least one field to update.")
	}
	if s, ok := m.Fields.Get("state"); ok && s != nil && s != "valid" && s != "invalidated" {
		return nil, valueError(in, "state must be 'valid' or 'invalidated'.")
	}
	if t, ok := m.Fields.Get("fact_type"); ok && t != nil && t != "world" && t != "experience" {
		return nil, valueError(in, "fact_type must be 'world' or 'experience'.")
	}
	return in, nil
}
