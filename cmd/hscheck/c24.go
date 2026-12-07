package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"mime/multipart"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/nkopylov/hindsight-go-port/internal/clock"
)

// C24 (12 import, 13 §4.1, 17 §3.3): a bank import (/transfer/import, the BEIR SciFact archive of
// hindsight-system-evals) into a host bank with default observations. Is a consolidation queued, and
// does anything call the chat model? The answer sets up the eval banks of P0.25 (H-12).

const c24Archive = "reference/hindsight-system-evals/fixtures/beir-scifact-bank.zip"

type c24Variant struct {
	Name       string           `json:"name"`
	Profile    string           `json:"profile"`
	HostConfig string           `json:"host_config_patch,omitempty"`
	Query      string           `json:"extra_query,omitempty"`
	Host       string           `json:"host_bank"`
	Target     string           `json:"target_bank"`
	Submit     *exchange        `json:"submit"`
	Seconds    float64          `json:"import_seconds"`
	Operations map[string]int64 `json:"operations"`   // bank|type|status -> n
	LLMTrace   map[string]int64 `json:"llm_requests"` // bank|operation|scope|provider -> n
	Units      map[string]int64 `json:"target_units_by_fact_type"`
	// chat requests the server sent upstream after startup (exact profile: answered 403, as --chat=deny)
	ChatUpstream int             `json:"chat_requests_upstream"`
	Embeddings   int             `json:"embedding_requests_upstream"`
	TargetConfig json.RawMessage `json:"target_config_overrides"`
	// target world/experience units with consolidated_at NULL: what a later consolidation would pick up
	Unconsolidated int64 `json:"target_unconsolidated_units"`
}

// c24Restart: a server start runs the consolidation reconcile tick once (maintenance, 07 §8).
type c24Restart struct {
	Operations   map[string]int64 `json:"consolidation_operations"` // bank|status -> n
	ChatUpstream int              `json:"chat_requests_upstream"`
}

type c24Details struct {
	Archive      string        `json:"archive"`
	Variants     []*c24Variant `json:"variants"`
	AfterRestart *c24Restart   `json:"after_restart"`
}

func c24(ctx context.Context, e *env) (*result, error) {
	zip, err := os.ReadFile(filepath.Join(e.root, c24Archive))
	if err != nil {
		return nil, err
	}
	l, err := startLive(ctx, e, "exact-mock", nil, "")
	if err != nil {
		return nil, err
	}
	defer l.close()
	d := c24Details{Archive: c24Archive}
	current := "exact-mock"
	for _, v := range []*c24Variant{
		{Name: "default observations, MockLLM", Profile: "exact-mock", Host: "c24-a"},
		{Name: "host bank as the eval sets it (observations and auto-consolidation off), MockLLM", Profile: "exact-mock", Host: "c24-b",
			HostConfig: `{"updates":{"enable_observations":false,"enable_auto_consolidation":false}}`},
		{Name: "default observations, exact profile, chat denied after startup", Profile: "exact", Host: "c24-c"},
		// the archive's own config (observations off) is not restored: the target keeps the defaults
		{Name: "include_bank_config=false (target on default config), exact profile, chat denied after startup", Profile: "exact",
			Host: "c24-d", Query: "&include_bank_config=false"},
	} {
		v.Target = v.Host + "-beir"
		if v.Profile != current {
			current = v.Profile
			l.cap.mu.Lock()
			l.cap.denyChat = true
			l.cap.mu.Unlock()
			if err := l.restart(ctx, "python-"+v.Profile, v.Profile, nil); err != nil {
				return nil, err
			}
		}
		if err := c24Run(ctx, l, v, zip); err != nil {
			return nil, fmt.Errorf("%s: %w", v.Name, err)
		}
		d.Variants = append(d.Variants, v)
	}

	before := len(l.cap.requests())
	if err := l.restart(ctx, "python-exact-restart", "exact", nil); err != nil {
		return nil, err
	}
	l.cap.setPhase("after-restart")
	if err := l.waitQuiet(ctx, 10*time.Minute); err != nil {
		return nil, err
	}
	d.AfterRestart = &c24Restart{Operations: map[string]int64{}}
	if err := groupCountArgs(ctx, l, d.AfterRestart.Operations, `SELECT bank_id||'|'||status, count(*) FROM async_operations
		WHERE operation_type = 'consolidation' GROUP BY 1`); err != nil {
		return nil, err
	}
	for _, r := range l.cap.requests()[before:] {
		if r.Path == "/v1/chat/completions" && r.Phase != "startup" {
			d.AfterRestart.ChatUpstream++
		}
	}

	ok := len(d.AfterRestart.Operations) == 0 && d.AfterRestart.ChatUpstream == 0
	var parts []string
	for _, v := range d.Variants {
		parts = append(parts, fmt.Sprintf("%s: %d consolidation ops, %d chat calls traced, %d chat requests upstream, %d unconsolidated, %.0f s",
			v.Host, c24Sum(v.Operations, "consolidation"), c24Chat(v.LLMTrace), v.ChatUpstream, v.Unconsolidated, v.Seconds))
		ok = ok && c24Sum(v.Operations, "consolidation") == 0 && c24Chat(v.LLMTrace) == 0 && v.ChatUpstream == 0
	}
	parts = append(parts, fmt.Sprintf("after a restart: consolidation ops %v, %d chat requests upstream",
		d.AfterRestart.Operations, d.AfterRestart.ChatUpstream))
	// Expected (the plan's hope): an import with default observations costs no chat call.
	return &result{Expected: ok, Summary: strings.Join(parts, "; "), Details: d}, nil
}

func c24Run(ctx context.Context, l *live, v *c24Variant, zip []byte) error {
	base := "/v1/default/banks/"
	if _, err := l.must2xx(ctx, http.MethodPut, base+v.Host, `{}`); err != nil {
		return err
	}
	if v.HostConfig != "" {
		if _, err := l.must2xx(ctx, http.MethodPatch, base+v.Host+"/config", v.HostConfig); err != nil {
			return err
		}
	}
	before := len(l.cap.requests())
	l.cap.setPhase("import-" + v.Host)
	start := clock.MonoNow()
	var body bytes.Buffer
	mw := multipart.NewWriter(&body)
	fw, err := mw.CreateFormFile("file", "beir-scifact-bank.zip")
	if err != nil {
		return err
	}
	if _, err := fw.Write(zip); err != nil {
		return err
	}
	if err := mw.Close(); err != nil {
		return err
	}
	path := base + v.Host + "/transfer/import?target_bank_id=" + v.Target + v.Query
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, l.ref.BaseURL+path, io.NopCloser(&body))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", mw.FormDataContentType())
	if v.Submit, err = do(req, http.MethodPost, path); err != nil {
		return err
	}
	if v.Submit.Status/100 != 2 {
		return fmt.Errorf("import: %d %s", v.Submit.Status, v.Submit.Body)
	}
	if err := l.waitQuiet(ctx, 30*time.Minute); err != nil {
		return err
	}
	v.Seconds = clock.Since(start).Seconds()
	// llm_requests rows are flushed in batches (0.5 s); waitQuiet's last two polls cover one
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-time.After(time.Second):
	}
	for _, r := range l.cap.requests()[before:] {
		switch r.Path {
		case "/v1/chat/completions":
			v.ChatUpstream++
		case "/v1/embeddings":
			v.Embeddings++
		}
	}
	banks := []any{v.Host, v.Target}
	v.Operations = map[string]int64{}
	if err := groupCountArgs(ctx, l, v.Operations, `SELECT bank_id||'|'||operation_type||'|'||status, count(*) FROM async_operations
		WHERE bank_id = ANY($1) GROUP BY 1`, banks); err != nil {
		return err
	}
	v.LLMTrace = map[string]int64{}
	if err := groupCountArgs(ctx, l, v.LLMTrace, `SELECT coalesce(bank_id,'')||'|'||coalesce(operation,'')||'|'||coalesce(scope,'')||'|'||coalesce(provider,''), count(*)
		FROM llm_requests WHERE bank_id = ANY($1) GROUP BY 1`, banks); err != nil {
		return err
	}
	v.Units = map[string]int64{}
	if err := groupCountArgs(ctx, l, v.Units, `SELECT fact_type, count(*) FROM memory_units WHERE bank_id = $1 GROUP BY 1`, v.Target); err != nil {
		return err
	}
	if v.Unconsolidated, err = l.count(ctx, `SELECT count(*) FROM memory_units WHERE bank_id = $1
		AND fact_type IN ('world','experience') AND consolidated_at IS NULL`, v.Target); err != nil {
		return err
	}
	return l.db.QueryRow(ctx, `SELECT coalesce(config, '{}'::jsonb)::text FROM banks WHERE bank_id = $1`, v.Target).Scan(&v.TargetConfig)
}

func groupCountArgs(ctx context.Context, l *live, into map[string]int64, q string, args ...any) error {
	rows, err := l.db.Query(ctx, q, args...)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var k string
		var n int64
		if err := rows.Scan(&k, &n); err != nil {
			return err
		}
		into[k] = n
	}
	return rows.Err()
}

// c24Sum counts operations of a type over both banks.
func c24Sum(ops map[string]int64, typ string) int64 {
	var n int64
	for k, c := range ops {
		if strings.Split(k, "|")[1] == typ {
			n += c
		}
	}
	return n
}

// c24Chat counts traced LLM calls that are not embeddings.
func c24Chat(trace map[string]int64) int64 {
	var n int64
	for k, c := range trace {
		if !strings.HasPrefix(strings.Split(k, "|")[2], "embedding") {
			n += c
		}
	}
	return n
}
