package observationtree

import (
	"cmp"
	"fmt"
	"math"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/nkopylov/hindsight-go-port/internal/pyfmt"
	"github.com/nkopylov/hindsight-go-port/internal/pyjson"
	"github.com/nkopylov/hindsight-go-port/internal/version"
)

func sqrt(x float64) float64 { return math.Sqrt(x) }

func itoa(i int) string { return strconv.Itoa(i) }

func joinPath(dir, name string) string {
	if dir == "" {
		return name
	}
	return dir + "/" + name
}

func dirname(p string) string {
	if i := strings.LastIndexByte(p, '/'); i >= 0 {
		return p[:i]
	}
	return ""
}

func basename(p string) string { return p[strings.LastIndexByte(p, '/')+1:] }

// relpath is posixpath.relpath for two relative paths without "..".
func relpath(target, start string) string {
	parts := func(p string) []string {
		var out []string
		for _, s := range strings.Split(p, "/") {
			if s != "" && s != "." {
				out = append(out, s)
			}
		}
		return out
	}
	st, tg := parts(start), parts(target)
	i := 0
	for i < len(st) && i < len(tg) && st[i] == tg[i] {
		i++
	}
	var rel []string
	for range len(st) - i {
		rel = append(rel, "..")
	}
	rel = append(rel, tg[i:]...)
	if len(rel) == 0 {
		return "."
	}
	return strings.Join(rel, "/")
}

func dumps(v any) string {
	s, err := pyjson.Dumps(v, pyjson.Options{})
	if err != nil {
		panic(err)
	}
	return s
}

func stamp(d *time.Time) string {
	if d == nil {
		return ""
	}
	return strftime(*d, "%Y-%m-%d %H:%M")
}

func when(o *Observation) string {
	start, end := stamp(o.OccurredStart), stamp(o.OccurredEnd)
	if start != "" && end != "" && start != end {
		return start + ".." + end
	}
	for _, s := range []string{start, end} {
		if s != "" {
			return s
		}
	}
	return stamp(o.MentionedAt)
}

func line(o *Observation) string {
	var meta []string
	if w := when(o); w != "" {
		meta = append(meta, w)
	}
	plural := "s"
	if o.ProofCount == 1 {
		plural = ""
	}
	meta = append(meta, fmt.Sprintf("%d source%s", o.ProofCount, plural))
	return fmt.Sprintf("- %s (%s)", strings.Join(pyfmt.Split(o.Text), " "), strings.Join(meta, " · "))
}

func filePath(nd *node) string {
	if nd.path != "" && len(nd.children) == 0 {
		return nd.path + ".md"
	}
	return joinPath(nd.path, Index)
}

func title(nd *node) string {
	if t := strings.Join(nd.topEntities[:min(2, len(nd.topEntities))], " · "); t != "" {
		return t
	}
	return nd.slug
}

func ranked(nd *node, obs []Observation) []Observation {
	ids := slices.Clone(nd.members)
	slices.SortStableFunc(ids, func(a, b int) int {
		if c := cmp.Compare(obs[b].ProofCount, obs[a].ProofCount); c != 0 {
			return c
		}
		return strings.Compare(obs[a].Text, obs[b].Text)
	})
	out := make([]Observation, len(ids))
	for k, i := range ids {
		out[k] = obs[i]
	}
	return out
}

func link(source, target *node) string {
	start := dirname(filePath(source))
	if start == "" {
		start = "."
	}
	rel := relpath(filePath(target), start)
	if strings.HasPrefix(rel, "../") {
		return rel
	}
	return "./" + rel
}

func latest(nd *node, obs []Observation) *time.Time {
	var best *time.Time
	for _, i := range nd.members {
		d := obs[i].UpdatedAt
		if d == nil {
			d = obs[i].MentionedAt
		}
		if d != nil && (best == nil || d.After(*best)) {
			best = d
		}
	}
	return best
}

func frontmatter(nd *node, obs []Observation, t string) []string {
	about := nd.topEntities
	if about == nil {
		about = []string{}
	}
	description := fmt.Sprintf("%d observations", len(nd.members)) + "."
	if len(about) > 0 {
		description = fmt.Sprintf("%d observations about %s.", len(nd.members), strings.Join(about[:min(3, len(about))], ", "))
	}
	lines := []string{"---", "type: " + okfType, "title: " + dumps(t), "description: " + dumps(description), "tags: " + dumps(about)}
	if l := latest(nd, obs); l != nil {
		at := pyfmt.Isoformat(l.UTC())
		lines = append(lines, "timestamp: "+at, "generated:", "  by: hindsight/"+version.API, "  at: "+at)
	}
	return append(lines, "---", "")
}

func renderTopic(nd *node, obs []Observation, related []*node, zone string) File {
	t := title(nd)
	rk := ranked(nd, obs)
	lines := append(frontmatter(nd, obs, t), "# "+t, "", fmt.Sprintf("%d observations. Times are %s.", len(rk), zone))
	if len(nd.topEntities) > 0 {
		lines = append(lines, "", "**About:** "+strings.Join(nd.topEntities, ", "))
	}
	if len(related) > 0 {
		links := make([]string, len(related))
		for i, r := range related {
			links[i] = fmt.Sprintf("[%s](%s)", r.path, link(nd, r))
		}
		lines = append(lines, "", "**Related:** "+strings.Join(links, ", "))
	}
	lines = append(lines, "", "## Observations", "")
	for i := range rk {
		lines = append(lines, line(&rk[i]))
	}
	paths := make([]string, len(related))
	for i, r := range related {
		paths[i] = filePath(r)
	}
	return File{Path: filePath(nd), Name: basename(filePath(nd)), Kind: "topic", Title: t, ObservationCount: len(rk),
		About: orEmpty(nd.topEntities), Related: paths, Observations: rk, Content: strings.Join(lines, "\n") + "\n"}
}

func orEmpty(xs []string) []string {
	if xs == nil {
		return []string{}
	}
	return xs
}

func render(nd *node, obs []Observation, related map[string][]*node, t, zone string) *Folder {
	rk := ranked(nd, obs)
	folder := &Folder{Path: nd.path, Name: nd.slug, Title: t, ObservationCount: len(rk)}
	children := slices.Clone(nd.children)
	slices.SortStableFunc(children, func(a, b *node) int { return cmp.Compare(len(b.members), len(a.members)) })
	var lines []string
	if nd.path == "" {
		lines = []string{"---", `okf_version: "` + OKFVersion + `"`, "---", ""}
	}
	lines = append(lines, "# "+t, "", fmt.Sprintf("%d observations in %d topics.", len(rk), len(children)))
	if len(nd.topEntities) > 0 {
		lines = append(lines, "", "**About:** "+strings.Join(nd.topEntities, ", "))
	}
	lines = append(lines, "", "## Topics", "")
	for _, c := range children {
		about := ""
		if len(c.topEntities) > 0 {
			about = "; about " + strings.Join(c.topEntities[:min(3, len(c.topEntities))], ", ")
		}
		lines = append(lines, fmt.Sprintf("* [%s](%s) - %d observations%s", title(c), link(nd, c), len(c.members), about))
	}
	best := rk[:min(summaryTop, len(rk))]
	lines = append(lines, "", "## Best supported", "")
	for i := range best {
		lines = append(lines, line(&best[i]))
	}
	folder.Files = append(folder.Files, File{Path: filePath(nd), Name: Index, Kind: "index", Title: t, ObservationCount: len(rk),
		About: orEmpty(nd.topEntities), Related: []string{}, Observations: best, Content: strings.Join(lines, "\n") + "\n"})
	for _, c := range children {
		if len(c.children) > 0 {
			folder.Folders = append(folder.Folders, render(c, obs, related, title(c), zone))
		} else {
			folder.Files = append(folder.Files, renderTopic(c, obs, related[c.path], zone))
		}
	}
	return folder
}
