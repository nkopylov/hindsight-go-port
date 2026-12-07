package binding

import (
	"github.com/nkopylov/hindsight-go-port/internal/pyre"
)

func init() {
	functions["hindsight_api.api.http.RecallRequest.validate_query_not_empty"] = recallQueryNotEmpty
	functions["hindsight_api.api.http.RecallRequest.validate_tags_exclusive"] = recallTagsExclusive
	functions["hindsight_api.engine.response_models.TemporalWindow.ensure_tz_aware"] = temporalTZAware
	functions["hindsight_api.engine.response_models.TemporalWindow.validate_order"] = temporalOrder
}

func recallQueryNotEmpty(_ *Function, in any) (any, []ErrorDetail) {
	if s, ok := in.(string); ok && len(pyre.TokenizeQuery(s)) == 0 {
		return nil, valueError(in, "query must contain at least one word character after normalization")
	}
	return in, nil
}

func recallTagsExclusive(_ *Function, in any) (any, []ErrorDetail) {
	m, ok := in.(*Model)
	if !ok {
		return in, nil
	}
	tagsV, _ := m.Fields.Get("tags")
	groups, _ := m.Fields.Get("tag_groups")
	if tagsV != nil && groups != nil {
		return nil, valueError(in, "'tags' and 'tag_groups' are mutually exclusive. Use 'tag_groups' for compound filtering.")
	}
	return in, nil
}

func temporalTZAware(_ *Function, in any) (any, []ErrorDetail) {
	if d, ok := in.(DateTime); ok && !d.Aware {
		return DateTime{T: d.T, Aware: true}, nil
	}
	return in, nil
}

func temporalOrder(_ *Function, in any) (any, []ErrorDetail) {
	m, ok := in.(*Model)
	if !ok {
		return in, nil
	}
	s, _ := m.Fields.Get("start")
	e, _ := m.Fields.Get("end")
	start, ok1 := s.(DateTime)
	end, ok2 := e.(DateTime)
	if ok1 && ok2 && end.T.Before(start.T) {
		return nil, valueError(in, "temporal_window.end must not be earlier than temporal_window.start")
	}
	return in, nil
}
