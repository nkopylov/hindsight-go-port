//go:build oracle && integration

package kbstore

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"math"
	"math/rand/v2"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nkopylov/hindsight-go-port/internal/clock"
	"github.com/nkopylov/hindsight-go-port/internal/db/dbtest"
	"github.com/nkopylov/hindsight-go-port/internal/db/fq"
	"github.com/nkopylov/hindsight-go-port/internal/db/pool"
	"github.com/nkopylov/hindsight-go-port/internal/harness/oracle"
	"github.com/nkopylov/hindsight-go-port/internal/harness/proc"
	"github.com/nkopylov/hindsight-go-port/internal/knowledge/kb"
	"github.com/nkopylov/hindsight-go-port/internal/tags"
)

var (
	oracleN    = flag.Int("oracle.n", 400, "searches per schema, and scoring cases")
	oracleSeed = flag.Uint64("oracle.seed", 80, "seed of the generated banks and searches")
)

type op struct {
	Op, Bank      string
	IDs           []string
	Docs          []kb.Document
	Updates       []kb.StatusUpdate
	Stages        []kb.PassageStage
	Replacements  []kb.PassageReplacement
	Filter        kb.DocumentFilter
	Ranges        []kb.PassageRange
	Limit, Offset int
	Text          *string
	Trunc         string
	Search        kb.Search
}

type answer struct {
	Result  any
	Error   string
	Seconds float64
}

type goSide struct {
	t     testing.TB
	pool  *pool.Pool
	store *Store
}

func (g *goSide) one(ctx context.Context, o op) (any, error) {
	s := g.store
	switch o.Op {
	case "ready":
		return nil, s.EnsureReady(ctx, o.Limit)
	case "created":
		return nil, s.BankCreated(ctx, o.Bank)
	case "deleted":
		return nil, s.BankDeleted(ctx, o.Bank)
	case "put":
		return s.PutDocuments(ctx, o.Bank, o.Docs)
	case "statuses":
		return s.SetStatuses(ctx, o.Bank, o.Updates)
	case "stage":
		return s.StagePassages(ctx, o.Bank, o.Stages)
	case "replace":
		return s.ReplacePassages(ctx, o.Bank, o.Replacements)
	case "delete":
		return s.DeleteDocuments(ctx, o.Bank, o.IDs)
	case "delete_some":
		return s.DeleteSomeDocuments(ctx, o.Bank, o.Limit)
	case "get":
		return s.GetDocuments(ctx, o.Bank, o.IDs)
	case "list":
		return s.ListDocuments(ctx, o.Bank, o.Filter)
	case "passages":
		return s.ListPassages(ctx, o.Bank, o.IDs)
	case "ranges":
		got, err := s.PassageRanges(ctx, o.Bank, o.Ranges)
		out := map[string][]kb.Passage{}
		for r, p := range got {
			out[fmt.Sprintf("%s|%d|%d", r.DocumentID, r.First, r.Last)] = p
		}
		return out, err
	case "media":
		return s.MediaKeys(ctx, o.Bank, o.IDs)
	case "derived":
		return s.DerivedDocuments(ctx, o.Bank, o.IDs)
	case "tags":
		return s.ListTags(ctx, o.Bank, o.Text, o.Limit, o.Offset)
	case "stats":
		return s.BankStats(ctx, o.IDs)
	case "series":
		return s.Timeseries(ctx, o.Bank, time.Date(2020, 1, 1, 0, 0, 0, 0, time.UTC), o.Trunc, o.Text)
	case "search":
		if o.Search.Trace != nil {
			o.Search.Trace = &kb.SearchTrace{}
		}
		got, err := s.Search(ctx, o.Bank, o.Search)
		nearby := map[string]kb.Passage{}
		for r, p := range got.Nearby {
			nearby[fmt.Sprintf("%s|%d", r.DocumentID, r.Index)] = p
		}
		out := map[string]any{"Hits": got.Hits, "Nearby": nearby}
		if o.Search.Trace != nil {
			o.Search.Trace.Seconds = nil
			out["Trace"] = o.Search.Trace
		}
		return out, err
	}
	return nil, errors.New(o.Op)
}

func (g *goSide) run(ctx context.Context, schema string, ops []op) []answer {
	ctx = fq.WithSchema(ctx, schema)
	out := make([]answer, len(ops))
	for i, o := range ops {
		start := clock.MonoNow()
		r, err := g.one(ctx, o)
		if err != nil {
			out[i] = answer{Error: err.Error()}
			continue
		}
		out[i] = answer{Result: r, Seconds: clock.Since(start).Seconds()}
	}
	return out
}

type pySide struct {
	t   testing.TB
	url string
	*oracle.Pool
}

func (p *pySide) run(ctx context.Context, schema string, ops []op) []answer {
	var raw string
	if err := p.CallInto(ctx, "kbstore.run", map[string]any{"database_url": p.url, "schema": schema, "ops": ops}, &raw); err != nil {
		p.t.Fatal(err)
	}
	var out []answer
	if err := json.Unmarshal([]byte(raw), &out); err != nil {
		p.t.Fatal(err)
	}
	return out
}

type side interface {
	run(ctx context.Context, schema string, ops []op) []answer
}

// plain is v as decoded JSON without nulls, empty lists and empty objects; times are left out when
// the two answers come from different databases.
func plain(t testing.TB, v any, times bool) any {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	var x any
	if err := json.Unmarshal(b, &x); err != nil {
		t.Fatal(err)
	}
	return prune(x, times)
}

func prune(v any, times bool) any {
	switch v := v.(type) {
	case map[string]any:
		for k, x := range v {
			if x = prune(x, times); x == nil || !times && (k == "CreatedAt" || k == "UpdatedAt" || k == "LastDocumentAt") {
				delete(v, k)
			} else {
				v[k] = x
			}
		}
		if len(v) == 0 {
			return nil
		}
	case []any:
		for i := range v {
			v[i] = prune(v[i], times)
		}
		if len(v) == 0 {
			return nil
		}
	}
	return v
}

func sortList(v any) {
	if l, ok := v.([]any); ok {
		slices.SortFunc(l, func(a, b any) int { return strings.Compare(fmt.Sprint(a), fmt.Sprint(b)) })
	}
}

func firstDiff(path string, a, b any) string {
	if reflect.DeepEqual(a, b) {
		return ""
	}
	switch x := a.(type) {
	case map[string]any:
		if y, ok := b.(map[string]any); ok {
			for k := range x {
				if d := firstDiff(path+"."+k, x[k], y[k]); d != "" {
					return d
				}
			}
			for k := range y {
				if _, ok := x[k]; !ok {
					return firstDiff(path+"."+k, nil, y[k])
				}
			}
		}
	case []any:
		if y, ok := b.([]any); ok && len(x) == len(y) {
			for i := range x {
				if d := firstDiff(fmt.Sprintf("%s[%d]", path, i), x[i], y[i]); d != "" {
					return d
				}
			}
		}
	}
	return fmt.Sprintf("%s: go %.300v, python %.300v", path, a, b)
}

func compare(t testing.TB, what string, ops []op, got, want []answer, times bool) {
	t.Helper()
	bad := 0
	for i := range ops {
		g, w := plain(t, got[i].Result, times), plain(t, want[i].Result, times)
		if ops[i].Op == "statuses" || ops[i].Op == "delete" {
			// RETURNING follows the plan's join order, which neither side promises.
			sortList(g)
			sortList(w)
		}
		d := firstDiff("", g, w)
		// asyncpg appends the server's DETAIL.
		message, _, _ := strings.Cut(want[i].Error, "\n")
		if (message == "") != (got[i].Error == "") || !strings.Contains(got[i].Error, message) {
			d = fmt.Sprintf("go error %q, python error %q", got[i].Error, want[i].Error)
		}
		if d != "" {
			if bad++; bad <= 5 {
				o, _ := json.Marshal(ops[i])
				t.Errorf("%s: op %d (%s): %s\n%.700s", what, i, ops[i].Op, d, o)
			}
		}
	}
	if bad > 0 {
		t.Fatalf("%s: %d of %d answers differ", what, bad, len(ops))
	}
}

const oracleDim = 24

var (
	words = strings.Fields("the of and gateway session token invoice merger zx4417 alpha beta kettle übergröße Größe код поиск 知识库 検索 " +
		"don't re-entry foo_bar 3.14 a@b.example naïve filler filler filler report report table")
	tagVocab = []string{"a", "b", "c", "team:x", "team:y", "a%b", "a_b"}
	media    = []kb.MediaType{kb.MediaDocument, kb.MediaImage, kb.MediaAudio, kb.MediaVideo, kb.MediaText}
)

type gen struct {
	*rand.Rand
	centers [][]float64
	recent  [][]float64
	texts   []string
}

func newGen(seed uint64) *gen {
	g := &gen{Rand: rand.New(rand.NewPCG(seed, 8))}
	for range 12 {
		g.centers = append(g.centers, g.noise(1))
	}
	return g
}

func (g *gen) noise(scale float64) []float64 {
	v := make([]float64, oracleDim)
	for i := range v {
		v[i] = g.NormFloat64() * scale
	}
	return v
}

func (g *gen) vector() []float64 {
	if len(g.recent) > 0 && g.IntN(8) == 0 {
		return g.recent[g.IntN(len(g.recent))]
	}
	v := g.noise(0.3)
	var norm float64
	for i, c := range g.centers[g.IntN(len(g.centers))] {
		v[i] += c
		norm += v[i] * v[i]
	}
	for i := range v {
		v[i] /= math.Sqrt(norm)
	}
	if len(g.recent) < 40 {
		g.recent = append(g.recent, v)
	} else {
		g.recent[g.IntN(40)] = v
	}
	return v
}

func (g *gen) text() string {
	if len(g.texts) > 0 && g.IntN(10) == 0 {
		return g.texts[g.IntN(len(g.texts))]
	}
	if g.IntN(25) == 0 {
		return []string{"", " \n ", "\u00a0\u3000", "\u200b"}[g.IntN(4)]
	}
	w := make([]string, 1+g.IntN(14))
	for i := range w {
		w[i] = words[g.IntN(len(words))]
	}
	if g.IntN(5) == 0 {
		w = append(w, fmt.Sprintf("code%d", g.IntN(300)))
	}
	s := strings.Join(w, " ")
	g.texts = append(g.texts, s)
	return s
}

func maybe[T any](g *gen, one int, v T) *T {
	if g.IntN(one) == 0 {
		return nil
	}
	return &v
}

func (g *gen) tagList() []string {
	var out []string
	for _, t := range tagVocab {
		if g.IntN(4) == 0 {
			out = append(out, t)
		}
	}
	return out
}

func (g *gen) passage(m kb.MediaType, doc string, i int) kb.Passage {
	p := kb.Passage{Index: i, Modality: kb.Text, Embedding: g.vector(), ViewOf: nil}
	extra := func(role string, n int) {
		for k := range n {
			p.ExtraVectors = append(p.ExtraVectors, kb.RoleVector{Role: role, N: k, Embedding: g.vector()})
		}
	}
	key := fmt.Sprintf("media/%s/%d-%d", doc, i, g.IntN(2))
	switch m {
	case kb.MediaText:
		p.Text = maybe(g, 30, g.text())
		if g.IntN(3) > 0 {
			extra("window", 1)
		}
	case kb.MediaDocument:
		p.Modality, p.Page, p.MediaKey = kb.Image, new(i+1), &key
		p.Text = maybe(g, 4, g.text())
		extra("band", g.IntN(4))
		extra("page_text", g.IntN(2))
		extra("unit", g.IntN(4))
		extra("sentence", g.IntN(4))
	case kb.MediaImage:
		p.Modality, p.MediaKey = kb.Image, &key
		if g.IntN(2) == 0 {
			p.ViewOf = new("model")
		}
	default:
		p.Modality, p.MediaKey = kb.Modality(m), &key
		p.StartMS, p.EndMS = new(i*25000), new(i*25000+30000)
		p.Text = maybe(g, 2, g.text())
	}
	return p
}

func (g *gen) passages(m kb.MediaType, doc string, from, n int) []kb.Passage {
	out := make([]kb.Passage, n)
	for i := range out {
		out[i] = g.passage(m, doc, from+i)
	}
	return out
}

func docName(i int) string {
	return fmt.Sprintf("%s-%03d", []string{"doc", "Doc", "ä", "知"}[i%4], i)
}

func (g *gen) document(i, version int) kb.Document {
	id := docName(i)
	d := kb.Document{ID: id, Filename: maybe(g, 4, id+"_100%.bin"), ContentType: "application/x", MediaType: media[i%len(media)],
		SizeBytes: g.Int64N(1 << 33), StorageKey: maybe(g, 9, fmt.Sprintf("%s/v%d", id, version)), ContentHash: fmt.Sprintf("h%d", version),
		Status: kb.Pending, Tags: g.tagList(), ContentTokens: g.IntN(5000)}
	if i > 0 && g.IntN(6) == 0 {
		d.SourceDocumentID = new(docName(g.IntN(i)))
	}
	return d
}

// writes fills bank with documents from to to, in batches, some through staged pieces.
func (g *gen) writes(bank string, from, to, version int) []op {
	var ops []op
	for lo := from; lo < to; lo += 9 {
		var docs []kb.Document
		var stages, more []kb.PassageStage
		var repl []kb.PassageReplacement
		for i := lo; i < min(lo+9, to); i++ {
			d := g.document(i, version)
			docs = append(docs, d)
			n := 1 + g.IntN(6)
			if i%40 == 4 {
				n = 300
			}
			if d.MediaType == kb.MediaImage {
				n = 1 + g.IntN(3)
			}
			r := kb.PassageReplacement{DocumentID: d.ID, StorageKey: d.StorageKey}
			if g.IntN(4) == 0 || i%80 == 44 {
				a := n / 2
				stages = append(stages, kb.PassageStage{DocumentID: d.ID, StorageKey: d.StorageKey, Passages: g.passages(d.MediaType, d.ID, 0, a)})
				more = append(more, kb.PassageStage{DocumentID: d.ID, StorageKey: d.StorageKey, Passages: g.passages(d.MediaType, d.ID, a, n-a), Staged: a})
				r.Staged = n
				if a == 0 {
					more[len(more)-1].Staged = 0
				}
			}
			r.Passages = g.passages(d.MediaType, d.ID, r.Staged, n-min(n-1, r.Staged))
			repl = append(repl, r)
		}
		ops = append(ops, op{Op: "put", Bank: bank, Docs: docs}, op{Op: "stage", Bank: bank, Stages: stages},
			op{Op: "stage", Bank: bank, Stages: more}, op{Op: "replace", Bank: bank, Replacements: repl})
	}
	return ops
}

// churn changes and reads a filled bank at random.
func (g *gen) churn(bank string, docs, n int) []op {
	pick := func(most int) []string {
		out := map[string]bool{}
		for range 1 + g.IntN(most) {
			out[docName(g.IntN(docs+3))] = true
		}
		var ids []string
		for id := range out {
			ids = append(ids, id)
		}
		slices.Sort(ids)
		g.Shuffle(len(ids), func(i, j int) { ids[i], ids[j] = ids[j], ids[i] })
		return ids
	}
	key := func(id string) *string {
		return []*string{nil, new(id + "/v1"), new(id + "/v2"), new("gone")}[g.IntN(4)]
	}
	var ops []op
	for range n {
		o := op{Bank: bank}
		switch g.IntN(9) {
		case 0:
			o.Op = "put"
			for _, id := range pick(4) {
				var i int
				_, _ = fmt.Sscanf(id[len(id)-3:], "%d", &i)
				o.Docs = append(o.Docs, g.document(i, 2))
			}
		case 1, 2:
			o.Op = "statuses"
			for _, id := range pick(5) {
				st := []kb.Status{kb.Pending, kb.Processing, kb.Ready, kb.Failed}[g.IntN(4)]
				o.Updates = append(o.Updates, kb.StatusUpdate{DocumentID: id, Status: st, Error: maybe(g, 2, "boom"), StorageKey: key(id), DropFile: g.IntN(8) == 0})
			}
		case 3, 4:
			o.Op = "stage"
			for _, id := range pick(3) {
				at := g.IntN(2) * 1000
				o.Stages = append(o.Stages, kb.PassageStage{DocumentID: id, StorageKey: key(id), Passages: g.passages(kb.MediaText, id, at, g.IntN(5)), Staged: at})
			}
		case 5, 6:
			o.Op = "replace"
			for _, id := range pick(3) {
				at := g.IntN(6)
				o.Replacements = append(o.Replacements, kb.PassageReplacement{DocumentID: id, StorageKey: key(id),
					Passages: g.passages(media[g.IntN(5)], id, at, g.IntN(5)), Staged: at})
			}
		case 7:
			o.Op, o.IDs = "delete", pick(2)
		case 8:
			o.Op, o.Limit = "delete_some", g.IntN(2)
		}
		ops = append(ops, o)
	}
	return ops
}

func (g *gen) reads(bank string, docs, n int) []op {
	ops := []op{{Op: "stats", IDs: []string{bank, "nope"}}, {Op: "series", Bank: bank, Trunc: "day"}, {Op: "series", Bank: bank, Trunc: "week"},
		{Op: "series", Bank: bank, Trunc: "hour", Text: new("image")}, {Op: "tags", Bank: bank, Limit: 100}}
	all := make([]string, docs)
	for i := range all {
		all[i] = docName(i)
	}
	ops = append(ops, op{Op: "get", Bank: bank, IDs: all}, op{Op: "passages", Bank: bank, IDs: all}, op{Op: "derived", Bank: bank, IDs: all})
	for range n {
		var ranges []kb.PassageRange
		for range g.IntN(5) {
			a := g.IntN(8)
			ranges = append(ranges, kb.PassageRange{DocumentID: docName(g.IntN(docs + 2)), First: a, Last: a + g.IntN(5)})
		}
		f := kb.DocumentFilter{Limit: 1 + g.IntN(30), Offset: g.IntN(12), Tags: g.tagList()}
		if g.IntN(2) == 0 {
			f.Tags = nil
		}
		if g.IntN(2) == 0 {
			f.Query = new([]string{"doc", "0%", "Ä", "_", "", "知", "!"}[g.IntN(7)])
		}
		if g.IntN(3) == 0 {
			f.Status = new([]string{"ready", "failed", ""}[g.IntN(3)])
		}
		if g.IntN(3) == 0 {
			f.MediaType = new(string(media[g.IntN(5)]))
		}
		ops = append(ops, op{Op: "ranges", Bank: bank, Ranges: ranges}, op{Op: "list", Bank: bank, Filter: f},
			op{Op: "tags", Bank: bank, Text: maybe(g, 3, []string{"A*", "team:*", "a_b", "%", "", "*"}[g.IntN(6)]), Limit: 1 + g.IntN(5), Offset: g.IntN(3)},
			op{Op: "media", Bank: bank, IDs: all[:g.IntN(len(all))]})
	}
	return ops
}

func (g *gen) group(depth int) tags.Group {
	if depth <= 1 || g.IntN(3) == 0 {
		return tags.Group{Kind: tags.Leaf, Tags: append([]string{}, g.tagList()...), Match: tags.Matches[g.IntN(len(tags.Matches))], Resolve: tags.ResolveExact}
	}
	switch g.IntN(3) {
	case 0:
		child := g.group(depth - 1)
		return tags.Group{Kind: tags.Not, Filter: &child}
	case 1:
		return tags.Group{Kind: tags.And, Filters: []tags.Group{g.group(depth - 1), g.group(depth - 1)}}
	}
	return tags.Group{Kind: tags.Or, Filters: []tags.Group{g.group(depth - 1), g.group(depth - 1)}}
}

func (g *gen) searches(bank string, docs, n int) []op {
	out := make([]op, n)
	for i := range out {
		q := kb.Search{Vector: g.vector(), TopK: []int{1, 3, 10, 25, 60, 150, 400}[g.IntN(7)], TextWeight: []float64{0.6, 0.7, 0, 1, 0.33}[g.IntN(5)],
			KeywordWeight: []float64{0.2, 0.2, 0.35, 0, 1}[g.IntN(5)], Around: []int{0, 1, 2, 5}[g.IntN(4)]}
		q.Filters.TagsMatch = tags.Any
		if g.IntN(4) > 0 {
			q.QueryText = new(g.text())
		}
		if g.IntN(4) > 0 {
			q.Trace = &kb.SearchTrace{}
		}
		if g.IntN(3) == 0 {
			q.Filters.Tags = g.tagList()
			q.Filters.TagsMatch = tags.Matches[g.IntN(len(tags.Matches))]
		}
		if g.IntN(4) == 0 {
			for range 1 + g.IntN(2) {
				q.Filters.TagGroups = append(q.Filters.TagGroups, g.group(1+g.IntN(3)))
			}
		}
		if g.IntN(4) == 0 {
			for range 1 + g.IntN(20) {
				q.Filters.DocumentIDs = append(q.Filters.DocumentIDs, docName(g.IntN(docs+5)))
			}
		}
		if g.IntN(4) == 0 {
			for range 1 + g.IntN(2) {
				q.Filters.MediaTypes = append(q.Filters.MediaTypes, string(media[g.IntN(5)]))
			}
		}
		b := bank
		if i%50 == 49 {
			b = []string{"memory", "missing", "empty"}[g.IntN(3)]
		}
		out[i] = op{Op: "search", Bank: b, Search: q}
	}
	return out
}

func startOracle(t testing.TB, url string) *pySide {
	t.Helper()
	root := dbtest.RepoRoot()
	prof, err := proc.LoadProfile(filepath.Join(root, "harness", "profiles"), "p1-ref")
	if err != nil {
		t.Fatal(err)
	}
	env, err := prof.Expand(map[string]string{"HSRUN_PORT": "0", "HSRUN_DATABASE_URL": url,
		"HSRUN_PROXY_URL": "http://127.0.0.1:1", "HSRUN_FLASHRANK_CACHE": t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	py, err := oracle.Start(oracle.Options{Script: filepath.Join(root, "tools", "pyoracle", "kbstore_server.py"), Timeout: 10 * time.Minute, Env: env})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(py.Close)
	return &pySide{t, url, py}
}

func dump(t testing.TB, p *pool.Pool, schema string) []string {
	t.Helper()
	ctx := context.Background()
	c, err := p.Acquire(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer c.Release()
	var out []string
	for _, sql := range []string{
		"SELECT 'doc ' || (to_jsonb(d) - 'created_at' - 'updated_at')::text FROM %[1]s.kb_documents d",
		"SELECT 'passage ' || to_jsonb(d)::text FROM %[1]s.kb_passages d",
		"SELECT 'vector ' || to_jsonb(d)::text FROM %[1]s.kb_passage_vectors d",
		"SELECT 'staged ' || to_jsonb(d)::text FROM %[1]s.kb_staged_passages d",
		"SELECT 'staged vector ' || to_jsonb(d)::text FROM %[1]s.kb_staged_passage_vectors d",
		"SELECT 'index ' || replace(indexdef, '%[1]s.', '') FROM pg_indexes WHERE schemaname = '%[1]s' AND tablename LIKE 'kb%%'",
		"SELECT 'column ' || c.relname || ' ' || format_type(a.atttypid, a.atttypmod) FROM pg_attribute a JOIN pg_class c ON c.oid = a.attrelid " +
			"WHERE c.relnamespace = '%[1]s'::regnamespace AND c.relname LIKE 'kb%%' AND a.attname = 'embedding'",
	} {
		rows, err := queryStrings(ctx, c.Conn, fmt.Sprintf(sql, schema))
		if err != nil {
			t.Fatal(err)
		}
		slices.Sort(rows)
		out = append(out, rows...)
	}
	return out
}

func compareDumps(t testing.TB, what string, p *pool.Pool, a, b string) int {
	t.Helper()
	x, y := dump(t, p, a), dump(t, p, b)
	for i := range min(len(x), len(y)) {
		if x[i] != y[i] {
			t.Fatalf("%s: row %d:\n%s: %.600s\n%s: %.600s", what, i, a, x[i], b, y[i])
		}
	}
	if len(x) != len(y) {
		t.Fatalf("%s: %d rows and %d", what, len(x), len(y))
	}
	return len(x)
}

func sideSchemas() (goSchema, pySchema string) {
	return fmt.Sprint("kbs_go_", os.Getpid()), fmt.Sprint("kbs_py_", os.Getpid())
}

// TestOracleStore: each side fills a schema of its own with the same bank and the rows and indexes
// are equal; both read and search both schemas with equal answers; then each side extends and
// changes the other's bank, and all of it holds again.
func TestOracleStore(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Minute)
	defer cancel()
	const bank, docs = "kb'1", 130
	a, b := sideSchemas()
	url, p := testDB(t, a, b)
	g, py := &goSide{t, p, New(p, fq.Names{Configured: a}, 0)}, startOracle(t, url)
	gen := newGen(*oracleSeed)
	for _, s := range []string{a, b} {
		for _, id := range []string{bank, "empty", "other"} {
			addBank(t, p, s, id, "knowledge")
		}
		addBank(t, p, s, "memory", "memory")
		// A vacuum between the two sides' searches reorders the rows of equal keyword rank at the cut.
		for _, table := range []string{"kb_documents", "kb_passages", "kb_passage_vectors"} {
			exec(t, p, "ALTER TABLE "+s+"."+table+" SET (autovacuum_enabled = false)")
		}
	}
	both := func(what string, first, second side, ops []op) {
		t.Helper()
		x, y := first.run(ctx, a, ops), second.run(ctx, b, ops)
		if first == side(py) {
			x, y = y, x
		}
		compare(t, what, ops, x, y, false)
		t.Logf("%s: %d operations, %d equal rows", what, len(ops), compareDumps(t, what, p, a, b))
	}
	same := func(what string) {
		t.Helper()
		for _, s := range []string{a, b} {
			c, err := p.Acquire(ctx)
			if err != nil {
				t.Fatal(err)
			}
			for _, table := range []string{"kb_documents", "kb_passages", "kb_passage_vectors"} {
				if _, err := c.Exec(ctx, "ANALYZE "+s+"."+table); err != nil {
					t.Fatal(err)
				}
			}
			c.Release()
			ops := append(gen.reads(bank, docs+20, 60), gen.searches(bank, docs, *oracleN)...)
			got, want := g.run(ctx, s, ops), py.run(ctx, s, ops)
			compare(t, what+" in "+s, ops, got, want, true)
			hits, errs := 0, 0
			for i, o := range ops {
				if o.Op == "search" {
					if got[i].Error != "" {
						errs++
					} else if len(got[i].Result.(map[string]any)["Hits"].([]kb.SearchHit)) > 0 {
						hits++
					}
				}
			}
			t.Logf("%s in %s: %d answers equal, %d searches with hits, %d refused", what, s, len(ops), hits, errs)
		}
	}
	both("fill", g, py, append([]op{{Op: "ready", Limit: oracleDim}, {Op: "deleted", Bank: "other"}, {Op: "created", Bank: "other"}},
		gen.writes(bank, 0, docs, 1)...))
	same("filled")
	both("the other's bank", py, g, append([]op{{Op: "ready", Limit: oracleDim}, {Op: "ready", Limit: oracleDim + 1}, {Op: "ready", Limit: oracleDim}},
		append(gen.writes(bank, docs-10, docs+20, 2), gen.churn(bank, docs+20, 300)...)...))
	same("changed")
	both("back", g, py, gen.churn(bank, docs+20, 300))
	same("changed twice")
	both("emptied", g, py, []op{{Op: "delete_some", Bank: bank, Limit: 40}, {Op: "delete_some", Bank: bank, Limit: 1000}, {Op: "deleted", Bank: bank}})
}

// TestOracleHalfvec: above 2,000 dimensions the index and the search cast to halfvec, and above
// 4,000 nothing is indexed.
func TestOracleHalfvec(t *testing.T) {
	ctx := context.Background()
	a, b := sideSchemas()
	url, p := testDB(t, a, b)
	g, py := &goSide{t, p, New(p, fq.Names{Configured: a}, 0)}, startOracle(t, url)
	for _, s := range []string{a, b} {
		addBank(t, p, s, "kb", "knowledge")
	}
	r := rand.New(rand.NewPCG(1, 2))
	vector := func(dim int) []float64 {
		v := make([]float64, dim)
		for i := range v {
			v[i] = r.NormFloat64()
		}
		return v
	}
	for _, dim := range []int{4001, 2001, 3072} {
		doc := op{Op: "put", Bank: "kb", Docs: []kb.Document{{ID: "d", ContentType: "t", MediaType: kb.MediaText, ContentHash: "h", Status: kb.Pending}}}
		var ps []kb.Passage
		for i := range 40 {
			ps = append(ps, kb.Passage{Index: i, Modality: kb.Text, Text: new("x"), Embedding: vector(dim),
				ExtraVectors: []kb.RoleVector{{Role: "window", Embedding: vector(dim)}}})
		}
		ops := []op{{Op: "ready", Limit: dim}, {Op: "created", Bank: "kb"}, doc, {Op: "replace", Bank: "kb", Replacements: []kb.PassageReplacement{{DocumentID: "d", Passages: ps}}}}
		compare(t, "fill", ops, g.run(ctx, a, ops), py.run(ctx, b, ops), false)
		compareDumps(t, fmt.Sprint(dim), p, a, b)
		var searches []op
		for range 20 {
			searches = append(searches, op{Op: "search", Bank: "kb", Search: kb.Search{Vector: vector(dim), TopK: 10, TextWeight: 0.6, Filters: kb.Filters{TagsMatch: tags.Any}, Trace: &kb.SearchTrace{}}})
		}
		py.run(ctx, a, ops[:1])
		compare(t, "search", searches, g.run(ctx, a, searches), py.run(ctx, a, searches), true)
		drop := []op{{Op: "delete", Bank: "kb", IDs: []string{"d"}}}
		g.run(ctx, a, drop)
		py.run(ctx, b, drop)
	}
}

func TestOracleScore(t *testing.T) {
	py := startOracle(t, "postgresql://unused")
	r := rand.New(rand.NewPCG(*oracleSeed, 3))
	floats := func(n int) []float64 {
		out := make([]float64, n)
		for i := range out {
			if out[i] = r.Float64(); r.IntN(6) == 0 {
				out[i] = 0
			}
		}
		return out
	}
	var calls []oracle.BatchCall
	var got []any
	add := func(args map[string]any, v any) {
		calls, got = append(calls, oracle.BatchCall{Fn: "kbstore.score", Args: args}), append(got, v)
	}
	for range *oracleN * 5 {
		roles := map[string][]float64{}
		for _, role := range []string{"window", "band", "page_text", "unit", "sentence"} {
			if r.IntN(3) == 0 {
				roles[role] = floats(1 + r.IntN(4))
			}
		}
		primary, weight, n := r.Float64(), r.Float64(), 1+r.IntN(12)
		add(map[string]any{"kind": "page", "primary": primary, "roles": roles, "weight": weight}, PageScore(primary, roles, weight))
		ids, hasText := make([]string, n), make([]bool, n)
		for i := range ids {
			ids[i], hasText[i] = fmt.Sprint(r.IntN(4)), r.IntN(3) > 0
		}
		scores, keyword := floats(n), floats(n)
		add(map[string]any{"kind": "prior", "ids": ids, "scores": scores}, WithDocumentPrior(ids, scores))
		add(map[string]any{"kind": "fuse", "dense": scores, "keyword": keyword, "weight": weight, "has_text": hasText}, FuseKeyword(scores, keyword, weight, hasText))
	}
	res, err := py.CallMany(context.Background(), calls, 500)
	if err != nil {
		t.Fatal(err)
	}
	for i, w := range res {
		if w.Err != nil {
			t.Fatal(w.Err)
		}
		var want any
		if err := json.Unmarshal(w.Raw, &want); err != nil {
			t.Fatal(err)
		}
		if d := firstDiff("", plain(t, got[i], true), want); d != "" {
			t.Fatalf("case %d %v: %s", i, calls[i].Args, d)
		}
	}
}
