package pg

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"math"
	"net/url"
	"os"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/nkopylov/hindsight-go-port/internal/db/pool"
	"github.com/nkopylov/hindsight-go-port/internal/recall"
)

// permuteUUIDs maps every uuid and uuid[] value of the database to md5('hsperm:' || uuid), keys and
// references alike, keeping entity_cooccurrences pairs ordered; every row is rewritten, so the heap
// order changes too.
const permuteUUIDs = `
SET session_replication_role = replica;
DO $$
DECLARE c record;
BEGIN
  FOR c IN
    SELECT n.nspname, cl.relname, a.attname, t.typname
    FROM pg_attribute a
    JOIN pg_class cl ON cl.oid = a.attrelid AND cl.relkind = 'r'
    JOIN pg_namespace n ON n.oid = cl.relnamespace
    JOIN pg_type t ON t.oid = a.atttypid
    WHERE t.typname IN ('uuid', '_uuid') AND a.attnum > 0 AND NOT a.attisdropped
      AND n.nspname NOT IN ('pg_catalog', 'information_schema')
      AND NOT (cl.relname = 'entity_cooccurrences' AND a.attname IN ('entity_id_1', 'entity_id_2'))
    ORDER BY 1, 2, 3
  LOOP
    IF c.typname = 'uuid' THEN
      EXECUTE format('UPDATE %I.%I SET %I = md5(''hsperm:'' || %I::text)::uuid WHERE %I IS NOT NULL',
                     c.nspname, c.relname, c.attname, c.attname, c.attname);
    ELSE
      EXECUTE format('UPDATE %I.%I SET %I = ARRAY(SELECT md5(''hsperm:'' || e::text)::uuid '
                     'FROM unnest(%I) WITH ORDINALITY u(e, o) ORDER BY o) WHERE %I IS NOT NULL',
                     c.nspname, c.relname, c.attname, c.attname, c.attname);
    END IF;
  END LOOP;
END $$;
UPDATE entity_cooccurrences SET
  entity_id_1 = least(md5('hsperm:' || entity_id_1::text)::uuid, md5('hsperm:' || entity_id_2::text)::uuid),
  entity_id_2 = greatest(md5('hsperm:' || entity_id_1::text)::uuid, md5('hsperm:' || entity_id_2::text)::uuid);
SET session_replication_role = origin;
ANALYZE;
`

// permutedCopy creates <db>_hsperm from the snapshot database with permuteUUIDs applied and returns
// its URL. The snapshot database must have no other sessions.
func permutedCopy(t *testing.T, dsn string) string {
	t.Helper()
	ctx := context.Background()
	u, err := url.Parse(dsn)
	if err != nil {
		t.Fatal(err)
	}
	src := strings.TrimPrefix(u.Path, "/")
	dst := src + "_hsperm"
	admin := *u
	admin.Path = "/template1"
	conn, err := pgx.Connect(ctx, admin.String())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = conn.Close(ctx) }()
	for _, sql := range []string{
		"DROP DATABASE IF EXISTS " + pgx.Identifier{dst}.Sanitize(),
		"CREATE DATABASE " + pgx.Identifier{dst}.Sanitize() + " TEMPLATE " + pgx.Identifier{src}.Sanitize(),
	} {
		if _, err := conn.Exec(ctx, sql); err != nil {
			t.Fatalf("%s: %v", sql, err)
		}
	}
	permURL := *u
	permURL.Path = "/" + dst
	pc, err := pgx.Connect(ctx, permURL.String())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = pc.Close(ctx) }()
	if _, err := pc.Exec(ctx, permuteUUIDs); err != nil {
		t.Fatalf("permute uuids: %v", err)
	}
	return permURL.String()
}

// graphSQLLog records the graph arm's statements (seed search, expansion, fallback) of one run as
// canonical {"sql", "args"} JSON.
type graphSQLLog struct {
	mu    sync.Mutex
	stmts []string
}

func isGraphSQL(sql string) bool {
	return strings.Contains(sql, "semantic_expanded") || strings.Contains(sql, "AND fact_type = $3")
}

func canonStatement(sql string, args []any) string {
	raw, err := json.Marshal(map[string]any{"sql": sql, "args": args})
	if err != nil {
		panic(err)
	}
	return string(raw)
}

func (l *graphSQLLog) TraceQueryStart(ctx context.Context, _ *pgx.Conn, d pgx.TraceQueryStartData) context.Context {
	if !isGraphSQL(d.SQL) {
		return ctx
	}
	args := make([]any, 0, len(d.Args))
	for _, a := range d.Args {
		switch x := a.(type) {
		case pgx.QueryExecMode:
			continue
		case time.Time:
			a = x.UTC()
		}
		args = append(args, encodeArg(a))
	}
	s := canonStatement(dv07(d.SQL), args)
	l.mu.Lock()
	l.stmts = append(l.stmts, s)
	l.mu.Unlock()
	return ctx
}

func (l *graphSQLLog) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}

func (l *graphSQLLog) take() []string {
	l.mu.Lock()
	defer l.mu.Unlock()
	out := l.stmts
	l.stmts = nil
	slices.Sort(out)
	return out
}

// pyGraphSQL is the oracle's graph statements as a sorted multiset in canonStatement form.
func pyGraphSQL(t *testing.T, raw []json.RawMessage) []string {
	out := make([]string, len(raw))
	for i, r := range raw {
		var st struct {
			SQL  string `json:"sql"`
			Args []any  `json:"args"`
		}
		if err := json.Unmarshal(r, &st); err != nil {
			t.Fatal(err)
		}
		out[i] = canonStatement(st.SQL, st.Args)
	}
	slices.Sort(out)
	return out
}

func sqlDiff(want, got []string) string {
	if slices.Equal(want, got) {
		return ""
	}
	for i := range min(len(want), len(got)) {
		if want[i] != got[i] {
			return fmt.Sprintf("%d python / %d go statements; first difference:\npython %.600s\ngo     %.600s", len(want), len(got), want[i], got[i])
		}
	}
	return fmt.Sprintf("%d python / %d go statements", len(want), len(got))
}

// graphExtraRuns adds the timeout runs (oracle and Go with the expansion forced to time out) and
// the Go runs on the uuid-permuted copy for every case with the graph arm on.
func graphExtraRuns(t *testing.T, s *Store, permURL string, runPython func([]armsCase) []armsAnswer, cases []armsCase) {
	var graphCases []armsCase
	for _, c := range cases {
		if c.Args["enable_graph"].(bool) {
			graphCases = append(graphCases, c)
		}
	}
	timeoutCases := make([]armsCase, len(graphCases))
	for i, c := range graphCases {
		args := map[string]any{"graph_timeout": true}
		for k, v := range c.Args {
			args[k] = v
		}
		timeoutCases[i] = armsCase{ID: c.ID, Env: c.Env, Args: args}
	}
	answers := runPython(timeoutCases)
	prev := slog.Default()
	slog.SetDefault(slog.New(slog.DiscardHandler))
	defer slog.SetDefault(prev)
	log := &graphSQLLog{}
	p := openArmsPool(t, armsURL, log)
	defer p.Close()
	for i, c := range timeoutCases {
		run := &armsRun{c: c, py: answers[i]}
		runGoArms(t, s, p, run, log)
		timeoutRuns = append(timeoutRuns, run)
	}
	if permURL == "" {
		return
	}
	pp := openArmsPool(t, permURL, nil)
	defer pp.Close()
	for _, run := range armsRuns {
		if !run.c.Args["enable_graph"].(bool) {
			continue
		}
		perm := &armsRun{c: run.c, py: run.py}
		runGoArms(t, s, pp, perm, nil)
		permRuns = append(permRuns, [2]*armsRun{run, perm})
	}
}

var (
	armsURL     string
	timeoutRuns []*armsRun
	permRuns    [][2]*armsRun
)

func openArmsPool(t *testing.T, dsn string, log *graphSQLLog) *pool.Pool {
	opts := pool.Options{URL: dsn, MinSize: 1, MaxSize: 8}
	if log != nil {
		opts.Tracer = log
	}
	p, err := pool.Open(context.Background(), opts)
	if err != nil {
		t.Fatal(err)
	}
	return p
}

// contentLabel is the RP-3c tie key without the id, plus the activation bits.
func contentLabel(r *recall.RetrievalResult) string {
	act := "None"
	if r.Activation != nil {
		act = fmt.Sprintf("%016x", math.Float64bits(*r.Activation))
	}
	return strings.Join([]string{r.Text, r.FactType, isoOrNone(r.OccurredStart), isoOrNone(r.MentionedAt),
		strings.Join(slices.Sorted(slices.Values(r.Tags)), "\x1f"), act}, "\x1e")
}

func isoOrNone(t *time.Time) string {
	if t == nil {
		return ""
	}
	return t.UTC().Format(time.RFC3339Nano)
}

func TestGraphTimeoutFallback(t *testing.T) {
	armsOracleRuns(t)
	if len(timeoutRuns) < armsMinCases && os.Getenv("HS_ORACLE_CASES") == "" {
		t.Errorf("%d timeout cases, want >= %d", len(timeoutRuns), armsMinCases)
	}
	var cases, withFallback, obsEmpty, rows, exact, approx, mismatches int
	fail := func(id, format string, a ...any) {
		mismatches++
		if mismatches <= 20 {
			t.Errorf("%s: "+format, append([]any{id}, a...)...)
		}
	}
	for _, run := range timeoutRuns {
		id := run.c.ID
		if run.err != nil {
			fail(id, "go: %v", run.err)
			continue
		}
		cases++
		pySQL := pyGraphSQL(t, run.py.GraphSQL)
		if msg := sqlDiff(pySQL, run.goSQL); msg != "" {
			fail(id, "graph statements: %s", msg)
		}
		for _, st := range pySQL {
			switch {
			case strings.Contains(st, "observation_entity_expanded"):
				fail(id, "python ran the observation expansion under the timeout hook")
			case strings.Contains(st, "entity_expanded"):
				fail(id, "python ran the combined expansion under the timeout hook")
			case strings.Contains(st, "semantic_expanded"):
				withFallback++
			}
		}
		for ft, arms := range run.py.ByType {
			want := decodeRaw(t, arms["graph"])
			if want == nil {
				want = []any{}
			}
			goList := []*recall.RetrievalResult(nil)
			if a := run.goTyp[ft]; a != nil {
				goList = a.Graph
			}
			got := roundTrip(t, armsList(t, goList))
			if msg := sameResults(want, got, &exact, &approx); msg != "" {
				fail(id, "%s graph: %s", ft, msg)
			}
			if ft == "observation" {
				if len(goList) != 0 {
					fail(id, "observation graph under timeout has %d rows, want 0", len(goList))
				} else {
					obsEmpty++
				}
			}
			rows += len(goList)
		}
	}
	t.Logf("timeout: %d cases, %d fallback statements, %d empty observation arms, %d rows, %d scores exact, %d within %g, %d mismatches",
		cases, withFallback, obsEmpty, rows, exact, approx, armsScoreTol, mismatches)
	if withFallback == 0 {
		t.Error("no case reached the fallback query")
	}
}

func TestGraphOrderAcrossUUIDs(t *testing.T) {
	armsOracleRuns(t)
	if os.Getenv("HS_SNAPSHOT_URL") != "" && len(permRuns) == 0 {
		t.Skip("HS_SNAPSHOT_URL reuses a cluster without a permuted copy")
	}
	if len(permRuns) < armsMinCases && os.Getenv("HS_ORACLE_CASES") == "" {
		t.Errorf("%d cases, want >= %d", len(permRuns), armsMinCases)
	}
	var cases, rows, ties, mismatches int
	for _, pair := range permRuns {
		orig, perm := pair[0], pair[1]
		if orig.err != nil || perm.err != nil {
			t.Errorf("%s: go: %v / %v", orig.c.ID, orig.err, perm.err)
			continue
		}
		cases++
		for ft, a := range orig.goTyp {
			b := perm.goTyp[ft]
			var la, lb []string
			for _, r := range a.Graph {
				la = append(la, contentLabel(r))
			}
			if b != nil {
				for _, r := range b.Graph {
					lb = append(lb, contentLabel(r))
				}
			}
			for i := 1; i < len(a.Graph); i++ {
				if *a.Graph[i].Activation == *a.Graph[i-1].Activation {
					ties++
				}
			}
			rows += len(la)
			if !slices.Equal(la, lb) {
				mismatches++
				if mismatches <= 20 {
					t.Errorf("%s %s: graph order differs on the uuid-permuted copy (%d vs %d rows)", orig.c.ID, ft, len(la), len(lb))
				}
			}
		}
	}
	t.Logf("uuid permutation: %d cases, %d rows, %d adjacent equal activations, %d mismatches", cases, rows, ties, mismatches)
	if ties == 0 {
		t.Error("no equal activations: the test cannot see tie order")
	}
}
