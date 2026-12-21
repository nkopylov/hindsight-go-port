package observationtree

import (
	"compress/gzip"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math/rand/v2"
	"os"
	"path"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nkopylov/hindsight-go-port/internal/clock"
	"github.com/nkopylov/hindsight-go-port/internal/httpapi/apiresp"
)

func utc(y int, m time.Month, d int) *time.Time {
	t := time.Date(y, m, d, 0, 0, 0, 0, time.UTC)
	return &t
}

func build(obs []Observation) *Folder { return Build(obs, "Memories", time.UTC) }

func topics(f *Folder) []File {
	var out []File
	for _, file := range IterFiles(f) {
		if file.Kind == "topic" {
			out = append(out, file)
		}
	}
	return out
}

func paths(f *Folder) []string {
	var out []string
	for _, file := range IterFiles(f) {
		out = append(out, file.Path)
	}
	return out
}

func filesOf(obs []Observation) map[string]string {
	out := map[string]string{}
	for _, f := range topics(build(obs)) {
		for _, o := range f.Observations {
			out[o.ID] = f.Path
		}
	}
	return out
}

func kept(before, after map[string]string) float64 {
	common, same := 0, 0
	for id, p := range before {
		if q, ok := after[id]; ok {
			common++
			if p == q {
				same++
			}
		}
	}
	return float64(same) / float64(common)
}

func smallBank() []Observation {
	topics := []struct {
		name string
		ents []string
	}{{"redis", []string{"Redis", "TTL", "cache"}}, {"postgres", []string{"Postgres", "locking", "migration"}}, {"gpu", []string{"GPU", "vLLM", "Gemma"}}}
	var obs []Observation
	for _, tp := range topics {
		for i := range LeafMax {
			obs = append(obs, Observation{ID: fmt.Sprintf("%s-%d", tp.name, i), Text: fmt.Sprintf("%s fact %d", tp.name, i),
				ProofCount: i%7 + 1, Entities: []string{tp.ents[i%3], tp.ents[(i+1)%3], fmt.Sprintf("PR #%d", i), fmt.Sprintf("%08xa", i), "user"},
				MentionedAt: utc(2026, 10, 1+i%28)})
		}
	}
	return append(obs, Observation{ID: "lonely", Text: "no entity here", ProofCount: 1, Entities: []string{"#42"}})
}

// realisticBank is the reference test's _realistic_bank(seed): its random draws are Python's, so
// the banks come from the golden corpus.
func realisticBank(t *testing.T, name string) []Observation {
	t.Helper()
	f, err := os.Open("../../testdata/obstree/" + name + ".json.gz")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = f.Close() }()
	zr, err := gzip.NewReader(f)
	if err != nil {
		t.Fatal(err)
	}
	raw, err := io.ReadAll(zr)
	if err != nil {
		t.Fatal(err)
	}
	var doc struct {
		Input goldenInput `json:"input"`
	}
	if err := json.Unmarshal(raw, &doc); err != nil {
		t.Fatal(err)
	}
	obs, _ := doc.Input.observations(t)
	return obs
}

func sample(r *rand.Rand, obs []Observation, n int) []Observation {
	idx := r.Perm(len(obs))[:n]
	out := make([]Observation, n)
	for i, j := range idx {
		out[i] = obs[j]
	}
	return out
}

func strays(n int, months ...time.Month) []Observation {
	out := make([]Observation, n)
	for i := range out {
		out[i] = Observation{ID: fmt.Sprintf("stray-%d", i), Text: fmt.Sprintf("stray %d", i), ProofCount: 1,
			Entities: []string{fmt.Sprintf("oneoff-%d", i)}, MentionedAt: utc(2026, months[i%len(months)], 1+i%28)}
	}
	return out
}

func subjects(names []string) []Observation {
	var out []Observation
	for _, n := range names {
		for i := range LeafMax {
			out = append(out, Observation{ID: fmt.Sprintf("%s-%d", n, i), Text: fmt.Sprintf("%s fact %d", n, i), ProofCount: 1,
				Entities: []string{n, fmt.Sprintf("%s-detail-%d", n, i%5)}})
		}
	}
	return out
}

func TestGroupsBySubjectAndKeepsEverything(t *testing.T) {
	obs := smallBank()
	tree := build(obs)
	var placed, all []string
	for _, f := range topics(tree) {
		subj := map[string]bool{}
		for _, o := range f.Observations {
			placed = append(placed, o.ID)
			subj[strings.Split(o.ID, "-")[0]] = true
		}
		if len(subj) != 1 {
			t.Errorf("%s mixes %v", f.Path, subj)
		}
	}
	for _, o := range obs {
		all = append(all, o.ID)
	}
	slices.Sort(placed)
	slices.Sort(all)
	if !slices.Equal(placed, all) {
		t.Fatalf("placed %d of %d", len(placed), len(all))
	}
	ps := map[string]bool{}
	for _, f := range topics(tree) {
		ps[f.Path] = true
		if slices.Contains(strings.Split(f.Path, "-"), "pr") || strings.Contains(f.Path, "user") {
			t.Errorf("path %s named after an id or a role", f.Path)
		}
	}
	if !ps["misc.md"] {
		t.Error("no misc.md")
	}
	for _, f := range IterFiles(tree) {
		if f.Kind == "index" && !strings.HasSuffix(f.Path, "index.md") {
			t.Errorf("index at %s", f.Path)
		}
	}
	for _, f := range topics(tree) {
		if f.Path != "misc.md" {
			if !strings.Contains(f.Content, "(2026-10-01 00:00 · 1 source)") {
				t.Errorf("%s lacks the dated line", f.Path)
			}
			break
		}
	}
}

func treeText(f *Folder) []string {
	var out []string
	for _, file := range IterFiles(f) {
		out = append(out, file.Path, file.Content)
	}
	return out
}

func TestIsDeterministic(t *testing.T) {
	if !slices.Equal(treeText(build(smallBank())), treeText(build(smallBank()))) {
		t.Fatal("two builds differ")
	}
}

func TestInputOrderDoesNotChangeTheTree(t *testing.T) {
	obs := realisticBank(t, "syn-realistic")
	shuffled := sample(rand.New(rand.NewPCG(1, 1)), obs, len(obs))
	if !slices.Equal(treeText(build(obs)), treeText(build(shuffled))) {
		t.Fatal("order changed the tree")
	}
}

func TestRemovingAFewObservationsKeepsTheRestInPlace(t *testing.T) {
	obs := realisticBank(t, "syn-realistic")
	before := filesOf(obs)
	for trial := range 3 {
		r := rand.New(rand.NewPCG(uint64(trial), 0))
		if k := kept(before, filesOf(sample(r, obs, len(obs)-len(obs)/100))); k < 0.85 {
			t.Errorf("1%%, trial %d: %.3f kept", trial, k)
		}
		if k := kept(before, filesOf(sample(r, obs, len(obs)-len(obs)/20))); k < 0.65 {
			t.Errorf("5%%, trial %d: %.3f kept", trial, k)
		}
	}
}

func TestAddingAFewObservationsKeepsTheRestInPlace(t *testing.T) {
	obs := realisticBank(t, "syn-realistic")
	before := filesOf(obs)
	var extra []Observation
	for _, o := range sample(rand.New(rand.NewPCG(3, 3)), realisticBank(t, "syn-realistic-seed8"), len(obs)/100) {
		extra = append(extra, Observation{ID: "new-" + o.ID, Text: o.Text, ProofCount: 1, Entities: o.Entities})
	}
	if k := kept(before, filesOf(append(slices.Clone(obs), extra...))); k < 0.95 {
		t.Errorf("%.3f kept", k)
	}
}

func TestAnObservationThatFitsNoTopicGoesToMisc(t *testing.T) {
	obs := realisticBank(t, "syn-realistic")
	for k := 0; k < 4; k++ {
		i := k * (len(obs) / 4)
		obs[i].Entities = append(slices.Clone(obs[i].Entities), "document")
	}
	obs = append(obs, Observation{ID: "stray", Text: "delete a document's request history", ProofCount: 1,
		Entities: []string{"delete_document", "document"}})
	if where := filesOf(obs)["stray"]; !strings.HasPrefix(path.Base(where), "misc") {
		t.Fatalf("stray in %s", where)
	}
}

func TestMiscIsAFileNeverAFolder(t *testing.T) {
	re := regexp.MustCompile(`^misc-(\d{4}-(\d{2}|w\d{2})|undated)\.md$`)
	var misc []string
	for _, p := range paths(build(realisticBank(t, "syn-realistic"))) {
		if strings.Contains(p, "misc/") {
			t.Errorf("misc folder: %s", p)
		}
		if b := path.Base(p); strings.HasPrefix(b, "misc") {
			misc = append(misc, b)
		}
	}
	if len(misc) == 0 {
		t.Fatal("no misc file")
	}
	for _, b := range misc {
		if b != "misc.md" && !re.MatchString(b) {
			t.Errorf("misc file %s", b)
		}
	}
}

func topicPaths(obs []Observation) []string {
	var out []string
	for _, f := range topics(build(obs)) {
		out = append(out, f.Path)
	}
	slices.Sort(out)
	return out
}

func TestABigMiscIsSplitByMonth(t *testing.T) {
	obs := make([]Observation, LeafMax*2)
	for i := range obs {
		obs[i] = Observation{ID: fmt.Sprintf("m%d", i), Text: fmt.Sprintf("stray %d", i), ProofCount: 1,
			Entities: []string{fmt.Sprintf("oneoff-%d", i)}, MentionedAt: utc(2026, time.Month(9+i%3), 1+i%28)}
	}
	if got := topicPaths(obs); !slices.Equal(got, []string{"misc-2026-09.md", "misc-2026-10.md", "misc-2026-11.md"}) {
		t.Fatal(got)
	}
}

func weekBank() []Observation {
	obs := make([]Observation, LeafMax*2)
	for i := range obs {
		obs[i] = Observation{ID: fmt.Sprintf("m%d", i), Text: fmt.Sprintf("stray %d", i), ProofCount: 1,
			Entities: []string{fmt.Sprintf("oneoff-%d", i)}, MentionedAt: utc(2026, 11, 2+i%14)}
	}
	return obs
}

func TestAMonthTooBigForOneFileIsSplitByWeek(t *testing.T) {
	if got := topicPaths(weekBank()); !slices.Equal(got, []string{"misc-2026-w45.md", "misc-2026-w46.md"}) {
		t.Fatal(got)
	}
}

func TestASmallSubjectAmongTheLeftoversGetsItsOwnFile(t *testing.T) {
	var small []Observation
	for i := range SmallTopicMin {
		small = append(small, Observation{ID: fmt.Sprintf("retry-%d", i), Text: fmt.Sprintf("retry fact %d", i), ProofCount: 1,
			Entities: []string{"retryx", "MAX_ATTEMPTS"}, MentionedAt: utc(2026, 9, 3)})
	}
	tree := build(slices.Concat(smallBank(), strays(LeafMax, 9, 10), small))
	where := map[string]bool{}
	for _, f := range topics(tree) {
		for _, o := range f.Observations {
			if strings.HasPrefix(o.ID, "retry-") {
				where[f.Path] = true
			}
		}
	}
	if len(where) != 1 || (!where["retryx.md"] && !where["max-attempts.md"]) {
		t.Fatalf("small subject in %v", where)
	}
	if !strings.Contains(IterFiles(tree)[0].Content, "retryx") {
		t.Error("root index does not list retryx")
	}
}

func TestEachMiscFileIsTitledAfterItsOwnRows(t *testing.T) {
	var themed []Observation
	for _, tm := range []struct {
		tag   string
		month time.Month
	}{{"alpha", 9}, {"beta", 10}} {
		for i := range SmallTopicMin - 1 {
			themed = append(themed, Observation{ID: fmt.Sprintf("%s-%d", tm.tag, i), Text: fmt.Sprintf("%s %d", tm.tag, i), ProofCount: 1,
				Entities: []string{tm.tag, fmt.Sprintf("oneoff-%s-%d", tm.tag, i)}, MentionedAt: utc(2026, tm.month, 1+i%28)})
		}
	}
	about := map[string][]string{}
	for _, f := range IterFiles(build(slices.Concat(smallBank(), strays(LeafMax, 9, 10), themed))) {
		if strings.HasPrefix(f.Path, "misc-") {
			about[f.Path] = f.About
		}
	}
	if !slices.Contains(about["misc-2026-09.md"], "alpha") || slices.Contains(about["misc-2026-10.md"], "alpha") ||
		!slices.Contains(about["misc-2026-10.md"], "beta") {
		t.Fatal(about)
	}
}

func frontmatterOf(content string) map[string]string {
	if !strings.HasPrefix(content, "---\n") {
		return nil
	}
	block := content[4 : 4+strings.Index(content[4:], "\n---\n")]
	out := map[string]string{}
	for _, ln := range strings.Split(block, "\n") {
		if strings.HasPrefix(ln, " ") {
			continue
		}
		k, v, _ := strings.Cut(ln, ":")
		out[k] = strings.TrimSpace(v)
	}
	return out
}

func TestTheTreeIsAnOpenKnowledgeFormatBundle(t *testing.T) {
	files := IterFiles(build(realisticBank(t, "syn-realistic")))
	all := map[string]bool{}
	for _, f := range files {
		all[f.Path] = true
	}
	linkRe := regexp.MustCompile(`\]\(([^)]+\.md)\)`)
	for _, f := range files {
		meta := frontmatterOf(f.Content)
		if f.Kind == "index" {
			if f.Name != "index.md" {
				t.Errorf("index named %s", f.Name)
			}
			if f.Path == "index.md" {
				if len(meta) != 1 || meta["okf_version"] != `"`+OKFVersion+`"` {
					t.Errorf("root frontmatter %v", meta)
				}
			} else if meta != nil {
				t.Errorf("%s has frontmatter", f.Path)
			}
		} else {
			if f.Name == "index.md" || f.Name == "log.md" {
				t.Errorf("topic named %s", f.Name)
			}
			if meta == nil || meta["type"] == "" {
				t.Fatalf("%s: no type", f.Path)
			}
			var title, desc string
			var tags []string
			if json.Unmarshal([]byte(meta["title"]), &title) != nil || title != f.Title {
				t.Errorf("%s title %s", f.Path, meta["title"])
			}
			if json.Unmarshal([]byte(meta["description"]), &desc) != nil || desc == "" {
				t.Errorf("%s description %s", f.Path, meta["description"])
			}
			if json.Unmarshal([]byte(meta["tags"]), &tags) != nil || !slices.Equal(tags, f.About) {
				t.Errorf("%s tags %s", f.Path, meta["tags"])
			}
		}
		for _, m := range linkRe.FindAllStringSubmatch(f.Content, -1) {
			l := m[1]
			if !strings.HasPrefix(l, "./") && !strings.HasPrefix(l, "../") {
				t.Errorf("%s has a non-relative link %s", f.Path, l)
			}
			if target := path.Join(path.Dir(f.Path), l); !all[target] {
				t.Errorf("%s links to missing %s", f.Path, l)
			}
		}
	}
}

func TestFrontmatterTimestampsCarryAnOffset(t *testing.T) {
	var obs []Observation
	for i := range 3 {
		obs = append(obs, Observation{ID: fmt.Sprintf("o%d", i), Text: fmt.Sprintf("fact %d", i), ProofCount: 1,
			Entities: []string{"Redis"}, UpdatedAt: utc(2026, 10, i+1)})
	}
	meta := frontmatterOf(topics(build(obs))[0].Content)
	if meta["timestamp"] != "2026-10-03T00:00:00+00:00" {
		t.Fatal(meta)
	}
}

func TestATopicNeverTakesAReservedName(t *testing.T) {
	ps := paths(build(subjects([]string{"Index", "Log", "Misc", "Redis"})))
	if len(ps) != len(slices.Compact(slices.Sorted(slices.Values(ps)))) {
		t.Errorf("duplicate paths %v", ps)
	}
	n := 0
	for _, p := range ps {
		if p == "index.md" {
			n++
		}
		if p == "log.md" {
			t.Error("log.md")
		}
	}
	if n != 1 {
		t.Errorf("%d index.md", n)
	}
}

func TestNonLatinNamesKeepTheirLetters(t *testing.T) {
	ps := paths(build(subjects([]string{"北京", "東京", "서울", "Москва", "हिन्दी"})))
	for _, want := range []string{"北京.md", "東京.md", "서울.md", "москва.md", "हिन्दी.md"} {
		if !slices.Contains(ps, want) {
			t.Errorf("no %s in %v", want, ps)
		}
	}
}

func TestEveryPathIsLowercase(t *testing.T) {
	for _, obs := range [][]Observation{realisticBank(t, "syn-realistic"), subjects([]string{"Redis", "GPU", "Postgres", "Москва"}), weekBank()} {
		for _, p := range paths(build(obs)) {
			if p != strings.ToLower(p) {
				t.Errorf("path %s", p)
			}
		}
	}
}

func TestABankSmallEnoughForOneFileTitlesItsTopicAndKeepsItsPath(t *testing.T) {
	var obs []Observation
	for _, e := range []string{"Kafka", "Nginx", "Postgres", "Redis"} {
		for i := range 2 {
			obs = append(obs, Observation{ID: fmt.Sprintf("%s-%d", e, i), Text: fmt.Sprintf("%s fact %d", e, i), ProofCount: 1, Entities: []string{e}})
		}
	}
	ts := topics(build(obs))
	if len(ts) != 1 || ts[0].Path != "all.md" || ts[0].Title != "Kafka · Nginx" {
		t.Fatal(ts)
	}
	more := slices.Clone(obs)
	for i := range 2 {
		more = append(more, Observation{ID: fmt.Sprintf("Aardvark-%d", i), Text: fmt.Sprintf("Aardvark fact %d", i), ProofCount: 1, Entities: []string{"Aardvark"}})
	}
	if got := topicPaths(more); !slices.Equal(got, []string{"all.md"}) {
		t.Fatal(got)
	}
}

func TestTheResponseBodyMatchesTheTree(t *testing.T) {
	tree := build(smallBank())
	b, err := Response(tree).AppendJSON(nil)
	if err != nil {
		t.Fatal(err)
	}
	var back apiresp.ObservationTreeFolder
	if err := json.Unmarshal(b, &back); err != nil {
		t.Fatal(err)
	}
	again, err := back.AppendJSON(nil)
	if err != nil {
		t.Fatal(err)
	}
	if string(again) != string(b) {
		t.Fatal("body does not round-trip through the response model")
	}
	if back.ObservationCount != len(smallBank()) || len(back.Files) != len(tree.Files) || len(back.Folders) != len(tree.Folders) {
		t.Fatal("body does not match the tree")
	}
}

// Upstream test_a_large_bank_with_many_small_subjects_builds_in_seconds: the bound only catches a
// return to quadratic work or dense per-node centroids.
func TestALargeBankWithManySmallSubjectsBuildsInSeconds(t *testing.T) {
	r := rand.New(rand.NewPCG(7, 7))
	n := 20_000
	subjects := make([][]string, n/60)
	for s := range subjects {
		for j := range 3 + r.IntN(23) {
			subjects[s] = append(subjects[s], fmt.Sprintf("s%d-e%d", s, j))
		}
	}
	shared := make([]string, n/20)
	for j := range shared {
		shared[j] = fmt.Sprintf("shared-%d", j)
	}
	obs := make([]Observation, n)
	for i := range obs {
		subject := subjects[r.IntN(len(subjects))]
		perm := r.Perm(len(subject))[:min(len(subject), 1+r.IntN(4))]
		var ents []string
		for _, p := range perm {
			ents = append(ents, subject[p])
		}
		if r.Float64() < 0.4 {
			ents = append(ents, shared[r.IntN(len(shared))])
		}
		obs[i] = Observation{ID: fmt.Sprintf("%06d", i), Text: fmt.Sprintf("fact %d", i), ProofCount: 1, Entities: ents,
			MentionedAt: utc(2026, time.Month(1+i%12), 1+i%28)}
	}
	start := clock.MonoNow()
	tree := build(obs)
	elapsed := clock.Since(start)
	total := 0
	for _, f := range topics(tree) {
		total += len(f.Observations)
	}
	if total != n {
		t.Fatalf("%d of %d observations in topic files", total, n)
	}
	if elapsed > 30*time.Second {
		t.Fatalf("%.1fs", elapsed.Seconds())
	}
	t.Logf("%.2fs", elapsed.Seconds())
}

func TestAStoppedBuildReturnsInsteadOfFinishing(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if f, err := BuildContext(ctx, smallBank(), "Memories", time.UTC); !errors.Is(err, context.Canceled) || f != nil {
		t.Fatalf("got %v, %v", f, err)
	}
}
