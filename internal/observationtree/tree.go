// Package observationtree lays a bank's observations out as a bounded tree of topic folders and
// markdown files, an Open Knowledge Format v0.2 bundle. No LLM; the same observations always give
// the same tree.
package observationtree

import (
	"cmp"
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
	members     []int
	centroid    []float64
	children    []*node
	topEntities []string
	slug        string
	path        string
	seed        string
	rest        bool
}

type builder struct {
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
	df := make([]int, len(f.vocab))
	for i, c := range f.cols {
		mass[c] += f.vals[i]
		if f.vals[i] > 0 {
			df[c]++
		}
	}
	var candidates []int
	for c := range f.vocab {
		if df[c] >= minRows && !exclude[c] {
			candidates = append(candidates, c)
		}
	}
	slices.SortFunc(candidates, func(x, y int) int {
		if c := cmp.Compare(-roundNP9(mass[x]), -roundNP9(mass[y])); c != 0 {
			return c
		}
		return strings.Compare(f.vocab[x], f.vocab[y])
	})
	rowsOf := map[int]map[int]bool{}
	var chosen []int
	for _, c := range candidates {
		rows := map[int]bool{}
		for i, col := range f.cols {
			if col == c && f.vals[i] > 0 {
				rows[f.rows[i]] = true
			}
		}
		overlaps := false
		for _, o := range chosen {
			inter := 0
			for r := range rows {
				if rowsOf[o][r] {
					inter++
				}
			}
			if float64(inter)/float64(len(rows)+len(rowsOf[o])-inter) > seedOverlap {
				overlaps = true
				break
			}
		}
		if overlaps {
			continue
		}
		rowsOf[c] = rows
		chosen = append(chosen, c)
		if len(chosen) == k {
			break
		}
	}
	return chosen
}

func assign(f *features, seeds []int) []int {
	k := len(seeds)
	cent := make([][]float64, k)
	for c, s := range seeds {
		cent[c] = make([]float64, len(f.vocab))
		cent[c][s] = 1
	}
	sims := f.sims(cent)
	labels := make([]int, f.n)
	var loose []int
	for i, row := range sims {
		if j, m := argmax(row); m > 0 {
			labels[i] = j
		} else {
			labels[i] = k
			loose = append(loose, i)
		}
	}
	if len(loose) == 0 || len(loose) >= f.n {
		return labels
	}
	counts := make([][]int, k)
	for g := range counts {
		counts[g] = make([]int, len(f.vocab))
	}
	for i, r := range f.rows {
		if labels[r] < k {
			counts[labels[r]][f.cols[i]]++
		}
	}
	total := f.rowSums()
	shared := make([][]float64, f.n)
	for r := range shared {
		shared[r] = make([]float64, k)
	}
	for g := range k {
		for i, v := range f.vals {
			carried := 0.0
			if counts[g][f.cols[i]] >= 2 {
				carried = 1
			}
			shared[f.rows[i]][g] += float64(v * carried)
		}
	}
	part := make([]float64, k)
	for _, r := range loose {
		t := total[r]
		if t == 0 {
			t = 1
		}
		for g := range k {
			part[g] = shared[r][g] / t
		}
		if j, m := argmax(part); m >= shareToJoin {
			labels[r] = j
		}
	}
	return labels
}

func (b *builder) split(f *features, members []int, depth int, ancestors map[int]bool, leftovers bool) *node {
	sub := f.subset(members)
	nd := &node{members: members, centroid: sub.centroids(make([]int, sub.n), 1)[0]}
	minRows := LeafMin
	if leftovers {
		minRows = SmallTopicMin
	}
	if (len(members) <= LeafMax && !leftovers) || depth >= maxDepth {
		return nd
	}
	local, k, need := sub, len(sub.vocab), 1
	if !leftovers {
		local, k, need = b.reweighted(sub), branch, 2
	}
	seeds := b.seedEntities(local, k, ancestors, minRows)
	if len(seeds) < need {
		return nd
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
		return nd
	}
	nd.children = nil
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
		child := b.split(f, sel, depth+1, anc, c == rest)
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
	return nd
}

func (b *builder) distinctive(members, parent []int, obsCols [][]int, vocab []string, taken map[string]bool) []string {
	parentDF := map[int]int{}
	for _, i := range parent {
		for _, c := range obsCols[i] {
			parentDF[c]++
		}
	}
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
	n, parentN := float64(len(members)), float64(len(parent))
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
	for _, child := range nd.children {
		child.topEntities = b.distinctive(child.members, nd.members, obsCols, vocab, taken)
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
	for _, child := range nd.children {
		if child.rest && len(child.children) == 0 && len(child.members) > LeafMax {
			buckets := calendarBuckets(child.members, obs)
			keys := make([]string, 0, len(buckets))
			for k := range buckets {
				keys = append(keys, k)
			}
			sort.Strings(keys)
			for _, key := range keys {
				ids := buckets[key]
				slug := MiscName + "-" + key
				children = append(children, &node{members: ids, topEntities: b.distinctive(ids, nd.members, obsCols, vocab, nil),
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
	b := &builder{logs: map[float64]float64{}}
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
		clustered := b.split(feats, withFeatures, 0, nil, false)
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
		if l.centroid != nil && l != root {
			ls = append(ls, l)
		}
	}
	related := map[string][]*node{}
	if len(ls) > 1 {
		sims := make([][]float64, len(ls))
		for i, a := range ls {
			sims[i] = make([]float64, len(ls))
			for j, c := range ls {
				if i == j {
					sims[i][j] = -1
					continue
				}
				s := 0.0
				for k, x := range a.centroid {
					s += float64(x * c.centroid[k])
				}
				sims[i][j] = s
			}
		}
		neg := make([]float64, len(ls))
		for i, leaf := range ls {
			for j, s := range sims[i] {
				neg[j] = -s
			}
			parent := dirname(leaf.path)
			var order []*node
			for _, j := range argsortNP(neg) {
				if len(order) < relatedTop && sims[i][j] > 0 && dirname(ls[j].path) != parent {
					order = append(order, ls[j])
				}
			}
			related[leaf.path] = order
		}
	}
	return render(root, obs, related, bankTitle, tz.String())
}
