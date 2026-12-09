//go:build integration

package worker_test

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/nkopylov/hindsight-go-port/internal/auth/apikey"
	"github.com/nkopylov/hindsight-go-port/internal/clock"
	"github.com/nkopylov/hindsight-go-port/internal/config"
	"github.com/nkopylov/hindsight-go-port/internal/db/dbtest"
	"github.com/nkopylov/hindsight-go-port/internal/db/pool"
	"github.com/nkopylov/hindsight-go-port/internal/db/schema"
	"github.com/nkopylov/hindsight-go-port/internal/embeddings"
	"github.com/nkopylov/hindsight-go-port/internal/engine"
	"github.com/nkopylov/hindsight-go-port/internal/httpapi/handlers"
	"github.com/nkopylov/hindsight-go-port/internal/ids"
	"github.com/nkopylov/hindsight-go-port/internal/metrics"
)

const opsSchema = "worker_opstatus_it"

type opsEnv struct {
	t   *testing.T
	db  *pool.Pool
	srv *httptest.Server
}

func openOpsEnv(t *testing.T) *opsEnv {
	t.Helper()
	ctx := context.Background()
	url := dbtest.URL(t)
	if _, err := schema.Startup(ctx, url, schema.Options{Schemas: []string{opsSchema}, Configured: opsSchema, Dim: 1536, RunMigrations: true}); err != nil {
		t.Fatal(err)
	}
	env := []string{"HINDSIGHT_API_DATABASE_URL=" + url, "HINDSIGHT_API_DATABASE_SCHEMA=" + opsSchema,
		"HINDSIGHT_API_EMBEDDINGS_PROVIDER=openai", "HINDSIGHT_API_EMBEDDINGS_OPENAI_API_KEY=dummy",
		"HINDSIGHT_API_EMBEDDINGS_OPENAI_BASE_URL=http://127.0.0.1:1/v1", "HINDSIGHT_API_EMBEDDINGS_OPENAI_DIMENSIONS=1536",
		"HINDSIGHT_API_RERANKER_PROVIDER=rrf", "HINDSIGHT_API_LLM_PROVIDER=mock"}
	cfg, err := config.Load(env)
	if err != nil {
		t.Fatal(err)
	}
	emb, err := embeddings.FromConfig(&cfg.Static, env)
	if err != nil {
		t.Fatal(err)
	}
	opts := pool.OptionsFromConfig(&cfg.Static, url, "ops-upstream")
	opts.MinSize, opts.MaxSize = 1, 8
	p, err := pool.Open(ctx, opts)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(p.Close)
	s, err := handlers.New(handlers.Deps{Engine: engine.New(cfg, p, apikey.None{Schema: opsSchema}, clock.Real{}), Config: cfg,
		Metrics: metrics.New(), Started: clock.MonoNow(), Embeddings: emb})
	if err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(s.Handler())
	t.Cleanup(srv.Close)
	t.Cleanup(s.Drain)
	return &opsEnv{t: t, db: p, srv: srv}
}

func (e *opsEnv) exec(sql string, args ...any) {
	e.t.Helper()
	c, err := e.db.Acquire(context.Background())
	if err != nil {
		e.t.Fatal(err)
	}
	defer c.Release()
	if _, err := c.Exec(context.Background(), sql, args...); err != nil {
		e.t.Fatal(err)
	}
}

func (e *opsEnv) status(opID string) string {
	e.t.Helper()
	c, err := e.db.Acquire(context.Background())
	if err != nil {
		e.t.Fatal(err)
	}
	defer c.Release()
	var s string
	if err := c.QueryRow(context.Background(), `SELECT status FROM `+opsSchema+`.async_operations WHERE operation_id = $1`, opID).Scan(&s); err != nil {
		e.t.Fatal(err)
	}
	return s
}

func (e *opsEnv) bank(name string) string {
	e.t.Helper()
	e.exec(`INSERT INTO `+opsSchema+`.banks (bank_id) VALUES ($1) ON CONFLICT (bank_id) DO NOTHING`, name)
	return name
}

func (e *opsEnv) insertOp(bankID, status string) string {
	e.t.Helper()
	id := ids.NewUUID().String()
	e.exec(`INSERT INTO `+opsSchema+`.async_operations (operation_id, bank_id, operation_type, status, task_payload)
		VALUES ($1, $2, 'retain', $3, '{"test": true}'::jsonb)`, id, bankID, status)
	return id
}

type opsResp struct {
	code int
	body map[string]any
}

func (e *opsEnv) do(method, path string) opsResp {
	e.t.Helper()
	req, err := http.NewRequest(method, e.srv.URL+path, nil)
	if err != nil {
		e.t.Fatal(err)
	}
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		e.t.Fatal(err)
	}
	defer func() { _ = res.Body.Close() }()
	raw, err := io.ReadAll(res.Body)
	if err != nil {
		e.t.Fatal(err)
	}
	out := opsResp{code: res.StatusCode}
	if err := json.Unmarshal(raw, &out.body); err != nil {
		e.t.Fatalf("%s %s: %d %s", method, path, res.StatusCode, raw)
	}
	return out
}

func (r opsResp) ops(t *testing.T) []map[string]any {
	t.Helper()
	list, ok := r.body["operations"].([]any)
	if !ok {
		t.Fatalf("no operations list in %v", r.body)
	}
	out := make([]map[string]any, len(list))
	for i, v := range list {
		out[i] = v.(map[string]any)
	}
	return out
}

func opsPath(bankID string, rest ...string) string {
	return "/v1/default/banks/" + bankID + "/operations" + strings.Join(rest, "")
}

// TestOperationStatusUpstream ports the upstream operation status, cancel, retry and delete
// tests over the HTTP routes.
func TestOperationStatusUpstream(t *testing.T) {
	e := openOpsEnv(t)
	n := 0
	newBank := func() string { n++; return e.bank(fmt.Sprintf("op_status_test_%d", n)) }
	statuses := func(t *testing.T, r opsResp) map[string]string {
		m := map[string]string{}
		for _, op := range r.ops(t) {
			m[op["id"].(string)] = op["status"].(string)
		}
		return m
	}

	t.Run("list_operations_returns_processing_status", func(t *testing.T) {
		b := newBank()
		pending, processing := e.insertOp(b, "pending"), e.insertOp(b, "processing")
		r := e.do("GET", opsPath(b))
		if r.code != 200 {
			t.Fatal(r.code)
		}
		got := statuses(t, r)
		if got[pending] != "pending" || got[processing] != "processing" {
			t.Fatalf("statuses %v", got)
		}
	})

	for _, tc := range []struct{ name, filter, other string }{
		{"list_operations_filter_by_processing", "processing", "pending"},
		{"list_operations_filter_by_pending_excludes_processing", "pending", "processing"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			b := newBank()
			var want string
			for _, s := range []string{"pending", "processing"} {
				id := e.insertOp(b, s)
				if s == tc.filter {
					want = id
				}
			}
			ops := e.do("GET", opsPath(b, "?status="+tc.filter)).ops(t)
			if len(ops) != 1 || ops[0]["id"] != want || ops[0]["status"] != tc.filter {
				t.Fatalf("ops %v", ops)
			}
		})
	}

	t.Run("get_operation_returns_processing_status", func(t *testing.T) {
		b := newBank()
		id := e.insertOp(b, "processing")
		r := e.do("GET", opsPath(b, "/", id))
		if r.code != 200 || r.body["status"] != "processing" || r.body["operation_id"] != id {
			t.Fatalf("%d %v", r.code, r.body)
		}
	})

	t.Run("all_statuses_returned_correctly", func(t *testing.T) {
		b := newBank()
		all := []string{"pending", "processing", "completed", "failed", "cancelled"}
		ids := map[string]string{}
		for _, s := range all {
			ids[s] = e.insertOp(b, s)
		}
		got := statuses(t, e.do("GET", opsPath(b)))
		for _, s := range all {
			if got[ids[s]] != s {
				t.Errorf("list: %s is %q", s, got[ids[s]])
			}
			if r := e.do("GET", opsPath(b, "/", ids[s])); r.code != 200 || r.body["status"] != s {
				t.Errorf("get: %s is %d %v", s, r.code, r.body["status"])
			}
		}
	})

	t.Run("cancel_sets_cancelled_status", func(t *testing.T) {
		b := newBank()
		id := e.insertOp(b, "pending")
		if r := e.do("DELETE", opsPath(b, "/", id)); r.code != 200 || r.body["success"] != true {
			t.Fatalf("%d %v", r.code, r.body)
		}
		if r := e.do("GET", opsPath(b, "/", id)); r.body["status"] != "cancelled" {
			t.Fatalf("status %v", r.body["status"])
		}
		ops := e.do("GET", opsPath(b, "?status=cancelled")).ops(t)
		if len(ops) != 1 || ops[0]["id"] != id {
			t.Fatalf("ops %v", ops)
		}
	})

	t.Run("retry_cancelled_operation", func(t *testing.T) {
		b := newBank()
		id := e.insertOp(b, "cancelled")
		if r := e.do("POST", opsPath(b, "/", id, "/retry")); r.code != 200 || r.body["success"] != true {
			t.Fatalf("%d %v", r.code, r.body)
		}
		if r := e.do("GET", opsPath(b, "/", id)); r.body["status"] != "pending" {
			t.Fatalf("status %v", r.body["status"])
		}
	})

	t.Run("fresh_terminal_operation_keeps_payload_and_remains_retryable", func(t *testing.T) {
		for _, terminal := range []string{"failed", "cancelled"} {
			b := newBank()
			id := e.insertOp(b, terminal)
			payload := func() bool {
				c, err := e.db.Acquire(context.Background())
				if err != nil {
					t.Fatal(err)
				}
				defer c.Release()
				var has bool
				if err := c.QueryRow(context.Background(), `SELECT task_payload IS NOT NULL FROM `+opsSchema+`.async_operations WHERE operation_id = $1`, id).Scan(&has); err != nil {
					t.Fatal(err)
				}
				return has
			}
			if e.status(id) != terminal || !payload() {
				t.Fatalf("%s: before retry", terminal)
			}
			if r := e.do("POST", opsPath(b, "/", id, "/retry")); r.code != 200 {
				t.Fatalf("%s: retry %d %v", terminal, r.code, r.body)
			}
			if e.status(id) != "pending" || !payload() {
				t.Fatalf("%s: after retry %s", terminal, e.status(id))
			}
		}
	})

	t.Run("retry_does_not_acknowledge_operation_deleted_by_cleanup", func(t *testing.T) {
		b := newBank()
		id := e.insertOp(b, "failed")
		ctx := context.Background()
		c, err := e.db.Acquire(ctx)
		if err != nil {
			t.Fatal(err)
		}
		defer c.Release()
		done := make(chan opsResp, 1)
		err = c.Transaction(ctx, func(ctx context.Context) error {
			if _, err := c.Exec(ctx, `SELECT operation_id FROM `+opsSchema+`.async_operations WHERE operation_id = $1 FOR UPDATE`, id); err != nil {
				return err
			}
			go func() { done <- e.do("POST", opsPath(b, "/", id, "/retry")) }()
			waitForLockWait(t, e.db)
			_, err := c.Exec(ctx, `DELETE FROM `+opsSchema+`.async_operations WHERE operation_id = $1`, id)
			return err
		})
		if err != nil {
			t.Fatal(err)
		}
		if r := <-done; r.code != 404 {
			t.Fatalf("retry of a pruned row: %d %v", r.code, r.body)
		}
	})

	t.Run("retry_rejects_non_retriable_statuses", func(t *testing.T) {
		b := newBank()
		for _, s := range []string{"pending", "processing", "completed"} {
			id := e.insertOp(b, s)
			if r := e.do("POST", opsPath(b, "/", id, "/retry")); r.code != 409 {
				t.Errorf("%s: %d", s, r.code)
			}
		}
	})

	t.Run("retry_rejects_batch_retain_parent", func(t *testing.T) {
		b := newBank()
		id := ids.NewUUID().String()
		e.exec(`INSERT INTO `+opsSchema+`.async_operations (operation_id, bank_id, operation_type, status, task_payload)
			VALUES ($1, $2, 'batch_retain', 'failed', NULL)`, id, b)
		r := e.do("POST", opsPath(b, "/", id, "/retry"))
		detail, _ := r.body["detail"].(string)
		if r.code != 409 || !strings.Contains(detail, "batch_retain parent") || !strings.Contains(strings.ToLower(detail), "delete") {
			t.Fatalf("%d %v", r.code, r.body)
		}
		if s := e.status(id); s != "failed" {
			t.Fatalf("row changed to %s", s)
		}
		if r := e.do("DELETE", opsPath(b, "/", id, "/delete")); r.code != 200 {
			t.Fatalf("delete %d %v", r.code, r.body)
		}
	})

	t.Run("cancel_rejects_terminal_operations", func(t *testing.T) {
		b := newBank()
		for _, s := range []string{"completed", "failed", "cancelled"} {
			id := e.insertOp(b, s)
			if r := e.do("DELETE", opsPath(b, "/", id)); r.code != 409 {
				t.Errorf("%s: %d", s, r.code)
			}
		}
	})

	t.Run("cancel_processing_operation", func(t *testing.T) {
		b := newBank()
		id := e.insertOp(b, "processing")
		if r := e.do("DELETE", opsPath(b, "/", id)); r.code != 200 || r.body["success"] != true {
			t.Fatalf("%d %v", r.code, r.body)
		}
		if r := e.do("GET", opsPath(b, "/", id)); r.body["status"] != "cancelled" {
			t.Fatalf("status %v", r.body["status"])
		}
		if r := e.do("POST", opsPath(b, "/", id, "/retry")); r.code != 200 {
			t.Fatalf("retry %d %v", r.code, r.body)
		}
	})

	t.Run("cancelling_last_child_terminalises_parent", func(t *testing.T) {
		b := newBank()
		parent := ids.NewUUID().String()
		e.exec(`INSERT INTO `+opsSchema+`.async_operations (operation_id, bank_id, operation_type, status, result_metadata)
			VALUES ($1, $2, 'batch_retain', 'processing', '{"is_parent": true}'::jsonb)`, parent, b)
		var children []string
		for _, s := range []string{"completed", "processing"} {
			id := ids.NewUUID().String()
			e.exec(`INSERT INTO `+opsSchema+`.async_operations (operation_id, bank_id, operation_type, status, result_metadata)
				VALUES ($1, $2, 'retain', $3, $4::jsonb)`, id, b, s, fmt.Sprintf(`{"parent_operation_id": "%s"}`, parent))
			children = append(children, id)
		}
		if r := e.do("DELETE", opsPath(b, "/", children[1])); r.code != 200 {
			t.Fatalf("%d %v", r.code, r.body)
		}
		if s := e.status(parent); s != "cancelled" {
			t.Fatalf("parent left %s", s)
		}
	})

	t.Run("delete_removes_terminal_operation", func(t *testing.T) {
		b := newBank()
		id := e.insertOp(b, "failed")
		if r := e.do("DELETE", opsPath(b, "/", id, "/delete")); r.code != 200 || r.body["success"] != true {
			t.Fatalf("%d %v", r.code, r.body)
		}
		if r := e.do("GET", opsPath(b, "/", id)); r.code != 200 || r.body["status"] != "not_found" {
			t.Fatalf("%d %v", r.code, r.body)
		}
		if ops := e.do("GET", opsPath(b, "?status=failed")).ops(t); len(ops) != 0 {
			t.Fatalf("ops %v", ops)
		}
	})

	t.Run("delete_rejects_non_terminal_statuses", func(t *testing.T) {
		b := newBank()
		for _, s := range []string{"pending", "processing"} {
			id := e.insertOp(b, s)
			if r := e.do("DELETE", opsPath(b, "/", id, "/delete")); r.code != 409 {
				t.Errorf("%s: %d", s, r.code)
			}
		}
	})

	t.Run("delete_wrong_bank_returns_404", func(t *testing.T) {
		a := newBank()
		other := e.bank(a + "_other")
		id := e.insertOp(a, "failed")
		if r := e.do("DELETE", opsPath(other, "/", id, "/delete")); r.code != 404 {
			t.Fatalf("%d %v", r.code, r.body)
		}
		if r := e.do("GET", opsPath(a, "/", id)); r.code != 200 || r.body["status"] != "failed" {
			t.Fatalf("%d %v", r.code, r.body)
		}
	})
}

// TestOperationReadsShareFieldNames: the list and the single read carry the same id, type and
// mental model fields.
func TestOperationReadsShareFieldNames(t *testing.T) {
	e := openOpsEnv(t)
	b := e.bank("test-op-shape")
	id := ids.NewUUID().String()
	e.exec(`INSERT INTO `+opsSchema+`.async_operations (operation_id, bank_id, operation_type, status, result_metadata)
		VALUES ($1, $2, 'refresh_mental_model', 'completed', '{"mental_model_id": "mm-1"}'::jsonb)`, id, b)
	listed := e.do("GET", opsPath(b)).ops(t)[0]
	single := e.do("GET", opsPath(b, "/", id)).body
	for _, k := range []string{"id", "operation_id", "task_type", "operation_type", "mental_model_id"} {
		if fmt.Sprint(listed[k]) != fmt.Sprint(single[k]) {
			t.Errorf("%s: list=%v single=%v", k, listed[k], single[k])
		}
	}
	if single["id"] != id || single["task_type"] != "refresh_mental_model" || single["mental_model_id"] != "mm-1" {
		t.Fatalf("single %v", single)
	}
}

func waitForLockWait(t *testing.T, db *pool.Pool) {
	t.Helper()
	ctx := context.Background()
	wall := clock.Real{}
	deadline := wall.Now().Add(10 * time.Second)
	for wall.Now().Before(deadline) {
		c, err := db.Acquire(ctx)
		if err != nil {
			t.Fatal(err)
		}
		var n int
		err = c.QueryRow(ctx, `SELECT count(*) FROM pg_stat_activity WHERE wait_event_type = 'Lock' AND datname = current_database()`).Scan(&n)
		c.Release()
		if err != nil {
			t.Fatal(err)
		}
		if n > 0 {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatal("the retry never waited on the row lock")
}
