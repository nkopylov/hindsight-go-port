package apiresp

// AddDeprecatedPageTriggerKey copies page_default_trigger to knowledge_page_default_trigger in
// Config and in Overrides when present; the maps are copied first, so a cached config is never
// changed.
func (r *BankConfigResponse) AddDeprecatedPageTriggerKey() {
	for _, m := range []*Object{&r.Config, &r.Overrides} {
		if v, ok := m.Get("page_default_trigger"); ok {
			c := m.Clone()
			c.Set("knowledge_page_default_trigger", v)
			*m = c
		}
	}
}
