//go:build integration

package runtime_test

// Engine-level append tests through the retain entry, with MockLLM and embeddings from the
// in-process hsfakellm.

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http/httptest"
	"reflect"
	"strings"
	"sync"
	"testing"

	"github.com/nkopylov/hindsight-go-port/internal/auth/apikey"
	"github.com/nkopylov/hindsight-go-port/internal/clock"
	"github.com/nkopylov/hindsight-go-port/internal/config"
	"github.com/nkopylov/hindsight-go-port/internal/db/dbtest"
	"github.com/nkopylov/hindsight-go-port/internal/db/pool"
	"github.com/nkopylov/hindsight-go-port/internal/db/schema"
	"github.com/nkopylov/hindsight-go-port/internal/embeddings"
	"github.com/nkopylov/hindsight-go-port/internal/engine"
	"github.com/nkopylov/hindsight-go-port/internal/harness/fakellm"
	"github.com/nkopylov/hindsight-go-port/internal/pyjson"
	"github.com/nkopylov/hindsight-go-port/internal/retain/entry"
	"github.com/nkopylov/hindsight-go-port/internal/retain/pipeline"
	"github.com/nkopylov/hindsight-go-port/internal/retain/runtime"
)

const appendSchema = "retain_append_it"

type appendEnv struct {
	t     *testing.T
	e     *engine.Engine
	rt    *runtime.Runtime
	entry *entry.Service
}

func openAppendEnv(t *testing.T, extraEnv ...string) *appendEnv {
	t.Helper()
	ctx := context.Background()
	fake, err := fakellm.New(fakellm.Options{})
	if err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(fake.Handler())
	t.Cleanup(srv.Close)
	environ := []string{
		"HINDSIGHT_API_DATABASE_SCHEMA=" + appendSchema,
		"HINDSIGHT_API_LLM_PROVIDER=mock",
		"HINDSIGHT_API_EMBEDDINGS_PROVIDER=openai",
		"HINDSIGHT_API_EMBEDDINGS_OPENAI_BASE_URL=" + srv.URL,
		"HINDSIGHT_API_EMBEDDINGS_OPENAI_API_KEY=test",
		"HINDSIGHT_API_ENABLE_AUTO_CONSOLIDATION=false",
	}
	environ = append(environ, extraEnv...)
	cfg, err := config.Load(environ)
	if err != nil {
		t.Fatal(err)
	}
	url := dbtest.URL(t)
	if _, err := schema.Startup(ctx, url, schema.Options{Schemas: []string{appendSchema}, Configured: appendSchema, Dim: 1536, RunMigrations: true}); err != nil {
		t.Fatal(err)
	}
	opts := pool.OptionsFromConfig(&cfg.Static, url, "test-model")
	opts.MinSize, opts.MaxSize = 1, 20
	p, err := pool.Open(ctx, opts)
	if err != nil {
		t.Fatal(err)
	}
	e := engine.New(cfg, p, apikey.None{Schema: appendSchema}, clock.Real{})
	t.Cleanup(e.Close)
	emb, err := embeddings.Open(ctx, &cfg.Static, environ)
	if err != nil {
		t.Fatal(err)
	}
	rt, err := runtime.New(e, clock.Real{}, emb, nil)
	if err != nil {
		t.Fatal(err)
	}
	svc, err := rt.Entry()
	if err != nil {
		t.Fatal(err)
	}
	return &appendEnv{t: t, e: e, rt: rt, entry: svc}
}

func (a *appendEnv) bank(name string) string {
	a.t.Helper()
	c, err := a.e.Pool.Acquire(context.Background())
	if err != nil {
		a.t.Fatal(err)
	}
	defer c.Release()
	if _, err := c.Exec(context.Background(), "DELETE FROM "+appendSchema+".banks WHERE bank_id = $1", name); err != nil {
		a.t.Fatal(err)
	}
	return name
}

func item(kv ...any) pipeline.Item {
	m := pyjson.NewOrderedMap()
	for i := 0; i < len(kv); i += 2 {
		m.Set(kv[i].(string), kv[i+1])
	}
	return m
}

func (a *appendEnv) retain(bankID string, items ...pipeline.Item) error {
	_, err := a.entry.RetainBatchAsync(context.Background(), entry.Request{BankID: bankID, Items: items, RC: &engine.RequestContext{Internal: true}})
	return err
}

func (a *appendEnv) appendTurn(bankID, documentID, body string) error {
	return a.retain(bankID, item("content", body, "document_id", documentID, "update_mode", "append"))
}

func (a *appendEnv) originalText(bankID, documentID string) string {
	a.t.Helper()
	c, err := a.e.Pool.Acquire(context.Background())
	if err != nil {
		a.t.Fatal(err)
	}
	defer c.Release()
	var text *string
	if err := c.QueryRow(context.Background(), "SELECT original_text FROM "+appendSchema+".documents WHERE bank_id = $1 AND id = $2",
		bankID, documentID).Scan(&text); err != nil {
		a.t.Fatal(err)
	}
	if text == nil {
		return ""
	}
	return *text
}

func (a *appendEnv) unitTexts(bankID, documentID string) string {
	a.t.Helper()
	c, err := a.e.Pool.Acquire(context.Background())
	if err != nil {
		a.t.Fatal(err)
	}
	defer c.Release()
	rows, err := c.Query(context.Background(), "SELECT text FROM "+appendSchema+".memory_units WHERE bank_id = $1 AND document_id = $2",
		bankID, documentID)
	if err != nil {
		a.t.Fatal(err)
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var s string
		if err := rows.Scan(&s); err != nil {
			a.t.Fatal(err)
		}
		out = append(out, s)
	}
	return strings.Join(out, " ")
}

func TestAppendUpstream(t *testing.T) {
	a := openAppendEnv(t)

	t.Run("test_concurrent_appends_keep_every_turn", func(t *testing.T) {
		bankID := a.bank("test_append_race")
		const doc = "conversation"
		if err := a.appendTurn(bankID, doc, "TURN_ONE Alice works at Google."); err != nil {
			t.Fatal(err)
		}
		var wg sync.WaitGroup
		errs := make(chan error, 4)
		wg.Add(4)
		go func() {
			defer wg.Done()
			for i := range 6 {
				if err := a.retain(bankID, item("content", fmt.Sprintf("Unrelated note %d about Erin.", i), "document_id", fmt.Sprintf("other-%d", i))); err != nil {
					errs <- err
					return
				}
			}
		}()
		for _, body := range []string{"TURN_TWO Bob works at Microsoft.", "TURN_THREE Carol works at Amazon.", "TURN_FOUR Dave works at Meta."} {
			go func() {
				defer wg.Done()
				if err := a.appendTurn(bankID, doc, body); err != nil {
					errs <- err
				}
			}()
		}
		wg.Wait()
		close(errs)
		for err := range errs {
			t.Fatal(err)
		}
		text := a.originalText(bankID, doc)
		var missing []string
		for _, m := range []string{"TURN_ONE", "TURN_TWO", "TURN_THREE", "TURN_FOUR"} {
			if !strings.Contains(text, m) {
				missing = append(missing, m)
			}
		}
		if len(missing) > 0 {
			t.Fatalf("appends lost %v; document is %q", missing, text)
		}
		stored := a.unitTexts(bankID, doc)
		if !strings.Contains(stored, "TURN_ONE") || !strings.Contains(stored, "TURN_FOUR") {
			t.Fatalf("turns missing from memories: %q", stored)
		}
	})

	t.Run("test_sequential_appends_are_unaffected", func(t *testing.T) {
		bankID := a.bank("test_append_sequential")
		const doc = "conversation"
		for _, m := range []string{"ONE", "TWO", "THREE"} {
			if err := a.appendTurn(bankID, doc, "TURN_"+m+" content here."); err != nil {
				t.Fatal(err)
			}
		}
		text := a.originalText(bankID, doc)
		i1, i2, i3 := strings.Index(text, "TURN_ONE"), strings.Index(text, "TURN_TWO"), strings.Index(text, "TURN_THREE")
		if i1 < 0 || i2 < 0 || i3 < 0 || !(i1 < i2 && i2 < i3) {
			t.Fatalf("document %q", text)
		}
	})

	t.Run("test_folded_json_array_appends_to_a_new_document_merge", func(t *testing.T) {
		bankID := a.bank("test_fold_json_new_doc")
		const doc = "conversation"
		turns := [][]map[string]string{
			{{"role": "user", "content": "TURN_ONE Alice works at Google."}},
			{{"role": "user", "content": "TURN_TWO Bob works at Microsoft."}},
		}
		var items []pipeline.Item
		for _, turn := range turns {
			b, err := json.Marshal(turn)
			if err != nil {
				t.Fatal(err)
			}
			items = append(items, item("content", string(b), "document_id", doc, "update_mode", "append"))
		}
		if err := a.retain(bankID, items...); err != nil {
			t.Fatal(err)
		}
		var got []map[string]string
		if err := json.Unmarshal([]byte(a.originalText(bankID, doc)), &got); err != nil {
			t.Fatalf("document is not one JSON array: %v", err)
		}
		if want := append(append([]map[string]string{}, turns[0]...), turns[1]...); !reflect.DeepEqual(got, want) {
			t.Fatalf("document %v, want %v", got, want)
		}
	})
}
