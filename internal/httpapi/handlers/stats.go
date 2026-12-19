package handlers

import (
	"fmt"
	"math/big"
	"net/http"
	"time"

	"github.com/nkopylov/hindsight-go-port/internal/httpapi/apiresp"
	"github.com/nkopylov/hindsight-go-port/internal/httpapi/binding"
	"github.com/nkopylov/hindsight-go-port/internal/pyfmt"
	"github.com/nkopylov/hindsight-go-port/internal/pyjson"
	"github.com/nkopylov/hindsight-go-port/internal/stats"
	"github.com/nkopylov/hindsight-go-port/internal/store/pg"
)

func init() { registrars = append(registrars, (*Server).registerStats) }

func (s *Server) registerStats() error {
	if s.banks == nil {
		return nil
	}
	st := stats.New(s.d.Engine, s.banks)
	for _, r := range []struct {
		path string
		h    func(http.ResponseWriter, *http.Request, *binding.Bound)
	}{
		{"/v1/default/banks/{bank_id}/stats", func(w http.ResponseWriter, r *http.Request, b *binding.Bound) { s.bankStats(st, w, r, b) }},
		{"/v1/default/banks/{bank_id}/stats/memories-timeseries", func(w http.ResponseWriter, r *http.Request, b *binding.Bound) { s.memoriesTimeseries(st, w, r, b) }},
		{"/v1/default/banks/{bank_id}/stats/summary", func(w http.ResponseWriter, r *http.Request, b *binding.Bound) { s.statsSummary(st, w, r, b) }},
		{"/v1/default/banks/{bank_id}/tags", func(w http.ResponseWriter, r *http.Request, b *binding.Bound) { s.listTags(st, w, r, b) }},
	} {
		if err := s.Handle(http.MethodGet, r.path, r.h); err != nil {
			return err
		}
	}
	return nil
}

// payloadValue is stats[key]; a missing key is the KeyError the route answers 500 for.
func payloadValue(m *pyjson.OrderedMap, key string) (any, error) {
	v, ok := m.Get(key)
	if !ok {
		return nil, fmt.Errorf("'%s'", key)
	}
	return v, nil
}

// laxInt is an int response field in lax mode: ints, bools and integral floats.
func laxInt(v any) (int, error) {
	switch x := v.(type) {
	case int64:
		return int(x), nil
	case bool:
		if x {
			return 1, nil
		}
		return 0, nil
	case float64:
		if x == float64(int64(x)) {
			return int(x), nil
		}
	}
	return 0, fmt.Errorf("invalid integer value %v", v)
}

func laxCounts(v any) (apiresp.Map[int], error) {
	var out apiresp.Map[int]
	m, ok := v.(*pyjson.OrderedMap)
	if !ok {
		return out, fmt.Errorf("invalid dict value %v", v)
	}
	for k, x := range m.All() {
		n, err := laxInt(x)
		if err != nil {
			return out, err
		}
		out.Set(k, n)
	}
	return out, nil
}

func optString(v any) (*string, error) {
	switch x := v.(type) {
	case nil:
		return nil, nil
	case string:
		return &x, nil
	}
	return nil, fmt.Errorf("invalid string value %v", v)
}

func bankStatsResponse(bankID string, m *pyjson.OrderedMap) (apiresp.BankStatsResponse, error) {
	resp := apiresp.BankStatsResponse{BankID: bankID}
	maps := []struct {
		key string
		dst *apiresp.Map[int]
	}{{"node_counts", &resp.NodesByFactType}, {"link_counts", &resp.LinksByLinkType}, {"link_counts_by_fact_type", &resp.LinksByFactType}}
	for _, f := range maps {
		v, err := payloadValue(m, f.key)
		if err != nil {
			return resp, err
		}
		if *f.dst, err = laxCounts(v); err != nil {
			return resp, err
		}
	}
	rows, err := payloadValue(m, "link_breakdown")
	if err != nil {
		return resp, err
	}
	list, ok := rows.([]any)
	if !ok {
		return resp, fmt.Errorf("invalid link_breakdown %v", rows)
	}
	for _, row := range list {
		rm, ok := row.(*pyjson.OrderedMap)
		if !ok {
			return resp, fmt.Errorf("invalid link_breakdown row %v", row)
		}
		ft, err := payloadValue(rm, "fact_type")
		if err != nil {
			return resp, err
		}
		lt, err := payloadValue(rm, "link_type")
		if err != nil {
			return resp, err
		}
		cnt, err := payloadValue(rm, "count")
		if err != nil {
			return resp, err
		}
		fts, ok1 := ft.(string)
		lts, ok2 := lt.(string)
		n, err := laxInt(cnt)
		if !ok1 || !ok2 || err != nil {
			return resp, fmt.Errorf("invalid link_breakdown row %v", row)
		}
		inner, _ := resp.LinksBreakdown.Get(fts)
		inner.Set(lts, n)
		resp.LinksBreakdown.Set(fts, inner)
	}
	opsV, err := payloadValue(m, "operations")
	if err != nil {
		return resp, err
	}
	if resp.OperationsByStatus, err = laxCounts(opsV); err != nil {
		return resp, err
	}
	for _, n := range resp.NodesByFactType.All() {
		resp.TotalNodes += n
	}
	for _, n := range resp.LinksByLinkType.All() {
		resp.TotalLinks += n
	}
	resp.PendingOperations, _ = resp.OperationsByStatus.Get("pending")
	resp.FailedOperations, _ = resp.OperationsByStatus.Get("failed")
	ints := []struct {
		key      string
		dst      *int
		required bool
	}{
		{"total_documents", &resp.TotalDocuments, true},
		{"pending_consolidation", &resp.PendingConsolidation, true},
		{"failed_consolidation", &resp.FailedConsolidation, false},
		{"total_observations", &resp.TotalObservations, true},
		{"paused_mental_models", &resp.PausedMentalModels, false},
	}
	lastConsolidated, err := payloadValue(m, "last_consolidated_at")
	if err != nil {
		return resp, err
	}
	if resp.LastConsolidatedAt, err = optString(lastConsolidated); err != nil {
		return resp, err
	}
	lastWrite, _ := m.Get("last_memory_write_at")
	if resp.LastMemoryWriteAt, err = optString(lastWrite); err != nil {
		return resp, err
	}
	for _, f := range ints {
		v, ok := m.Get(f.key)
		if !ok {
			if f.required {
				return resp, fmt.Errorf("'%s'", f.key)
			}
			continue
		}
		if *f.dst, err = laxInt(v); err != nil {
			return resp, err
		}
	}
	return resp, nil
}

func (s *Server) bankStats(st *stats.Service, w http.ResponseWriter, r *http.Request, b *binding.Bound) {
	bankID, _ := b.Values["bank_id"].(string)
	refresh, _ := b.Values["refresh"].(bool)
	where := "/v1/default/banks/" + bankID + "/stats"
	m, err := st.BankStats(r.Context(), RequestContext(r), bankID, refresh)
	if err != nil {
		WriteError(w, err, where)
		return
	}
	resp, err := bankStatsResponse(bankID, m)
	if err != nil {
		WriteError(w, err, where)
		return
	}
	writeModel(w, resp)
}

func (s *Server) memoriesTimeseries(st *stats.Service, w http.ResponseWriter, r *http.Request, b *binding.Bound) {
	bankID, _ := b.Values["bank_id"].(string)
	period, ok := b.Values["period"].(string)
	if !ok {
		period = "7d"
	}
	timeField, ok := b.Values["time_field"].(string)
	if !ok {
		timeField = "created_at"
	}
	ts, err := st.MemoriesTimeseries(r.Context(), RequestContext(r), bankID, period, timeField)
	if err != nil {
		WriteError(w, err, "/v1/default/banks/"+bankID+"/stats/memories-timeseries")
		return
	}
	resp := apiresp.MemoriesTimeseriesResponse{BankID: ts.BankID, Period: ts.Period, Trunc: ts.Trunc, TimeField: ts.TimeField,
		Buckets: make([]apiresp.MemoryTimeseriesBucket, len(ts.Buckets))}
	for i, x := range ts.Buckets {
		resp.Buckets[i] = apiresp.MemoryTimeseriesBucket{Time: x.Time, World: int(x.World), Experience: int(x.Experience), Observation: int(x.Observation)}
	}
	writeModel(w, resp)
}

func (s *Server) listTags(st *stats.Service, w http.ResponseWriter, r *http.Request, b *binding.Bound) {
	bankID, _ := b.Values["bank_id"].(string)
	q, _ := b.Values["q"].(string)
	source, ok := b.Values["source"].(string)
	if !ok {
		source = "memories"
	}
	limit, ok := b.Values["limit"].(int64)
	if !ok {
		limit = 100
	}
	offset := big.NewInt(0)
	if _, ok := b.Values["offset"]; ok {
		offset = bigValue(b.Values["offset"])
	}
	page, err := st.ListTags(r.Context(), RequestContext(r), bankID, source, q, limit, offset)
	if err != nil {
		WriteError(w, err, "/v1/default/banks/"+bankID+"/tags")
		return
	}
	resp := apiresp.ListTagsResponse{Items: make([]apiresp.TagItem, len(page.Items)), Total: int(page.Total), Limit: int(limit), Offset: int(offset.Int64())}
	for i, x := range page.Items {
		resp.Items[i] = apiresp.TagItem{Tag: x.Tag, Count: int(x.Count)}
	}
	writeModel(w, resp)
}

// summaryBound is a validated datetime query value, made aware (UTC when naive), with its isoformat.
func summaryBound(v any) (time.Time, string) {
	d, _ := v.(binding.DateTime)
	if p, ok := v.(*binding.DateTime); ok {
		d = *p
	}
	if d.Py != nil && d.Aware {
		return d.Py.Time(), d.Py.Isoformat()
	}
	t := d.T
	if !d.Aware {
		t = time.Date(t.Year(), t.Month(), t.Day(), t.Hour(), t.Minute(), t.Second(), t.Nanosecond(), time.UTC)
	}
	return t, pyfmt.Isoformat(t)
}

func summaryMemory(m *pg.SummaryMemory) *apiresp.SummaryMemory {
	if m == nil {
		return nil
	}
	out := &apiresp.SummaryMemory{Text: m.Text, Time: apiresp.PydanticTime{Time: m.Time}}
	if m.ProofCount != nil {
		n := int(*m.ProofCount)
		out.ProofCount = &n
	}
	return out
}

func summaryCounts(ok bool, l []pg.NameCount) *[]apiresp.SummaryCount {
	if !ok {
		return nil
	}
	out := make([]apiresp.SummaryCount, len(l))
	for i, x := range l {
		out[i] = apiresp.SummaryCount{Name: x.Name, Count: int(x.Count)}
	}
	return &out
}

func (s *Server) statsSummary(st *stats.Service, w http.ResponseWriter, r *http.Request, b *binding.Bound) {
	bankID, _ := b.Values["bank_id"].(string)
	start, startISO := summaryBound(b.Values["start_date"])
	end, endISO := summaryBound(b.Values["end_date"])
	sum, err := st.StatsSummary(r.Context(), RequestContext(r), bankID, start, end, startISO, endISO)
	if err != nil {
		WriteError(w, err, "/v1/default/banks/"+bankID+"/stats/summary")
		return
	}
	agg := sum.Aggregates
	resp := apiresp.StatsSummaryResponse{BankID: sum.BankID, StartDate: sum.StartDate, EndDate: sum.EndDate,
		Hours:     make([]apiresp.MemoryTimeseriesBucket, len(sum.Hours)),
		Harnesses: summaryCounts(agg.HasHarnesses, agg.Harnesses), Entities: summaryCounts(agg.HasEnt, agg.Entities),
		StrongestObservation: summaryMemory(agg.StrongestObservation), FirstMemory: summaryMemory(agg.FirstMemory)}
	for i, x := range sum.Hours {
		resp.Hours[i] = apiresp.MemoryTimeseriesBucket{Time: x.Time, World: int(x.World), Experience: int(x.Experience), Observation: int(x.Observation)}
	}
	if agg.Documents != nil {
		n := int(*agg.Documents)
		resp.Documents = &n
	}
	writeModel(w, resp)
}
