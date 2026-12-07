package main

import (
	"context"
	"fmt"
	"maps"
	"math"
	"math/rand/v2"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/jackc/pgx/v5"
)

// C20 (05 §3, 03 §5, 14 §9, §13.1): is the global HNSW index idx_mental_models_embedding_hnsw exact
// for < 1000 rows under the session GUCs the server really sets (C22)? The query is the reflect
// tool's search_mental_models shape (reflect/tools.py); the oracle is the same query with index
// scans off (seq scan + sort). Schema = the committed 1.3.0 dump (C23 proves it equals a fresh start).

const c20Query = `SELECT id FROM public.mental_models WHERE bank_id = $1 AND embedding IS NOT NULL ` +
	`ORDER BY embedding <=> $2::vector LIMIT $3`

type c20Layout struct {
	Name      string `json:"name"`
	Banks     int    `json:"banks"`
	RowsEach  int    `json:"rows_per_bank"`
	Clustered bool   `json:"clustered"`
}

var c20Layouts = []c20Layout{
	{Name: "1bank-999-gauss", Banks: 1, RowsEach: 999},
	{Name: "1bank-999-clustered", Banks: 1, RowsEach: 999, Clustered: true},
	{Name: "4banks-249-gauss", Banks: 4, RowsEach: 249},
	{Name: "4banks-249-clustered", Banks: 4, RowsEach: 249, Clustered: true},
	{Name: "1bank-100-gauss", Banks: 1, RowsEach: 100},
}

var c20Profiles = []struct {
	Name string
	GUCs [][2]string
}{
	// pool connections (_vector_index.py high_recall, max_scan_tuples = DEFAULT_ANN_MAX_SCAN_TUPLES)
	{"high_recall", [][2]string{{"hnsw.ef_search", "200"}, {"hnsw.iterative_scan", "strict_order"}, {"hnsw.max_scan_tuples", "4000"}}},
	// retain link probing (low_latency, SET LOCAL)
	{"low_latency", [][2]string{{"hnsw.ef_search", "60"}, {"hnsw.iterative_scan", "off"}}},
}

// modes: the planner as the server meets it (autovacuum off, no ANALYZE), after ANALYZE, and with the
// HNSW scan forced (what a larger or analysed bank gets).
var c20Modes = []struct {
	Name    string
	Analyze bool
	GUCs    [][2]string
}{
	{"planner-unanalyzed", false, nil},
	{"planner-analyzed", true, nil},
	{"forced-hnsw", true, [][2]string{{"enable_seqscan", "off"}, {"enable_bitmapscan", "off"}, {"enable_sort", "off"}}},
}

var c20Ks = []int{5, 10, 50}

const (
	c20Queries = 200
	c20Dim     = 1536
)

type c20Cell struct {
	Layout    string  `json:"layout"`
	Profile   string  `json:"profile"`
	Mode      string  `json:"mode"`
	K         int     `json:"k"`
	Plan      string  `json:"plan"`
	Queries   int     `json:"queries"`
	Mismatch  int     `json:"mismatch"`   // ordered top-k differs from the seq scan
	Short     int     `json:"short"`      // fewer rows than min(k, rows in bank)
	MinRecall float64 `json:"min_recall"` // worst |index ∩ exact| / k
}

type c20Details struct {
	Query  string      `json:"query"`
	Seed   uint64      `json:"seed"`
	Cells  []c20Cell   `json:"cells"`
	Layout []c20Layout `json:"layouts"`
}

func c20(ctx context.Context, e *env) (*result, error) {
	pg, err := e.startPG(ctx, nil, "")
	if err != nil {
		return nil, err
	}
	defer func() { _ = pg.Stop() }()

	const seed = 20261204
	d := c20Details{Query: c20Query, Seed: seed, Layout: c20Layouts}
	admin, err := pgx.Connect(ctx, pg.DatabaseURL())
	if err != nil {
		return nil, err
	}
	defer func() { _ = admin.Close(ctx) }()

	for li, lay := range c20Layouts {
		rng := rand.New(rand.NewPCG(seed, uint64(li)))
		db := fmt.Sprintf("c20_%d", li)
		if _, err := admin.Exec(ctx, "CREATE DATABASE "+db); err != nil {
			return nil, err
		}
		url := pg.URL(db)
		psql := exec.CommandContext(ctx, filepath.Join(e.pgBin, "psql"), "-X", "-q", "-v", "ON_ERROR_STOP=1",
			"-d", url, "-f", filepath.Join(e.root, committedSchema))
		psql.Env = []string{"PATH=/usr/bin:/bin", "TZ=UTC"}
		if out, err := psql.CombinedOutput(); err != nil {
			return nil, fmt.Errorf("load schema: %w\n%s", err, out)
		}
		conn, err := pgx.Connect(ctx, url)
		if err != nil {
			return nil, err
		}
		cells, err := c20RunLayout(ctx, conn, lay, rng)
		_ = conn.Close(ctx)
		if err != nil {
			return nil, fmt.Errorf("%s: %w", lay.Name, err)
		}
		d.Cells = append(d.Cells, cells...)
	}

	// per (mode, profile): cells that differ from the seq scan and the plans the planner chose
	var parts []string
	bad := 0
	for _, m := range c20Modes {
		for _, p := range c20Profiles {
			n, diff := 0, 0
			plans := map[string]bool{}
			for _, c := range d.Cells {
				if c.Mode == m.Name && c.Profile == p.Name {
					n++
					plans[c.Plan] = true
					if c.Mismatch > 0 || c.Short > 0 {
						diff++
					}
				}
			}
			bad += diff
			parts = append(parts, fmt.Sprintf("%s/%s %d/%d differ (plans %s)", m.Name, p.Name, diff, n,
				strings.Join(slices.Sorted(maps.Keys(plans)), ",")))
		}
	}
	sum := fmt.Sprintf("%d queries per cell; %s", c20Queries, strings.Join(parts, "; "))
	return &result{Expected: bad == 0, Summary: sum, Details: d}, nil
}

func c20RunLayout(ctx context.Context, conn *pgx.Conn, lay c20Layout, rng *rand.Rand) ([]c20Cell, error) {
	var centres [][]float32
	if lay.Clustered {
		for range 40 {
			centres = append(centres, gaussVec(rng, nil, 1))
		}
	}
	point := func() []float32 {
		if lay.Clustered {
			return gaussVec(rng, centres[rng.IntN(len(centres))], 0.35)
		}
		return gaussVec(rng, nil, 1)
	}
	for b := range lay.Banks {
		bank := "b" + strconv.Itoa(b)
		if _, err := conn.Exec(ctx, "INSERT INTO public.banks (bank_id) VALUES ($1)", bank); err != nil {
			return nil, err
		}
		ids, embs := make([]string, lay.RowsEach), make([]string, lay.RowsEach)
		for i := range lay.RowsEach {
			ids[i] = fmt.Sprintf("%s-mm%04d", bank, i)
			embs[i] = vecLiteral(point())
		}
		// one row per statement: the index grows as it does when mental models are created one by one
		for i := range ids {
			if _, err := conn.Exec(ctx, `INSERT INTO public.mental_models (id, bank_id, name, source_query, content, embedding)
				VALUES ($1::text, $2, $1::text, 'q', 'c', $3::vector)`, ids[i], bank, embs[i]); err != nil {
				return nil, err
			}
		}
	}
	queries := make([]string, c20Queries)
	for i := range queries {
		queries[i] = vecLiteral(point())
	}
	kmax := slices.Max(c20Ks)

	exact := make([][]string, len(queries))
	if err := withGUCs(ctx, conn, [][2]string{{"enable_indexscan", "off"}, {"enable_bitmapscan", "off"}}, func() error {
		for i, q := range queries {
			ids, err := topK(ctx, conn, q, kmax)
			if err != nil {
				return err
			}
			exact[i] = ids
		}
		return nil
	}); err != nil {
		return nil, err
	}

	var cells []c20Cell
	analyzed := false
	for _, mode := range c20Modes {
		if mode.Analyze && !analyzed {
			if _, err := conn.Exec(ctx, "ANALYZE public.mental_models"); err != nil {
				return nil, err
			}
			analyzed = true
		}
		for _, prof := range c20Profiles {
			for _, k := range c20Ks {
				cell := c20Cell{Layout: lay.Name, Profile: prof.Name, Mode: mode.Name, K: k, Queries: len(queries), MinRecall: 1}
				err := withGUCs(ctx, conn, append(slices.Clone(prof.GUCs), mode.GUCs...), func() error {
					var err error
					if cell.Plan, err = planOf(ctx, conn, queries[0], k); err != nil {
						return err
					}
					want := min(k, lay.RowsEach)
					for i, q := range queries {
						got, err := topK(ctx, conn, q, k)
						if err != nil {
							return err
						}
						ref := exact[i][:want]
						if len(got) < want {
							cell.Short++
						}
						if !slices.Equal(got, ref) {
							cell.Mismatch++
						}
						hit := 0
						for _, id := range got {
							if slices.Contains(ref, id) {
								hit++
							}
						}
						cell.MinRecall = math.Min(cell.MinRecall, float64(hit)/float64(want))
					}
					return nil
				})
				if err != nil {
					return nil, err
				}
				cells = append(cells, cell)
			}
		}
	}
	return cells, nil
}

// withGUCs runs fn inside a transaction with SET LOCAL values (the server: session set_config for
// high_recall, SET LOCAL for low_latency; the effect on these statements is the same).
func withGUCs(ctx context.Context, conn *pgx.Conn, gucs [][2]string, fn func() error) error {
	if _, err := conn.Exec(ctx, "BEGIN"); err != nil {
		return err
	}
	defer func() { _, _ = conn.Exec(context.WithoutCancel(ctx), "ROLLBACK") }()
	for _, g := range gucs {
		if _, err := conn.Exec(ctx, "SELECT set_config($1, $2, true)", g[0], g[1]); err != nil {
			return err
		}
	}
	return fn()
}

// topK runs the query as asyncpg does (unnamed statement, planned with the bound values).
func topK(ctx context.Context, conn *pgx.Conn, vec string, k int) ([]string, error) {
	rows, err := conn.Query(ctx, c20Query, pgx.QueryExecModeExec, "b0", vec, k)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowTo[string])
}

func planOf(ctx context.Context, conn *pgx.Conn, vec string, k int) (string, error) {
	rows, err := conn.Query(ctx, "EXPLAIN (COSTS OFF) "+c20Query, pgx.QueryExecModeExec, "b0", vec, k)
	if err != nil {
		return "", err
	}
	lines, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return "", err
	}
	plan := strings.Join(lines, "\n")
	switch {
	case strings.Contains(plan, "idx_mental_models_embedding_hnsw"):
		return "hnsw", nil
	case strings.Contains(plan, "Seq Scan"):
		return "seqscan", nil
	}
	if m := btreeScan.FindStringSubmatch(plan); m != nil && strings.Contains(plan, "Sort") {
		return "btree " + m[1] + " + sort", nil
	}
	for i := range lines {
		lines[i] = strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(lines[i]), "->"))
	}
	return vecInPlan.ReplaceAllString(strings.Join(lines, " / "), "'<vec>'"), nil
}

var (
	btreeScan = regexp.MustCompile(`(?:Bitmap )?Index (?:Only )?Scan (?:using|on) (\S+)`)
	vecInPlan = regexp.MustCompile(`'\[[^\]]*\]'`)
)

// gaussVec returns centre + sigma·N(0,1)^d (centre nil = 0), normalised as embeddings are.
func gaussVec(rng *rand.Rand, centre []float32, sigma float64) []float32 {
	v := make([]float32, c20Dim)
	var norm float64
	for i := range v {
		x := sigma * rng.NormFloat64()
		if centre != nil {
			x += float64(centre[i])
		}
		v[i] = float32(x)
		norm += x * x
	}
	norm = math.Sqrt(norm)
	for i := range v {
		v[i] = float32(float64(v[i]) / norm)
	}
	return v
}

func vecLiteral(v []float32) string {
	var b strings.Builder
	b.WriteByte('[')
	for i, f := range v {
		if i > 0 {
			b.WriteByte(',')
		}
		b.WriteString(strconv.FormatFloat(float64(f), 'g', -1, 32))
	}
	b.WriteByte(']')
	return b.String()
}
