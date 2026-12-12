package handlers

import (
	"testing"

	"github.com/nkopylov/hindsight-go-port/internal/pyjson"
)

func TestTriggerResponse(t *testing.T) {
	const all = `{"budget": null, "mode": "full", "refresh_after_consolidation": true, "refresh_cron": null, ` +
		`"full_refresh_cron": null, "min_refresh_interval_seconds": 3600, "fact_types": null, "exclude_mental_models": false, ` +
		`"exclude_mental_model_ids": null, "tags_match": null, "tag_groups": null, "include_chunks": null, ` +
		`"recall_max_tokens": null, "recall_chunks_max_tokens": null, "reflect_search_observations_max_tokens": null, ` +
		`"reflect_search_observations_include_entities": null, "response_schema": null, "keep_trace": false}`
	for stored, want := range map[string]string{
		`{"refresh_after_consolidation": true, "min_refresh_interval_seconds": "3600", "old_key": 1}`: all,
		`{"min_refresh_interval_seconds": "soon"}`:                                                    "",
	} {
		v, err := pyjson.LoadsString(stored)
		if err != nil {
			t.Fatal(err)
		}
		out, err := triggerResponse(v)
		if want == "" {
			if err == nil {
				t.Errorf("%s: no error", stored)
			}
			continue
		}
		if err != nil {
			t.Fatal(err)
		}
		got, err := pyjson.Dumps(out, pyjson.Options{})
		if err != nil || got != want {
			t.Errorf("%s:\n got %s (%v)\nwant %s", stored, got, err, want)
		}
	}
}
