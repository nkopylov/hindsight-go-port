//go:build integration

package reflect

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http/httptest"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/nkopylov/hindsight-go-port/internal/auth/apikey"
	"github.com/nkopylov/hindsight-go-port/internal/banks"
	"github.com/nkopylov/hindsight-go-port/internal/clock"
	"github.com/nkopylov/hindsight-go-port/internal/config"
	"github.com/nkopylov/hindsight-go-port/internal/db/dbtest"
	"github.com/nkopylov/hindsight-go-port/internal/db/pool"
	"github.com/nkopylov/hindsight-go-port/internal/directives"
	"github.com/nkopylov/hindsight-go-port/internal/embeddings"
	"github.com/nkopylov/hindsight-go-port/internal/engine"
	"github.com/nkopylov/hindsight-go-port/internal/entities"
	"github.com/nkopylov/hindsight-go-port/internal/harness/pgctl"
	"github.com/nkopylov/hindsight-go-port/internal/harness/proc"
	"github.com/nkopylov/hindsight-go-port/internal/harness/replay"
	knowledge "github.com/nkopylov/hindsight-go-port/internal/knowledge/service"
	"github.com/nkopylov/hindsight-go-port/internal/llm"
	"github.com/nkopylov/hindsight-go-port/internal/llm/openaicompat"
	"github.com/nkopylov/hindsight-go-port/internal/mentalmodels"
	reflectp "github.com/nkopylov/hindsight-go-port/internal/prompts/reflect"
	"github.com/nkopylov/hindsight-go-port/internal/pyjson"
	"github.com/nkopylov/hindsight-go-port/internal/recall/pipeline"
	"github.com/nkopylov/hindsight-go-port/internal/reflect/tools"
	"github.com/nkopylov/hindsight-go-port/internal/rerank"
	pgstore "github.com/nkopylov/hindsight-go-port/internal/store/pg"
	"github.com/nkopylov/hindsight-go-port/internal/temporal"
	"github.com/nkopylov/hindsight-go-port/internal/temporal/dateparse"
	"github.com/nkopylov/hindsight-go-port/internal/tokenizer"
)

var replayT0 = time.Date(2026, 3, 1, 9, 0, 0, 0, time.UTC)

var replayScenarios = []string{
	"R01-low-observations", "R02-mid-fresh-pages", "R03-high-expand-read", "R05-absent-before-recall",
	"R06-search-first", "R07-invented-tool", "R08-format-reask", "R14-iteration-cap", "R15-llm-errors",
	"R04-directives", "R09-compaction", "R10-map-reduce", "R11-empty-done", "R12-length-rewrite", "R13-structured",
	"R18-output-language", "R19-mission-disposition",
}

// replayEnv is the server environment a scenario restarts with before its reflect step.
var replayEnv = map[string][]string{
	"R09-compaction":      {"HINDSIGHT_API_REFLECT_MAX_CONTEXT_TOKENS=1200"},
	"R10-map-reduce":      {"HINDSIGHT_API_REFLECT_MAX_CONTEXT_TOKENS=1200"},
	"R18-output-language": {"HINDSIGHT_API_LLM_OUTPUT_LANGUAGE=de"},
}

type pyExchange struct {
	Path    string         `json:"path"`
	Request map[string]any `json:"request"`
	Status  int            `json:"status"`
	Body    struct {
		Text                  string          `json:"text"`
		StructuredOutput      json.RawMessage `json:"structured_output"`
		StructuredOutputError *string         `json:"structured_output_error"`
		Usage                 llm.TokenUsage  `json:"usage"`
		Trace                 struct {
			ToolCalls []struct {
				Tool      string          `json:"tool"`
				Input     json.RawMessage `json:"input"`
				Output    json.RawMessage `json:"output"`
				Iteration int             `json:"iteration"`
			} `json:"tool_calls"`
			LLMCalls []struct {
				Scope string `json:"scope"`
			} `json:"llm_calls"`
		} `json:"trace"`
	} `json:"body"`
}

func restoreDump(t *testing.T, ctx context.Context, admin, name, archive string) string {
	t.Helper()
	conn, err := pgx.Connect(ctx, admin)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = conn.Close(ctx) }()
	for _, q := range []string{"DROP DATABASE IF EXISTS ", "CREATE DATABASE "} {
		if _, err := conn.Exec(ctx, q+pgx.Identifier{name}.Sanitize()); err != nil {
			t.Fatal(err)
		}
	}
	t.Cleanup(func() {
		c, err := pgx.Connect(context.Background(), admin)
		if err != nil {
			return
		}
		defer func() { _ = c.Close(context.Background()) }()
		_, _ = c.Exec(context.Background(), "DROP DATABASE IF EXISTS "+pgx.Identifier{name}.Sanitize()+" WITH (FORCE)")
	})
	u, err := url.Parse(admin)
	if err != nil {
		t.Fatal(err)
	}
	u.Path = "/" + name
	bin, err := pgctl.FindBinDir()
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.CommandContext(ctx, filepath.Join(bin, "pg_restore"), "--no-owner", "--no-privileges", "--exit-on-error",
		"-d", u.String(), archive)
	cmd.Env = []string{"PATH=/usr/bin:/bin", "TZ=UTC"}
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("pg_restore %s: %v\n%s", archive, err, out)
	}
	return u.String()
}

func exactEnviron(t *testing.T, dsn, proxyURL string, extra ...string) []string {
	t.Helper()
	p, err := proc.LoadProfile(filepath.Join(dbtest.RepoRoot(), "harness", "profiles"), "exact")
	if err != nil {
		t.Fatal(err)
	}
	kv, err := p.Expand(map[string]string{"HSRUN_PORT": "0", "HSRUN_DATABASE_URL": dsn, "HSRUN_PROXY_URL": proxyURL,
		"HSRUN_FLASHRANK_CACHE": t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	var environ []string
	for _, e := range kv {
		name, _, _ := strings.Cut(e, "=")
		if strings.HasPrefix(e, "HINDSIGHT_API_") && !slices.ContainsFunc(extra, func(x string) bool {
			return strings.HasPrefix(x, name+"=")
		}) {
			environ = append(environ, e)
		}
	}
	environ = append(environ, extra...)
	slices.Sort(environ)
	return environ
}

// replayParams wires the agent to the restored bank and the proxy as the reflect endpoint does for
// a request with no tags, no overrides and no bank config of its own. schema is the request's
// response_schema in its key order.
func replayParams(t *testing.T, ctx context.Context, environ []string, bank string, req map[string]any,
	schema *pyjson.OrderedMap) Params {
	t.Helper()
	cfg, err := config.Parse(environ)
	if err != nil {
		t.Fatal(err)
	}
	st := &cfg.Static
	dsn := ""
	for _, e := range environ {
		if v, ok := strings.CutPrefix(e, "HINDSIGHT_API_DATABASE_URL="); ok {
			dsn = v
		}
	}
	pl, err := pool.Open(ctx, pool.Options{URL: dsn, MinSize: 1, MaxSize: 8})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pl.Close)
	clk := clock.NewFixed(replayT0)
	e := engine.New(cfg, pl, apikey.None{Schema: "public"}, clk)
	ce, err := rerank.FromConfig(st, cfg.Bank.EnableReranking)
	if err != nil {
		t.Fatal(err)
	}
	an, err := temporal.NewAnalyzer(*st.QueryAnalyzerLanguages, dateparse.Searcher{})
	if err != nil {
		t.Fatal(err)
	}
	enc, err := tokenizer.Get(st.TokenizerEncoding)
	if err != nil {
		t.Fatal(err)
	}
	emb, err := embeddings.Open(ctx, st, environ)
	if err != nil {
		t.Fatal(err)
	}
	embedQuery := func(ctx context.Context, q string) ([]float64, error) {
		v, err := emb.Embed(ctx, []string{q}, embeddings.Query)
		if err != nil {
			return nil, err
		}
		return v[0], nil
	}
	store := pgstore.New(e.Names)
	b := banks.New(e)
	svc := pipeline.New(pipeline.Deps{
		Static: st, Clock: e.Clock, Authenticate: e.Authenticate, Banks: b,
		BankConfig: func(ctx context.Context, bankID string) (*pyjson.OrderedMap, error) {
			return e.Resolver.BankConfig(ctx, bankID, true)
		},
		Pool: pl, Memories: store, Graph: pgstore.NewLinkExpansion(store, st), EmbedQuery: embedQuery,
		Analyzer: an, Reranker: ce, Encoding: enc, Enrich: store,
		ResolveTagGroups: entities.New(e, b).ResolveFuzzyTagGroups,
	})
	embedDocs := func(ctx context.Context, texts []string) ([][]float64, error) {
		return emb.Embed(ctx, texts, embeddings.Document)
	}
	tl := &tools.Tools{Names: e.Names, Store: store, MentalModels: mentalmodels.New(e, b, embedDocs), Recaller: svc, Encoding: enc, Static: st}

	rc := &engine.RequestContext{Internal: true}
	prof, err := b.GetProfile(ctx, rc, bank)
	if err != nil {
		t.Fatal(err)
	}
	conn, err := pl.Acquire(ctx)
	if err != nil {
		t.Fatal(err)
	}
	fresh, err := store.ConsolidationFreshness(ctx, conn.Conn, bank)
	if err != nil {
		t.Fatal(err)
	}
	var mmCount int64
	if err := conn.Conn.QueryRow(ctx, "SELECT COUNT(*) FROM mental_models WHERE bank_id = $1", bank).Scan(&mmCount); err != nil {
		t.Fatal(err)
	}
	conn.Release()
	page, err := directives.New(e, b).List(ctx, rc, bank, directives.ListOptions{ActiveOnly: true, IsolationMode: true})
	if err != nil {
		t.Fatal(err)
	}
	var dirs []Directive
	for _, d := range page.Items {
		dirs = append(dirs, Directive{ID: d.ID, Name: d.Name, Content: d.Content})
	}
	res, err := e.Resolver.Resolve(ctx, bank, false)
	if err != nil {
		t.Fatal(err)
	}
	var lang string
	if v, ok := res.Get("llm_output_language").(string); ok {
		lang = v
	} else if st.LLMOutputLanguage != nil {
		lang = *st.LLMOutputLanguage
	}
	tzName, _ := res.Get("default_timezone").(string)
	tz := time.UTC
	if tzName != "" {
		if tz, err = time.LoadLocation(tzName); err != nil {
			t.Fatal(err)
		}
	}

	var factTypes []string
	if ft, ok := req["fact_types"].([]any); ok {
		for _, f := range ft {
			factTypes = append(factTypes, f.(string))
		}
	}
	recallTypes := []string{}
	for _, f := range cmpOr(factTypes, []string{"world", "experience"}) {
		if f == "world" || f == "experience" {
			recallTypes = append(recallTypes, f)
		}
	}
	budget, _ := req["budget"].(string)
	if budget == "" {
		budget = "low"
	}
	mult := map[string]float64{"low": 0.5, "mid": 1.0, "high": 2.0}[budget]
	str := func(q any) string { return pyStr(q) }
	withConn := func(ctx context.Context, f func(c *pool.Conn) (*pyjson.OrderedMap, error)) (*pyjson.OrderedMap, error) {
		c, err := pl.Acquire(ctx)
		if err != nil {
			return nil, err
		}
		defer c.Release()
		return f(c)
	}
	strIDs := func(ids []any) []string {
		out := make([]string, len(ids))
		for i, id := range ids {
			out[i] = pyStr(id)
		}
		return out
	}
	funcs := ToolFuncs{
		SearchMentalModels: func(ctx context.Context, q any, n int) (*pyjson.OrderedMap, error) {
			vec, err := embedQuery(ctx, str(q))
			if err != nil {
				return nil, err
			}
			return withConn(ctx, func(c *pool.Conn) (*pyjson.OrderedMap, error) {
				return tl.SearchMentalModels(ctx, c.Conn, bank, str(q), vec, tools.MentalModelsOptions{
					MaxResults: n, FullPagesMaxTokens: 16000, LastMemoryWriteAt: fresh.LastMemoryWriteAt,
					NoTextSearch: res.Get("enable_text_search") == false})
			})
		},
		ReadMentalModels: func(ctx context.Context, ids []any, n int) (*pyjson.OrderedMap, error) {
			return withConn(ctx, func(c *pool.Conn) (*pyjson.OrderedMap, error) {
				return tl.ReadMentalModels(ctx, c.Conn, bank, strIDs(ids), n, nil)
			})
		},
		SearchObservations: func(ctx context.Context, q any, n int) (*pyjson.OrderedMap, error) {
			return tl.SearchObservations(ctx, rc, bank, str(q), tools.ObservationsOptions{MaxTokens: n,
				PendingConsolidation: int(fresh.Pending), SourceFactsMaxTokens: -1, IncludeEntities: true})
		},
		Recall: func(ctx context.Context, q any, n, chunks int) (*pyjson.OrderedMap, []knowledge.Picture, error) {
			var fts []string
			if factTypes != nil {
				fts = recallTypes
			}
			return tl.Recall(ctx, rc, bank, str(q), tools.RecallOptions{MaxTokens: n, ConnectionBudget: 1,
				MaxChunkTokens: chunks, FactTypes: fts, IncludeChunks: true})
		},
		Expand: func(ctx context.Context, ids []any) (*pyjson.OrderedMap, error) {
			return withConn(ctx, func(c *pool.Conn) (*pyjson.OrderedMap, error) {
				return tl.Expand(ctx, c.Conn, bank, strIDs(ids), nil, "", nil)
			})
		},
	}

	o, err := openaicompat.OptionsFromConfig(st)
	if err != nil {
		t.Fatal(err)
	}
	defaults := llm.ResolveOperationDefaults(st).Reflect
	if defaults.Timeout != nil {
		o.Timeout = *defaults.Timeout
	}
	impl, err := openaicompat.New(o)
	if err != nil {
		t.Fatal(err)
	}
	impl.Clock = clk
	permits, err := llm.NewPermits(st)
	if err != nil {
		t.Fatal(err)
	}
	provider := &llm.Provider{Name: o.Provider, Model: o.Model, Impl: impl, Defaults: defaults,
		StrictSchema: st.LLMStrictSchema, Permits: permits}

	maxTokens := 4096
	if n, ok := req["max_tokens"].(float64); ok {
		maxTokens = int(n)
	}
	disp := map[string]int{"skepticism": prof.Disposition.Skepticism, "literalism": prof.Disposition.Literalism,
		"empathy": prof.Disposition.Empathy}
	return Params{
		LLM: provider, BankID: bank, Query: req["query"].(string), MaxTokens: &maxTokens, Directives: dirs,
		ResponseSchema: schema, StrictStructured: st.LLMStrictSchemaReflect,
		Profile: reflectp.BankProfile{Name: prof.Name, Mission: prof.Mission, Disposition: disp},
		Tools:   funcs, MaxIterations: max(1, int(float64(st.ReflectMaxIterations)*mult)),
		HasMentalModels: mmCount > 0, IncludeObservations: factTypes == nil || slices.Contains(factTypes, "observation"),
		IncludeRecall: len(recallTypes) > 0, Budget: budget, MaxContextTokens: st.ReflectMaxContextTokens,
		OutputLanguage: lang, StoreDocumentText: true, ToolLimits: &ShippedToolLimits, ReflectID: bank,
		TZ: tz, Clock: clk, Encoding: enc, Temperature: st.LLMTemperatureReflect,
		StrictToolTurns: st.LLMStrictSchemaReflectToolTurns, MaxCompletionTokens: st.ReflectMaxCompletionTokens,
	}
}

func cmpOr(a, b []string) []string {
	if len(a) > 0 {
		return a
	}
	return b
}

func orNull(raw json.RawMessage) []byte {
	if len(raw) == 0 {
		return []byte("null")
	}
	return raw
}

func canonicalJSON(t *testing.T, raw []byte) string {
	t.Helper()
	var v any
	if err := json.Unmarshal(raw, &v); err != nil {
		t.Fatalf("%v: %s", err, raw)
	}
	out, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return string(out)
}

func dumpsMap(t *testing.T, m *pyjson.OrderedMap) string {
	t.Helper()
	s, err := pyjson.Dumps(m, pyjson.Options{DefaultStr: true})
	if err != nil {
		t.Fatal(err)
	}
	return canonicalJSON(t, []byte(s))
}

// TestAgentReplay runs each reflect step of the scenarios on the database Python left and the
// scenario's recording in strict replay: every request the agent sends must be one Python sent,
// and the tool trace, LLM scopes, answer, usage and structured output must be Python's.
func TestAgentReplay(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Minute)
	defer cancel()
	root := dbtest.RepoRoot()
	dir := os.Getenv("HS_P5_AGENT_SNAPSHOT")
	if dir == "" {
		dir = filepath.Join(root, "runs", "p5", "agent-snapshot")
	}
	only := os.Getenv("HS_P5_AGENT_SCENARIOS")
	admin := dbtest.URL(t)
	for si, scen := range replayScenarios {
		if only != "" && !slices.Contains(strings.Split(only, ","), scen) {
			continue
		}
		t.Run(scen, func(t *testing.T) {
			if _, err := os.Stat(filepath.Join(dir, scen+".dump")); err != nil {
				t.Fatalf("%v (build the snapshots: scripts/p5/agent-snapshot.sh)", err)
			}
			steps, err := filepath.Glob(filepath.Join(dir, scen, "*.json"))
			if err != nil || len(steps) == 0 {
				t.Fatalf("no reflect steps for %s: %v", scen, err)
			}
			dsn := restoreDump(t, ctx, admin, fmt.Sprintf("p513_%d_%d", os.Getpid(), si), filepath.Join(dir, scen+".dump"))
			proxy, err := replay.New(replay.Options{Store: replay.Store{Root: filepath.Join(root, "testdata", "cassettes"), Corpus: "p5"},
				Mode: replay.ModeReplay, RunDir: t.TempDir()})
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = proxy.Close() })
			srv := httptest.NewServer(proxy.Handler())
			t.Cleanup(srv.Close)
			if err := proxy.StartSession(scen, ""); err != nil {
				t.Fatal(err)
			}
			environ := exactEnviron(t, dsn, srv.URL, replayEnv[scen]...)
			for _, step := range steps {
				var want pyExchange
				raw, err := os.ReadFile(step)
				if err != nil {
					t.Fatal(err)
				}
				if err := json.Unmarshal(raw, &want); err != nil {
					t.Fatal(err)
				}
				ordered, err := pyjson.Loads(raw)
				if err != nil {
					t.Fatal(err)
				}
				reqv, _ := ordered.(*pyjson.OrderedMap).Get("request")
				schemaV, _ := reqv.(*pyjson.OrderedMap).Get("response_schema")
				schema, _ := schemaV.(*pyjson.OrderedMap)
				stepName := strings.TrimSuffix(filepath.Base(step), ".json")
				bank := strings.Split(want.Path, "/")[4]
				proxy.ServerStart()
				p := replayParams(t, ctx, environ, bank, want.Request, schema)
				proxy.SetStep(stepName)
				a, res, err := run(ctx, p)
				if m := proxy.Misses(); len(m) > 0 {
					t.Fatalf("%s: %d misses (%v), first %+v", stepName, len(m), err, m[0])
				}
				if err != nil {
					t.Fatalf("%s: %v", stepName, err)
				}
				var scopes []string
				for _, c := range res.LLMTrace {
					scopes = append(scopes, c.Scope)
				}
				var pyScopes []string
				for _, c := range want.Body.Trace.LLMCalls {
					pyScopes = append(pyScopes, c.Scope)
				}
				if !slices.Equal(pyScopes, scopes) {
					t.Fatalf("%s: llm scopes %v, python %v", stepName, scopes, pyScopes)
				}
				if res.Text != want.Body.Text {
					t.Fatalf("%s: text\n go %q\n py %q", stepName, res.Text, want.Body.Text)
				}
				if res.Usage != want.Body.Usage {
					t.Fatalf("%s: usage %+v, python %+v", stepName, res.Usage, want.Body.Usage)
				}
				if (res.StructuredOutputError == nil) != (want.Body.StructuredOutputError == nil) ||
					(res.StructuredOutputError != nil && *res.StructuredOutputError != *want.Body.StructuredOutputError) {
					t.Fatalf("%s: structured_output_error %v, python %v", stepName, res.StructuredOutputError, want.Body.StructuredOutputError)
				}
				gotSO := "null"
				if res.StructuredOutput != nil {
					gotSO = dumpsMap(t, res.StructuredOutput)
				}
				if wantSO := canonicalJSON(t, orNull(want.Body.StructuredOutput)); gotSO != wantSO {
					t.Fatalf("%s: structured_output\n go %s\n py %s", stepName, gotSO, wantSO)
				}
				if len(a.toolTrace) != len(want.Body.Trace.ToolCalls) {
					t.Fatalf("%s: %d tool calls, python %d", stepName, len(a.toolTrace), len(want.Body.Trace.ToolCalls))
				}
				for i, tc := range a.toolTrace {
					w := want.Body.Trace.ToolCalls[i]
					if tc.Tool != w.Tool || tc.Iteration != w.Iteration {
						t.Fatalf("%s: call %d %s@%d, python %s@%d", stepName, i, tc.Tool, tc.Iteration, w.Tool, w.Iteration)
					}
					if g, p := dumpsMap(t, tc.Input), canonicalJSON(t, w.Input); g != p {
						t.Fatalf("%s: call %d input\n go %s\n py %s", stepName, i, g, p)
					}
					if g, p := dumpsMap(t, tc.Output), canonicalJSON(t, w.Output); g != p {
						t.Fatalf("%s: call %d output\n go %s\n py %s", stepName, i, g, p)
					}
				}
				t.Logf("%s: exit=%s scopes=%v tools=%d text=%q", stepName, a.exit, scopes, len(a.toolTrace), res.Text)
			}
		})
	}
}
