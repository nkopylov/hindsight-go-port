package binding

func init() {
	functions["hindsight_api.engine.response_models.ConsolidationScopePattern._known_mode"] = scopePatternMode
}

func scopePatternMode(_ *Function, in any) (any, []ErrorDetail) {
	if s, ok := in.(string); ok && s != "all" && s != "exact" {
		return nil, valueError(in, "must be one of all, exact")
	}
	return in, nil
}
