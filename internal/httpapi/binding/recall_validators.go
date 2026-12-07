package binding

import "github.com/nkopylov/hindsight-go-port/internal/pyre"

func init() {
	functions["hindsight_api.api.http.RecallRequest.validate_query_not_empty"] = recallQueryNotEmpty
	functions["hindsight_api.api.http.RecallRequest.validate_tags_exclusive"] = recallTagsExclusive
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
		return nil, valueError(m.Dump(), "'tags' and 'tag_groups' are mutually exclusive. Use 'tag_groups' for compound filtering.")
	}
	return in, nil
}
