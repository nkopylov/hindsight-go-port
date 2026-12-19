// Package observationtree lays a bank's observations out as a bounded tree of topic folders and
// markdown files, an Open Knowledge Format v0.2 bundle. No LLM; the same observations always give
// the same tree.
package observationtree

import (
	"cmp"
	"context"
	"slices"
	"sort"
	"strings"
	"time"
	"unicode"

	"github.com/nkopylov/hindsight-go-port/internal/pyfmt"
	"github.com/nkopylov/hindsight-go-port/internal/pyre"
)

const (
	LeafMax         = 120
	LeafMin         = 15
	SmallTopicMin   = 5
	branch          = 8
	maxDepth        = 6
	summaryTop      = 10
	relatedTop      = 3
	ubiquitousShare = 0.33
	seedOverlap     = 0.5
	shareToJoin     = 0.25
	MiscName        = "misc"
	LoneName        = "all"
	Index           = "index.md"
	OKFVersion      = "0.2"
	okfType         = "Memory Topic"
)

// Observation is one observation as the tree takes it: Entities are the names of the entities it
// is about (its own, or its source memories').
type Observation struct {
	ID            string
	Text          string
	ProofCount    int
	Entities      []string
	OccurredStart *time.Time
	OccurredEnd   *time.Time
	MentionedAt   *time.Time
	UpdatedAt     *time.Time
	Tags          []string
}

// File is a folder's index.md (Kind "index") or one topic listing every observation in it
// (Kind "topic"); Content is the same file as markdown.
type File struct {
	Path             string
	Name             string
	Kind             string
	Title            string
	ObservationCount int
	About            []string
	Related          []string
	Observations     []Observation
	Content          string
}

type Folder struct {
	Path             string
	Name             string
	Title            string
	ObservationCount int
	Folders          []*Folder
	Files            []File
}

// IterFiles is every file of the tree, a folder's own files before its subfolders'.
func IterFiles(f *Folder) []File {
	out := slices.Clone(f.Files)
	for _, sub := range f.Folders {
		out = append(out, IterFiles(sub)...)
	}
	return out
}

type node struct {
	members []int
	// clustered: grouped by entity (a topic or a rest), so it links to related topics.
	clustered   bool
	children    []*node
	topEntities []string
	slug        string
	path        string
	seed        string
	rest        bool
}

type builder struct {
	ctx  context.Context
	logs map[float64]float64
}

func (b *builder) log(x float64) float64 {
	if v, ok := b.logs[x]; ok {
		return v
	}
	v := crLog(x)
	b.logs[x] = v
	return v
}

var (
	roleEntities = map[string]bool{"user": true, "agent": true, "assistant": true}
	reserved     = map[string]bool{"index": true, "log": true}
	idLike       = pyre.MustCompile(`#\d|^(pr|issue|gh)[\s#-]*\d+$|^\d+$|(?=[0-9a-f]*\d)\b[0-9a-f]{7,}\b|:|\d+\.\d+\.\d+\.\d+`)
)

// Useful reports whether an entity may group observations: not a speaker role, not an id-like
// label (PR/issue numbers, hashes, namespaced labels, addresses).
func Useful(name string) bool {
	low := pyfmt.Lower(pyfmt.Strip(name))
	return low != "" && !roleEntities[low] && idLike.Search(low, 0) == nil
}

// Slug lowercases text and keeps letters, digits and combining marks of any script, every other
// run of code points becoming one dash; at most 40 code points, "topic" when nothing is left.
func Slug(text string) string {
	var b strings.Builder
	dash := false
	for _, c := range pyfmt.Lower(text) {
		if unicode.IsLetter(c) || unicode.IsNumber(c) || unicode.IsMark(c) {
			b.WriteRune(c)
			dash = false
		} else if !dash {
			b.WriteByte('-')
			dash = true
		}
	}
	s := strings.Trim(pyfmt.Slice(b.String(), 0, 40), "-")
	if s == "" {
		return "topic"
	}
	return s
}

func (b *builder) buildFeatures(obs []Observation) (*features, [][]int) {
	n := len(obs)
	perObs := make([][]string, n)
	df := map[string]int{}
	for i, o := range obs {
		seen := map[string]bool{}
		for _, e := range o.Entities {
			if !seen[e] && Useful(e) {
				seen[e] = true
				perObs[i] = append(perObs[i], e)
			}
		}
		slices.Sort(perObs[i])
		for _, e := range perObs[i] {
			df[e]++
		}
	}
	var vocab []string
	for e, c := range df {
		if c >= 2 && float64(c) <= ubiquitousShare*float64(n) {
			vocab = append(vocab, e)
		}
	}
	slices.Sort(vocab)
	index := make(map[string]int, len(vocab))
	for i, e := range vocab {
		index[e] = i
	}
	f := &features{vocab: vocab, n: n}
	obsCols := make([][]int, n)
	for i, ents := range perObs {
		var cs []int
		for _, e := range ents {
			if c, ok := index[e]; ok {
				cs = append(cs, c)
			}
		}
		obsCols[i] = cs
		if len(cs) == 0 {
			continue
		}
		weights := make([]float64, len(cs))
		sq := 0.0
		for j, c := range cs {
			weights[j] = b.log(float64(n) / float64(df[vocab[c]]))
			sq += float64(weights[j] * weights[j])
		}
		nm := sqrt(sq)
		for j, c := range cs {
			f.rows = append(f.rows, i)
			f.cols = append(f.cols, c)
			f.vals = append(f.vals, weights[j]/nm)
		}
	}
	return f, obsCols
}

func (b *builder) seedEntities(f *features, k int, exclude map[int]bool, minRows int) []int {
	mass := make([]float64, len(f.vocab))
	rowsByCol := make([][]int, len(f.vocab))
	for i, c := range f.cols {
		mass[c] += f.vals[i]
		if f.vals[i] > 0 {
			rowsByCol[c] = append(rowsByCol[c], f.rows[i])
		}
	}
	var candidates []int
	for c := range f.vocab {
		if len(rowsByCol[c]) >= minRows && !exclude[c] {
			candidates = append(candidates, c)
		}
	}
	slices.SortFunc(candidates, func(x, y int) int {
		if c := cmp.Compare(-roundNP9(mass[x]), -roundNP9(mass[y])); c != 0 {
			return c
		}
		return strings.Compare(f.vocab[x], f.vocab[y])
	})
	// A candidate is compared only with the chosen seeds it shares a row with.
	seedsOn := map[int][]int{}
	sizeOf := map[int]int{}
	var chosen []int
	for _, c := range candidates {
		rows := rowsByCol[c]
		shared := map[int]int{}
		for _, r := range rows {
			for _, o := range seedsOn[r] {
				shared[o]++
			}
		}
		overlaps := false
		for o, inter := range shared {
			if float64(inter)/float64(len(rows)+sizeOf[o]-inter) > seedOverlap {
				overlaps = true
				break
			}
		}
		if overlaps {
			continue
		}
		sizeOf[c] = len(rows)
		for _, r := range rows {
			seedsOn[r] = append(seedsOn[r], c)
		}
		chosen = append(chosen, c)
		if len(chosen) == k {
			break
		}
	}
	return chosen
}

func assign(f *features, seeds []int) []int {
	k := len(seeds)
	seedOf := make(map[int]int, k)
	for g, c := range seeds {
		seedOf[c] = g
	}
	labels := make([]int, f.n)
	best := make([]float64, f.n)
	for r := range labels {
		labels[r] = k
	}
	for i, c := range f.cols {
		g, ok := seedOf[c]
		if v, r := f.vals[i], f.rows[i]; ok && v > 0 && (labels[r] == k || v > best[r] || (v == best[r] && g < labels[r])) {
			labels[r], best[r] = g, v
		}
	}
	loose := 0
	for _, l := range labels {
		if l == k {
			loose++
		}
	}
	if loose == 0 || loose == f.n {
		return labels
	}
	type key struct{ g, col int }
	counts := map[key]int{}
	for i, r := range f.rows {
		if labels[r] < k {
			counts[key{labels[r], f.cols[i]}]++
		}
	}
	carriedBy := map[int][]int{}
	for kc, n := range counts {
		if n >= 2 {
			carriedBy[kc.col] = append(carriedBy[kc.col], kc.g)
		}
	}
	for _, gs := range carriedBy {
		slices.Sort(gs)
	}
	total := f.rowSums()
	entriesOf := make([][]int, f.n)
	for i, r := range f.rows {
		if labels[r] == k {
			entriesOf[r] = append(entriesOf[r], i)
		}
	}
	for r, entries := range entriesOf {
		if labels[r] != k {
			continue
		}
		shared := map[int]float64{}
		for _, i := range entries {
			for _, g := range carriedBy[f.cols[i]] {
				shared[g] += f.vals[i]
			}
		}
		t := total[r]
		if t == 0 {
			t = 1
		}
		join, top := k, 0.0
		for g, s := range shared {
			if part := s / t; part >= shareToJoin && (join == k || part > top || (part == top && g < join)) {
				join, top = g, part
			}
		}
		labels[r] = join
	}
	return labels
}

// split splits members (observation indices), whose features are sub (one row per member, in
// order); each child gets its slice of sub.
func (b *builder) split(sub *features, members []int, depth int, ancestors map[int]bool, leftovers bool) (*node, error) {
	if err := b.ctx.Err(); err != nil {
		return nil, err
	}
	nd := &node{members: members, clustered: true}
	minRows := LeafMin
	if leftovers {
		minRows = SmallTopicMin
	}
	if (len(members) <= LeafMax && !leftovers) || depth >= maxDepth {
		return nd, nil
	}
	local, k, need := sub, len(sub.vocab), 1
	if !leftovers {
		local, k, need = b.reweighted(sub), branch, 2
	}
	seeds := b.seedEntities(local, k, ancestors, minRows)
	if len(seeds) < need {
		return nd, nil
	}
	labels := assign(local, seeds)
	rest := len(seeds)
	for r, s := range local.rowSums() {
		if s == 0 {
			labels[r] = rest
		}
	}
	sizes := make([]int, rest+1)
	for _, l := range labels {
		sizes[l]++
	}
	for r, l := range labels {
		if l < rest && sizes[l] < minRows {
			labels[r] = rest
		}
	}
	kept := slices.Compact(slices.Sorted(slices.Values(labels)))
	if len(kept) < 2 && (!leftovers || kept[0] == rest) {
		return nd, nil
	}
	nd.children = nil
	parts := sub.partition(labels, rest+1)
	for _, c := range kept {
		anc := ancestors
		if c < rest {
			anc = make(map[int]bool, len(ancestors)+1)
			for a := range ancestors {
				anc[a] = true
			}
			anc[seeds[c]] = true
		}
		var sel []int
		for r, l := range labels {
			if l == c {
				sel = append(sel, members[r])
			}
		}
		child, err := b.split(parts[c], sel, depth+1, anc, c == rest)
		if err != nil {
			return nil, err
		}
		if c < rest {
			child.seed = local.vocab[seeds[c]]
		}
		child.rest = c == rest
		if child.rest && len(child.children) > 0 {
			nd.children = append(nd.children, child.children...)
		} else {
			nd.children = append(nd.children, child)
		}
	}
	return nd, nil
}

// entityCounts is how many of a folder's observations carry each entity, counted once for all
// its children.
type entityCounts struct {
	df map[int]int
	n  int
}

func countsOf(members []int, obsCols [][]int) *entityCounts {
	df := map[int]int{}
	for _, i := range members {
		for _, c := range obsCols[i] {
			df[c]++
		}
	}
	return &entityCounts{df, len(members)}
}

func (b *builder) distinctive(members []int, parent *entityCounts, obsCols [][]int, vocab []string, taken map[string]bool) []string {
	parentDF := parent.df
	df := map[int]int{}
	for _, i := range members {
		for _, c := range obsCols[i] {
			df[c]++
		}
	}
	type scored struct {
		score float64
		name  string
	}
	n, parentN := float64(len(members)), float64(parent.n)
	var all []scored
	for c, d := range df {
		if d >= 2 && !taken[vocab[c]] {
			p := float64(d) / n
			all = append(all, scored{float64(p * b.log(p/(float64(parentDF[c])/parentN))), vocab[c]})
		}
	}
	slices.SortFunc(all, func(x, y scored) int {
		if c := cmp.Compare(y.score, x.score); c != 0 {
			return c
		}
		return strings.Compare(y.name, x.name)
	})
	var out []string
	for _, s := range all {
		if s.score > 0 && len(out) < 5 {
			out = append(out, s.name)
		}
	}
	return out
}

func (b *builder) nameChildren(nd *node, obsCols [][]int, vocab []string, taken map[string]bool) {
	used := map[string]bool{}
	parent := countsOf(nd.members, obsCols)
	for _, child := range nd.children {
		child.topEntities = b.distinctive(child.members, parent, obsCols, vocab, taken)
		if len(child.topEntities) == 0 && !child.rest {
			df := map[int]int{}
			for _, i := range child.members {
				for _, c := range obsCols[i] {
					df[c]++
				}
			}
			var common []int
			for c, d := range df {
				if d >= 2 && !taken[vocab[c]] {
					common = append(common, c)
				}
			}
			slices.SortFunc(common, func(x, y int) int {
				if c := cmp.Compare(df[y], df[x]); c != 0 {
					return c
				}
				return strings.Compare(vocab[x], vocab[y])
			})
			for _, c := range common[:min(5, len(common))] {
				child.topEntities = append(child.topEntities, vocab[c])
			}
		}
		var slug string
		switch {
		case child.rest:
			slug = MiscName
		case child.seed != "":
			slug = Slug(child.seed)
		default:
			slug = LoneName
		}
		if !child.rest && (reserved[slug] || slug == MiscName || strings.HasPrefix(slug, MiscName+"-")) {
			slug += "-topic"
		}
		base := slug
		for i := 2; used[slug]; i++ {
			slug = base + "-" + itoa(i)
		}
		used[slug] = true
		child.slug = slug
		child.path = joinPath(nd.path, slug)
		next := make(map[string]bool, len(taken)+2)
		for t := range taken {
			next[t] = true
		}
		for _, e := range child.topEntities[:min(2, len(child.topEntities))] {
			next[e] = true
		}
		b.nameChildren(child, obsCols, vocab, next)
	}
}

func leaves(nd *node) []*node {
	if len(nd.children) == 0 {
		return []*node{nd}
	}
	var out []*node
	for _, c := range nd.children {
		out = append(out, leaves(c)...)
	}
	return out
}

func shown(o *Observation) *time.Time {
	switch {
	case o.OccurredStart != nil:
		return o.OccurredStart
	case o.OccurredEnd != nil:
		return o.OccurredEnd
	}
	return o.MentionedAt
}

func strftime(t time.Time, format string) string {
	s, err := pyfmt.Strftime(t, format)
	if err != nil {
		panic(err)
	}
	return s
}

func calendarBuckets(ids []int, obs []Observation) map[string][]int {
	var months []string
	byMonth := map[string][]int{}
	for _, i := range ids {
		key := "undated"
		if d := shown(&obs[i]); d != nil {
			key = strftime(*d, "%Y-%m")
		}
		if _, ok := byMonth[key]; !ok {
			months = append(months, key)
		}
		byMonth[key] = append(byMonth[key], i)
	}
	buckets := map[string][]int{}
	for _, month := range months {
		group := byMonth[month]
		if len(group) <= LeafMax || month == "undated" {
			buckets[month] = group
			continue
		}
		for _, i := range group {
			key := "undated"
			if d := shown(&obs[i]); d != nil {
				key = strftime(*d, "%G-w%V")
			}
			buckets[key] = append(buckets[key], i)
		}
	}
	return buckets
}

func (b *builder) splitMisc(nd *node, obs []Observation, obsCols [][]int, vocab []string) {
	var children []*node
	var parent *entityCounts
	for _, child := range nd.children {
		if child.rest && len(child.children) == 0 && len(child.members) > LeafMax {
			if parent == nil {
				parent = countsOf(nd.members, obsCols)
			}
			buckets := calendarBuckets(child.members, obs)
			keys := make([]string, 0, len(buckets))
			for k := range buckets {
				keys = append(keys, k)
			}
			sort.Strings(keys)
			for _, key := range keys {
				ids := buckets[key]
				slug := MiscName + "-" + key
				children = append(children, &node{members: ids, topEntities: b.distinctive(ids, parent, obsCols, vocab, nil),
					slug: slug, path: joinPath(nd.path, slug), rest: true})
			}
		} else {
			b.splitMisc(child, obs, obsCols, vocab)
			children = append(children, child)
		}
	}
	nd.children = children
}

func inZone(o Observation, tz *time.Location) Observation {
	conv := func(d *time.Time) *time.Time {
		if d == nil || d.Year() == 1 || d.Year() == 9999 {
			return nil
		}
		t := d.In(tz)
		return &t
	}
	o.OccurredStart, o.OccurredEnd = conv(o.OccurredStart), conv(o.OccurredEnd)
	o.MentionedAt, o.UpdatedAt = conv(o.MentionedAt), conv(o.UpdatedAt)
	return o
}

// Build lays observations out as a tree titled bankTitle, with dates shown and calendar files
// named in tz.
func Build(observations []Observation, bankTitle string, tz *time.Location) *Folder {
	f, _ := BuildContext(context.Background(), observations, bankTitle, tz)
	return f
}

// BuildContext is Build that stops with ctx's error once ctx is done.
func BuildContext(ctx context.Context, observations []Observation, bankTitle string, tz *time.Location) (*Folder, error) {
	b := &builder{ctx: ctx, logs: map[float64]float64{}}
	obs := make([]Observation, len(observations))
	for i, o := range observations {
		obs[i] = inZone(o, tz)
	}
	slices.SortStableFunc(obs, func(x, y Observation) int { return strings.Compare(x.ID, y.ID) })
	feats, obsCols := b.buildFeatures(obs)
	var withFeatures, without []int
	all := make([]int, len(obs))
	for i, cs := range obsCols {
		all[i] = i
		if len(cs) > 0 {
			withFeatures = append(withFeatures, i)
		} else {
			without = append(without, i)
		}
	}
	root := &node{members: all}
	if len(withFeatures) > 0 {
		clustered, err := b.split(feats.subset(withFeatures), withFeatures, 0, nil, false)
		if err != nil {
			return nil, err
		}
		root.children = clustered.children
		if len(root.children) == 0 {
			root.children = []*node{clustered}
		}
	}
	b.nameChildren(root, obsCols, feats.vocab, nil)
	if len(without) > 0 {
		var rest *node
		for _, c := range root.children {
			if c.rest && len(c.children) == 0 {
				rest = c
				break
			}
		}
		if rest != nil {
			rest.members = append(slices.Clone(rest.members), without...)
		} else {
			root.children = append(root.children, &node{members: without, slug: MiscName, path: MiscName, rest: true})
		}
	}
	b.splitMisc(root, obs, obsCols, feats.vocab)
	var ls []*node
	for _, l := range leaves(root) {
		if l.clustered && l != root {
			ls = append(ls, l)
		}
	}
	related, err := b.related(feats, ls)
	if err != nil {
		return nil, err
	}
	return render(root, obs, related, bankTitle, tz.String()), nil
}

// related is each topic's most similar topics in other folders, by the cosine of their centroids;
// a topic is compared only with the topics sharing one of its entities, ties to the earlier leaf.
func (b *builder) related(feats *features, ls []*node) (map[string][]*node, error) {
	related := map[string][]*node{}
	if len(ls) < 2 {
		return related, nil
	}
	leafOf := make([]int, feats.n)
	for i := range leafOf {
		leafOf[i] = -1
	}
	for i, l := range ls {
		for _, m := range l.members {
			leafOf[m] = i
		}
	}
	type entry struct {
		leaf int
		w    float64
	}
	type colWeight struct {
		col int
		w   float64
	}
	cols := make([][]int, len(ls))
	weights := make([]map[int]float64, len(ls))
	for i := range weights {
		weights[i] = map[int]float64{}
	}
	for i, r := range feats.rows {
		l := leafOf[r]
		if l < 0 {
			continue
		}
		c := feats.cols[i]
		if _, ok := weights[l][c]; !ok {
			cols[l] = append(cols[l], c)
		}
		weights[l][c] += feats.vals[i]
	}
	byCol := map[int][]entry{}
	own := make([][]colWeight, len(ls))
	for l := range ls {
		slices.Sort(cols[l])
		sq := 0.0
		for _, c := range cols[l] {
			w := weights[l][c]
			sq += float64(w * w)
		}
		nm := sqrt(sq)
		if nm == 0 {
			nm = 1
		}
		for _, c := range cols[l] {
			e := entry{l, weights[l][c] / nm}
			own[l] = append(own[l], colWeight{c, e.w})
			byCol[c] = append(byCol[c], e)
		}
	}
	folders := make([]string, len(ls))
	for i, l := range ls {
		folders[i] = dirname(l.path)
	}
	sims := make([]float64, len(ls))
	seen := make([]bool, len(ls))
	for i, leaf := range ls {
		if err := b.ctx.Err(); err != nil {
			return nil, err
		}
		var touched []int
		for _, ce := range own[i] {
			for _, e := range byCol[ce.col] {
				if !seen[e.leaf] {
					seen[e.leaf] = true
					touched = append(touched, e.leaf)
				}
				sims[e.leaf] += float64(e.w * ce.w)
			}
		}
		var candidates []int
		for _, j := range touched {
			if sims[j] > 0 && folders[j] != folders[i] {
				candidates = append(candidates, j)
			}
		}
		slices.SortFunc(candidates, func(x, y int) int {
			if c := cmp.Compare(sims[y], sims[x]); c != 0 {
				return c
			}
			return cmp.Compare(x, y)
		})
		var order []*node
		for _, j := range candidates[:min(relatedTop, len(candidates))] {
			order = append(order, ls[j])
		}
		related[leaf.path] = order
		for _, j := range touched {
			sims[j], seen[j] = 0, false
		}
	}
	return related, nil
}
