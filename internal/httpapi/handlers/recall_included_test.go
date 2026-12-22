package handlers

import (
	"testing"

	"github.com/nkopylov/hindsight-go-port/internal/httpapi/apiresp"
	"github.com/nkopylov/hindsight-go-port/internal/recall/pipeline"
)

func TestIncludedSourceFactsTruncated(t *testing.T) {
	req := pipeline.Request{IncludeSourceFacts: true}
	for _, c := range []struct {
		name string
		res  pipeline.Result
		want *bool
	}{
		{"no fact types", pipeline.Result{NoTypes: true}, nil},
		{"searched", pipeline.Result{}, new(bool)},
	} {
		var resp apiresp.RecallResponse
		if err := (&recaller{}).included(t.Context(), &resp, req, &c.res); err != nil {
			t.Fatal(err)
		}
		if (resp.SourceFactsTruncated == nil) != (c.want == nil) ||
			(c.want != nil && *resp.SourceFactsTruncated != *c.want) {
			t.Errorf("%s: source_facts_truncated %v, want %v", c.name, resp.SourceFactsTruncated, c.want)
		}
	}
}
