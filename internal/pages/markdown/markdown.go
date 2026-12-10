// Package markdown renders pages as read-only markdown documents over mental models: a YAML
// frontmatter block and the markdown body, plus the export bundle's index and per-page log.
package markdown

import (
	"cmp"
	"slices"
	"strings"
	"time"

	"github.com/nkopylov/hindsight-go-port/internal/pyfmt"
)

const (
	// DefaultPageType is the type of a page without a "type:<x>" tag.
	DefaultPageType = "page"
	// EmptyPageNotice stands in for a missing body on the surfaces that are read; it is never stored.
	EmptyPageNotice = "No content yet."
	TypeTagPrefix   = "type:"
	IndexFilename   = "index.md"
)

// PageType is a page's type and the tags left after the type tags are split off.
type PageType struct {
	Type        string
	DisplayTags []string
}

// MentalModel is the part of a mental model (or page node) dict the renderers read. Nil pointers
// and a nil Tags are absent or None.
type MentalModel struct {
	ID              *string
	Name            *string
	SourceQuery     *string
	Tags            []string
	Content         *string
	LastRefreshedAt *string
	CreatedAt       *string
}

// Field is one frontmatter key. Value is nil (skipped), a string, a []string (skipped when
// empty), or a scalar rendered through pyfmt.Repr (time.Time with a space separator): bool, int,
// int64, float64, time.Time.
type Field struct {
	Key   string
	Value any
}

// Node is one entry of the flat page tree. SortOrder nil sorts as 0.
type Node struct {
	ID          string
	Kind        string
	Name        string
	ParentID    *string
	SortOrder   *int64
	SourceQuery *string
	Description *string
}

// HistoryEntry is one refresh history row, newest first, holding the content before the refresh.
type HistoryEntry struct {
	PreviousContent *string
	ChangedAt       *string
}

func scalar(v any) string {
	var text string
	switch x := v.(type) {
	case string:
		text = x
	case time.Time:
		text = pyfmt.IsoformatSpec(x, ' ', pyfmt.TimespecAuto)
	default:
		r, err := pyfmt.Repr(v)
		if err != nil {
			panic("markdown: frontmatter value " + err.Error())
		}
		text = r
	}
	text = strings.ReplaceAll(text, `\`, `\\`)
	text = strings.ReplaceAll(text, `"`, `\"`)
	text = strings.ReplaceAll(text, "\n", `\n`)
	text = strings.ReplaceAll(text, "\r", "")
	return `"` + text + `"`
}

// Type splits the page type out of a tag list: the first non-empty "type:<x>" wins and every
// "type:" tag is dropped from the display tags.
func Type(tags []string) PageType {
	resolved := DefaultPageType
	display := []string{}
	for _, tag := range tags {
		if suffix, ok := strings.CutPrefix(tag, TypeTagPrefix); ok {
			if suffix = pyfmt.Strip(suffix); suffix != "" && resolved == DefaultPageType {
				resolved = suffix
			}
			continue
		}
		display = append(display, tag)
	}
	return PageType{Type: resolved, DisplayTags: display}
}

func or(a, b *string) *string {
	if a != nil && *a != "" {
		return a
	}
	return b
}

func value(s *string) any {
	if s == nil {
		return nil
	}
	return *s
}

// Frontmatter is the ordered frontmatter of a mental model.
func Frontmatter(mm MentalModel) []Field {
	pt := Type(mm.Tags)
	return []Field{
		{"id", value(mm.ID)},
		{"type", pt.Type},
		{"title", value(mm.Name)},
		{"description", value(mm.SourceQuery)},
		{"tags", pt.DisplayTags},
		{"timestamp", value(or(mm.LastRefreshedAt, mm.CreatedAt))},
	}
}

// RenderFrontmatter renders the fields as a "---" fenced YAML block, skipping None and empty lists.
func RenderFrontmatter(fm []Field) string {
	lines := []string{"---"}
	for _, f := range fm {
		switch v := f.Value.(type) {
		case nil:
		case []string:
			if len(v) == 0 {
				continue
			}
			lines = append(lines, f.Key+":")
			for _, item := range v {
				lines = append(lines, "  - "+scalar(item))
			}
		default:
			lines = append(lines, f.Key+": "+scalar(v))
		}
	}
	lines = append(lines, "---")
	return strings.Join(lines, "\n")
}

// RenderDocument is the frontmatter block and the stripped body. noticeWhenEmpty puts
// EmptyPageNotice in place of a missing body; the export bundle leaves it off.
func RenderDocument(mm MentalModel, noticeWhenEmpty bool) string {
	body := ""
	if mm.Content != nil {
		body = pyfmt.Strip(*mm.Content)
	}
	if body == "" && noticeWhenEmpty {
		body = EmptyPageNotice
	}
	fm := RenderFrontmatter(Frontmatter(mm))
	if body == "" {
		return fm + "\n"
	}
	return fm + "\n\n" + body + "\n"
}

// PageFilename is the bundle filename of a page.
func PageFilename(pageID string) string { return pageID + ".md" }

// LogFilename is the bundle filename of a page's history log.
func LogFilename(pageID string) string { return pageID + ".log.md" }

// RenderIndex renders index.md: folders nest their children, pages link to their file. Nodes
// whose parent chain does not reach the root are left out.
func RenderIndex(nodes []Node) string {
	lines := []string{RenderFrontmatter([]Field{{"type", "index"}, {"title", "Pages"}}), "", "# Pages", ""}
	const root = "\x00root"
	children := map[string][]Node{}
	for _, n := range nodes {
		key := root
		if n.ParentID != nil {
			key = "\x01" + *n.ParentID
		}
		children[key] = append(children[key], n)
	}
	var walk func(key string, depth int)
	walk = func(key string, depth int) {
		ordered := slices.Clone(children[key])
		slices.SortStableFunc(ordered, func(a, b Node) int {
			if c := cmp.Compare(sortOrder(a), sortOrder(b)); c != 0 {
				return c
			}
			return strings.Compare(a.Name, b.Name)
		})
		indent := strings.Repeat("  ", depth)
		for _, n := range ordered {
			if n.Kind == "folder" {
				lines = append(lines, indent+"- **"+n.Name+"/**")
				walk("\x01"+n.ID, depth+1)
				continue
			}
			link := indent + "- [" + n.Name + "](./" + PageFilename(n.ID) + ")"
			if d := or(n.SourceQuery, n.Description); d != nil && *d != "" {
				link += " — " + *d
			}
			lines = append(lines, link)
		}
	}
	walk(root, 0)
	if len(lines) == 4 {
		lines = append(lines, "_No pages yet._")
	}
	return strings.Join(lines, "\n") + "\n"
}

func sortOrder(n Node) int64 {
	if n.SortOrder == nil {
		return 0
	}
	return *n.SortOrder
}

// RenderLog renders a page's history log from its refresh history, newest first.
func RenderLog(mm MentalModel, history []HistoryEntry) string {
	name := "None"
	if n := or(mm.Name, mm.ID); n != nil {
		name = *n
	}
	title := name + " — history"
	lines := []string{RenderFrontmatter([]Field{{"type", "log"}, {"title", title}}), "", "# " + title, ""}
	if len(history) == 0 {
		lines = append(lines, "_No refresh history._")
		return strings.Join(lines, "\n") + "\n"
	}
	for _, e := range history {
		changedAt := "unknown"
		if e.ChangedAt != nil && *e.ChangedAt != "" {
			changedAt = *e.ChangedAt
		}
		previous := ""
		if e.PreviousContent != nil {
			previous = pyfmt.Strip(*e.PreviousContent)
		}
		if previous == "" {
			previous = "_(empty)_"
		}
		lines = append(lines, "## "+changedAt, "", previous, "")
	}
	return pyfmt.RStrip(strings.Join(lines, "\n")) + "\n"
}
