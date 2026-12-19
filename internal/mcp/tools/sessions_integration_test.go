//go:build integration

package tools

import (
	"context"
	"strings"
	"testing"

	"github.com/nkopylov/hindsight-go-port/internal/auth/apikey"
	"github.com/nkopylov/hindsight-go-port/internal/banks"
	"github.com/nkopylov/hindsight-go-port/internal/clock"
	"github.com/nkopylov/hindsight-go-port/internal/config"
	"github.com/nkopylov/hindsight-go-port/internal/db/dbtest"
	"github.com/nkopylov/hindsight-go-port/internal/db/pool"
	"github.com/nkopylov/hindsight-go-port/internal/db/schema"
	"github.com/nkopylov/hindsight-go-port/internal/engine"
	"github.com/nkopylov/hindsight-go-port/internal/ids"
	"github.com/nkopylov/hindsight-go-port/internal/pyjson"
	"github.com/nkopylov/hindsight-go-port/internal/sessions"
)

func field2(v any, k string) any { return field(v.(*pyjson.OrderedMap), k) }

// TestSessionToolsListSearchAndReadWithinLimits ports
// test_mcp_session_tools_list_search_and_read_within_hatchery_limits and the tool half of
// test_sessions_turned_off_routes_answer_404_and_mcp_tools_refuse (test_sessions.py).
func TestSessionToolsListSearchAndReadWithinLimits(t *testing.T) {
	ctx := context.Background()
	url := dbtest.URL(t)
	if _, err := schema.Startup(ctx, url, schema.Options{Schemas: []string{"public"}, Configured: "public", Dim: 3, RunMigrations: true}); err != nil {
		t.Fatal(err)
	}
	pl, err := pool.Open(ctx, pool.Options{URL: url, MinSize: 1, MaxSize: 2})
	if err != nil {
		t.Fatal(err)
	}
	cfg, err := config.Load(nil)
	if err != nil {
		t.Fatal(err)
	}
	e := engine.New(cfg, pl, apikey.None{Schema: "public"}, clock.Real{})
	t.Cleanup(e.Close)
	svc := sessions.New(e, banks.New(e), nil)
	rc := &engine.RequestContext{}
	bank := "sess-" + ids.NewUUID().String()[:8]
	callID := "c"
	if _, err := svc.Append(ctx, rc, bank, "s1", sessions.AppendRequest{Messages: []sessions.Message{
		{ID: "1", Role: "user", Content: "Why is the deploy slow?"},
		{ID: "2", Role: "tool", ToolCallID: &callID, Content: strings.Repeat("x", 40000)},
		{ID: "3", Role: "assistant", Content: "The deploy waits on the cache warmup."},
	}}); err != nil {
		t.Fatal(err)
	}
	st := &SessionTools{Reader: svc, Enabled: true}

	listed, err := st.List(ctx, rc, bank, nil, nil, nil, 500)
	if err != nil {
		t.Fatal(err)
	}
	l := field2(listed, "sessions").([]any)
	if len(l) != 1 || field2(l[0], "session_id") != "s1" || field2(listed, "next_cursor") != nil {
		t.Fatalf("listed %v", listed)
	}
	role := "assistant"
	found, err := st.Search(ctx, rc, bank, "deploy warmup", nil, nil, nil, &role, 25)
	if err != nil {
		t.Fatal(err)
	}
	hits := field2(found, "hits").([]any)
	if len(hits) != 1 || field2(hits[0], "session_id") != "s1" || field2(hits[0], "seq") != int64(3) {
		t.Fatalf("hits %v", hits)
	}
	read, err := st.Get(ctx, rc, bank, "s1", 1, nil, 500)
	if err != nil {
		t.Fatal(err)
	}
	turns := field2(read, "turns").([]any)
	if len(turns) != 3 || field2(read, "more") != false || field2(read, "truncated") != true {
		t.Fatalf("read %v", read)
	}
	if field2(turns[1], "truncated") != true || len(field2(turns[1], "content").(string)) >= 32768 {
		t.Fatal("the long output is not cut")
	}
	if field2(turns[2], "content") != "The deploy waits on the cache warmup." {
		t.Fatalf("turn 3 %v", turns[2])
	}
	if _, err := st.Get(ctx, rc, bank, "nope", 1, nil, 60); err == nil || !strings.Contains(err.Error(), "not found") {
		t.Fatalf("missing session: %v", err)
	}
	bad := "last tuesday"
	if _, err := st.List(ctx, rc, bank, &bad, nil, nil, 50); err == nil || !strings.HasPrefix(err.Error(), "start_date: Invalid timestamp format 'last tuesday'") {
		t.Fatalf("bad date: %v", err)
	}
	badEnd := "2026-13-45"
	if _, err := st.Search(ctx, rc, bank, "deploy", nil, nil, &badEnd, nil, 25); err == nil || !strings.HasPrefix(err.Error(), "end_date: Invalid timestamp format") {
		t.Fatalf("bad end: %v", err)
	}
	cursor := "page-2"
	if _, err := st.List(ctx, rc, bank, nil, nil, &cursor, 50); err == nil || err.Error() != "cursor: 'page-2' is not a cursor; pass the next_cursor of the previous page" {
		t.Fatalf("bad cursor: %v", err)
	}
	off := &SessionTools{Reader: svc}
	if _, err := off.List(ctx, rc, bank, nil, nil, nil, 10); err == nil || !strings.Contains(err.Error(), "not enabled") {
		t.Fatalf("sessions off: %v", err)
	}
}
