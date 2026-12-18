//go:build integration

package handlers

import (
	"fmt"
	"net/url"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nkopylov/hindsight-go-port/internal/db/fq"
	"github.com/nkopylov/hindsight-go-port/internal/ids"
)

func newCatchupRig(t *testing.T) (*webhookRig, string) {
	t.Helper()
	r := newWebhookRig(t, webhookDB(t))
	bank := newBankID("l5")
	if st, body := r.do("PUT", "/v1/default/banks/"+bank, map[string]any{}); st != 200 {
		t.Fatalf("create bank: %d %v", st, body)
	}
	return r, bank
}

// Upstream test_operation_status.py::test_operations_report_start_and_end (651d57f60).
func TestOperationsReportStartAndEnd(t *testing.T) {
	r, bank := newCatchupRig(t)
	ops := fq.TableExplicit("async_operations", webhookTenant)
	claimed := time.Date(2026, 1, 15, 10, 31, 0, 0, time.UTC)
	ended := time.Date(2026, 1, 15, 10, 33, 0, 0, time.UTC)

	done := ids.NewUUID()
	r.exec(`INSERT INTO `+ops+` (operation_id, bank_id, operation_type, status, claimed_at, completed_at)
		VALUES ($1, $2, 'consolidation', 'completed', $3, $4)`, done, bank, claimed, ended)
	queued := ids.NewUUID()
	r.exec(`INSERT INTO `+ops+` (operation_id, bank_id, operation_type, status) VALUES ($1, $2, 'retain', 'pending')`, queued, bank)
	parent := ids.NewUUID()
	r.exec(`INSERT INTO `+ops+` (operation_id, bank_id, operation_type, status, result_metadata)
		VALUES ($1, $2, 'batch_retain', 'processing', '{"is_parent": true}'::jsonb)`, parent, bank)
	for _, off := range []int{5, 2} {
		r.exec(`INSERT INTO `+ops+` (operation_id, bank_id, operation_type, status, result_metadata, claimed_at)
			VALUES ($1, $2, 'retain', 'processing', $3::jsonb, $4)`, ids.NewUUID(), bank,
			`{"parent_operation_id": "`+parent.String()+`"}`, claimed.Add(time.Duration(off)*time.Minute))
	}

	st, body := r.do("GET", "/v1/default/banks/"+bank+"/operations", nil)
	if st != 200 {
		t.Fatalf("list: %d %v", st, body)
	}
	byID := map[string]map[string]any{}
	for _, o := range body["operations"].([]any) {
		m := o.(map[string]any)
		byID[m["id"].(string)] = m
	}
	at := func(s any) time.Time {
		v, err := time.Parse(time.RFC3339Nano, s.(string))
		if err != nil {
			t.Fatal(err)
		}
		return v
	}
	if got := byID[done.String()]; !at(got["started_at"]).Equal(claimed) || !at(got["completed_at"]).Equal(ended) {
		t.Errorf("done in list: %v", got)
	}
	if got := byID[queued.String()]; got["started_at"] != nil || got["completed_at"] != nil {
		t.Errorf("queued in list: %v", got)
	}
	if got := byID[parent.String()]; got["started_at"] != nil {
		t.Errorf("parent in list: %v", got)
	}

	_, one := r.do("GET", "/v1/default/banks/"+bank+"/operations/"+done.String(), nil)
	if !at(one["started_at"]).Equal(claimed) || !at(one["completed_at"]).Equal(ended) {
		t.Errorf("done single read: %v", one)
	}
	_, one = r.do("GET", "/v1/default/banks/"+bank+"/operations/"+queued.String(), nil)
	if one["started_at"] != nil {
		t.Errorf("queued single read: %v", one)
	}
	_, one = r.do("GET", "/v1/default/banks/"+bank+"/operations/"+parent.String(), nil)
	if !at(one["started_at"]).Equal(claimed.Add(2 * time.Minute)) {
		t.Errorf("parent single read: %v", one)
	}
}

// bankWithTies is test_document_list_cursor.py's fixture: nine documents in groups of three that
// share both timestamps, so only id orders a group.
func bankWithTies(t *testing.T) (*webhookRig, string) {
	r, bank := newCatchupRig(t)
	base := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	for i := range 9 {
		at := base.Add(-time.Duration(i/3) * time.Minute)
		r.exec(`INSERT INTO `+fq.StoreTableExplicit("documents", webhookTenant)+` (id, bank_id, original_text, content_hash, created_at, updated_at)
			VALUES ($1, $2, 'text', $1, $3, $3)`, fmt.Sprintf("doc-%d", i), bank, at)
	}
	return r, bank
}

func docWalk(t *testing.T, r *webhookRig, bank string, params url.Values, between func()) []map[string]any {
	t.Helper()
	var pages []map[string]any
	cursor := ""
	for {
		q := url.Values{"limit": {"2"}}
		for k, v := range params {
			q[k] = v
		}
		if cursor != "" {
			q.Set("cursor", cursor)
		}
		st, body := r.do("GET", "/v1/default/banks/"+bank+"/documents?"+q.Encode(), nil)
		if st != 200 {
			t.Fatalf("page %d: %d %v", len(pages), st, body)
		}
		pages = append(pages, body)
		next, _ := body["next_cursor"].(string)
		if next == "" {
			return pages
		}
		cursor = next
		if between != nil {
			between()
		}
	}
}

func docOrder(t *testing.T, r *webhookRig, bank string, params url.Values) []string {
	t.Helper()
	q := url.Values{"limit": {"100"}}
	for k, v := range params {
		q[k] = v
	}
	_, body := r.do("GET", "/v1/default/banks/"+bank+"/documents?"+q.Encode(), nil)
	return itemIDs(body)
}

func walkIDs(pages []map[string]any) []string {
	var out []string
	for _, p := range pages {
		out = append(out, itemIDs(p)...)
	}
	return out
}

// Upstream test_document_list_cursor.py (f913d3434).
func TestDocumentListCursor(t *testing.T) {
	r, bank := bankWithTies(t)
	t.Run("walk returns every document once in listing order", func(t *testing.T) {
		pages := docWalk(t, r, bank, nil, nil)
		ids := walkIDs(pages)
		if !slices.Equal(ids, docOrder(t, r, bank, nil)) || len(ids) != 9 {
			t.Fatalf("walk %v", ids)
		}
		for _, p := range pages {
			if p["total"] != float64(9) {
				t.Errorf("total %v", p["total"])
			}
		}
		if pages[len(pages)-1]["next_cursor"] != nil {
			t.Errorf("last page cursor %v", pages[len(pages)-1]["next_cursor"])
		}
	})
	t.Run("walk follows a time window", func(t *testing.T) {
		w := url.Values{"time_field": {"created_at"}, "start_date": {"2025-01-01T00:00:00Z"}}
		if got, want := walkIDs(docWalk(t, r, bank, w, nil)), docOrder(t, r, bank, w); !slices.Equal(got, want) {
			t.Fatalf("walk %v, offset order %v", got, want)
		}
	})
	t.Run("cursor we did not issue is a 400", func(t *testing.T) {
		for _, c := range []string{"not-a-cursor", "eyJzZXJ2ZWQiOiAxfQ==",
			"eyJzZXJ2ZWQiOiAtNSwgInRvdGFsIjogOSwgImFmdGVyIjogWyIyMDI2LTAxLTAxVDAwOjAwOjAwKzAwOjAwIiwgIjIwMjYtMDEtMDFUMDA6MDA6MDArMDA6MDAiLCAiZG9jLTAiXX0="} {
			st, body := r.do("GET", "/v1/default/banks/"+bank+"/documents?"+url.Values{"cursor": {c}}.Encode(), nil)
			if d, _ := body["detail"].(string); st != 400 || !strings.Contains(d, "cursor") {
				t.Errorf("%s: %d %v", c, st, body)
			}
		}
	})
	t.Run("cursor and offset together is a 400", func(t *testing.T) {
		_, first := r.do("GET", "/v1/default/banks/"+bank+"/documents?limit=2", nil)
		q := url.Values{"limit": {"2"}, "offset": {"2"}, "cursor": {first["next_cursor"].(string)}}
		if st, body := r.do("GET", "/v1/default/banks/"+bank+"/documents?"+q.Encode(), nil); st != 400 {
			t.Errorf("%d %v", st, body)
		}
	})
	t.Run("cursor from another ordering is a 400", func(t *testing.T) {
		_, windowed := r.do("GET", "/v1/default/banks/"+bank+"/documents?limit=2&time_field=created_at", nil)
		q := url.Values{"limit": {"2"}, "cursor": {windowed["next_cursor"].(string)}}
		st, body := r.do("GET", "/v1/default/banks/"+bank+"/documents?"+q.Encode(), nil)
		if d, _ := body["detail"].(string); st != 400 || !strings.Contains(d, "time_field") {
			t.Errorf("%d %v", st, body)
		}
	})
	t.Run("a document deleted behind the cursor does not skip a live one", func(t *testing.T) {
		r, bank := bankWithTies(t)
		expected := docOrder(t, r, bank, nil)
		deleted := false
		pages := docWalk(t, r, bank, nil, func() {
			if !deleted {
				deleted = true
				r.exec(`DELETE FROM `+fq.StoreTableExplicit("documents", webhookTenant)+` WHERE bank_id = $1 AND id = $2`, bank, expected[0])
			}
		})
		if got := walkIDs(pages); !slices.Equal(got, expected) {
			t.Fatalf("walk %v, want %v", got, expected)
		}
	})
}

// Upstream test_list_documents.py::test_list_documents_tag_groups (a8778f4a7).
func TestListDocumentsTagGroups(t *testing.T) {
	r, bank := newCatchupRig(t)
	for id, tags := range map[string]string{"reviewed-a": "{reviewed,user:x,topic:a}", "mine-b": "{user:me,topic:b}",
		"reviewed-c": "{reviewed,topic:c}", "other-a": "{user:x,topic:a}"} {
		r.exec(`INSERT INTO `+fq.StoreTableExplicit("documents", webhookTenant)+` (id, bank_id, original_text, content_hash, tags)
			VALUES ($1, $2, 'text', $1, $3::varchar[])`, id, bank, tags)
	}
	groups := `[{"tags": ["reviewed", "user:me"], "match": "any_strict"}, {"tags": ["topic:a", "topic:b"], "match": "any_strict"}]`
	path := "/v1/default/banks/" + bank + "/documents?"
	st, body := r.do("GET", path+url.Values{"tag_groups": {groups}}.Encode(), nil)
	got := itemIDs(body)
	slices.Sort(got)
	if st != 200 || !slices.Equal(got, []string{"mine-b", "reviewed-a"}) || body["total"] != float64(2) {
		t.Fatalf("%d %v", st, body)
	}
	if st, body := r.do("GET", path+url.Values{"tag_groups": {groups}, "tags": {"reviewed"}}.Encode(), nil); st != 400 {
		t.Errorf("with tags: %d %v", st, body)
	}
	if st, body := r.do("GET", path+url.Values{"tag_groups": {"not json"}}.Encode(), nil); st != 400 {
		t.Errorf("not json: %d %v", st, body)
	}
}

func (r *webhookRig) insertFact(bank, text string) string {
	r.t.Helper()
	id := ids.NewUUID()
	r.exec(`INSERT INTO `+fq.StoreTableExplicit("memory_units", webhookTenant)+` (id, bank_id, text, fact_type, event_date)
		VALUES ($1, $2, $3, 'world', now())`, id, bank, text)
	return id.String()
}

// Upstream test_curation_http.py::test_get_memories_by_id_over_http (d567b4207).
func TestGetMemoriesByIDOverHTTP(t *testing.T) {
	r, bank := newCatchupRig(t)
	first := r.insertFact(bank, "srv-04 runs PostgreSQL 14.")
	second := r.insertFact(bank, "srv-05 runs Redis 7.")
	absent := ids.NewUUID().String()
	path := "/v1/default/banks/" + bank + "/memories/get"

	st, body := r.do("POST", path, map[string]any{"ids": []string{first, absent, second, first}})
	if st != 200 {
		t.Fatalf("%d %v", st, body)
	}
	items := body["items"].(map[string]any)
	if len(items) != 2 || items[first] == nil || items[second] == nil {
		t.Errorf("items %v", items)
	}
	if m := body["missing"].([]any); len(m) != 1 || m[0] != absent {
		t.Errorf("missing %v", m)
	}
	_, single := r.do("GET", "/v1/default/banks/"+bank+"/memories/"+first, nil)
	if fmt.Sprint(items[first]) != fmt.Sprint(single) {
		t.Errorf("batch item %v, single %v", items[first], single)
	}
	if st, _ := r.do("POST", path, map[string]any{"ids": []string{first, "not-a-uuid"}}); st != 400 {
		t.Errorf("malformed id: %d", st)
	}
	many := make([]string, 101)
	for i := range many {
		many[i] = ids.NewUUID().String()
	}
	if st, _ := r.do("POST", path, map[string]any{"ids": many}); st != 422 {
		t.Errorf("101 ids: %d", st)
	}
	if st, _ := r.do("POST", path, map[string]any{"ids": []string{}}); st != 422 {
		t.Errorf("no ids: %d", st)
	}
	if st, _ := r.do("POST", "/v1/default/banks/no-such-"+bank+"/memories/get", map[string]any{"ids": []string{first}}); st != 404 {
		t.Errorf("unknown bank: %d", st)
	}
}
