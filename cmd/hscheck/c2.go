package main

import (
	"context"
	"fmt"
	"net/http"
	"time"
)

// C2 (04 §8.3, 17 F4): the streaming retain's final ANN pass links every world/experience unit to
// itself (semantic, weight 1.0). Expected: self-links = world+experience units, one per unit.

type c2Details struct {
	Profile         string           `json:"profile"`
	UnitsByType     map[string]int64 `json:"units_by_type"`
	SelfLinksByType map[string]int64 `json:"self_links_by_link_type"`
	SelfWeights     []float64        `json:"semantic_self_link_weights"`
	// world/experience units whose number of semantic self-links is not exactly 1
	UnitsNotOne int64 `json:"world_experience_units_without_exactly_one_self_link"`
	// self-links on observations
	ObservationSelfLinks int64 `json:"observation_self_links"`
	NonSelfSemantic      int64 `json:"non_self_semantic_links"`
}

const c2Bank = "/v1/default/banks/c2"

func c2(ctx context.Context, e *env) (*result, error) {
	l, err := startLive(ctx, e, "exact-mock", nil, "")
	if err != nil {
		return nil, err
	}
	defer l.close()
	l.cap.setPhase("checks")
	steps := []struct{ method, path, body string }{
		{http.MethodPut, c2Bank, `{}`},
		// sync retain, two items
		{http.MethodPost, c2Bank + "/memories", `{"items":[` +
			`{"content":"Alice moved to Berlin in March and opened a bakery near the river.","timestamp":"2026-02-28T10:00:00Z"},` +
			`{"content":"Bob visited Alice's bakery and bought rye bread.","timestamp":"2026-02-28T11:00:00Z"}]}`},
		// async retain as the Hermes plugin sends it (17 F5)
		{http.MethodPost, c2Bank + "/memories", `{"items":[{"content":"I started learning German last week; my teacher is Carla from Munich.",` +
			`"event_date":"2026-02-27T18:00:00+01:00","observation_scopes":"shared","metadata":{"source":"hermes"}}],` +
			`"async":true,"document_id":"c2-session-1"}`},
	}
	for _, s := range steps {
		if _, err := l.must2xx(ctx, s.method, s.path, s.body); err != nil {
			return nil, err
		}
		if err := l.waitQuiet(ctx, 5*time.Minute); err != nil {
			return nil, err
		}
	}
	d := c2Details{Profile: "exact-mock", UnitsByType: map[string]int64{}, SelfLinksByType: map[string]int64{}}
	if err := groupCountArgs(ctx, l, d.UnitsByType, `SELECT fact_type, count(*) FROM memory_units GROUP BY 1`); err != nil {
		return nil, err
	}
	if err := groupCountArgs(ctx, l, d.SelfLinksByType, `SELECT link_type, count(*) FROM memory_links WHERE from_unit_id = to_unit_id GROUP BY 1`); err != nil {
		return nil, err
	}
	rows, err := l.db.Query(ctx, `SELECT weight FROM memory_links WHERE from_unit_id = to_unit_id AND link_type = 'semantic' ORDER BY weight`)
	if err != nil {
		return nil, err
	}
	for rows.Next() {
		var w float64
		if err := rows.Scan(&w); err != nil {
			return nil, err
		}
		d.SelfWeights = append(d.SelfWeights, w)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	if d.UnitsNotOne, err = l.count(ctx, `SELECT count(*) FROM memory_units mu WHERE mu.fact_type IN ('world','experience')
		AND (SELECT count(*) FROM memory_links l WHERE l.from_unit_id = mu.id AND l.to_unit_id = mu.id AND l.link_type = 'semantic') <> 1`); err != nil {
		return nil, err
	}
	if d.ObservationSelfLinks, err = l.count(ctx, `SELECT count(*) FROM memory_links l JOIN memory_units mu ON mu.id = l.from_unit_id
		WHERE l.from_unit_id = l.to_unit_id AND mu.fact_type = 'observation'`); err != nil {
		return nil, err
	}
	if d.NonSelfSemantic, err = l.count(ctx, `SELECT count(*) FROM memory_links WHERE link_type = 'semantic' AND from_unit_id <> to_unit_id`); err != nil {
		return nil, err
	}
	we := d.UnitsByType["world"] + d.UnitsByType["experience"]
	self := d.SelfLinksByType["semantic"]
	ok := we > 0 && self == we && d.UnitsNotOne == 0 && d.ObservationSelfLinks == 0 && len(d.SelfLinksByType) == 1
	for _, w := range d.SelfWeights {
		ok = ok && w == 1.0
	}
	sum := fmt.Sprintf("%d semantic self-links for %d world+experience units (%d not exactly one); units %v; self-links by type %v; non-self semantic %d",
		self, we, d.UnitsNotOne, d.UnitsByType, d.SelfLinksByType, d.NonSelfSemantic)
	return &result{Expected: ok, Summary: sum, Details: d}, nil
}
