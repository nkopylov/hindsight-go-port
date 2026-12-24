package markitdown

import (
	"errors"
	"html"
	"slices"
	"strings"
)

const (
	atomSpace    = "http://www.w3.org/2005/Atom"
	xhtmlSpace   = "http://www.w3.org/1999/xhtml"
	contentSpace = "http://purl.org/rss/1.0/modules/content/"
	xmlSpace     = "http://www.w3.org/XML/1998/namespace"
)

var breaksText = strings.Fields("address article aside blockquote br dd div dl dt figcaption figure footer " +
	"h1 h2 h3 h4 h5 h6 header hr li main nav ol p pre section table td th tr ul")

func isFeed(j *job, f file) bool {
	if byType([]string{".rss", ".atom"}, []string{"application/rss", "application/atom"})(f) {
		return true
	}
	if !byType([]string{".xml"}, []string{"text/xml", "application/xml"})(f) {
		return false
	}
	root, err := parseXML(j, f.data, false)
	return err == nil && feedType(root) != ""
}

func feedType(root *xmlNode) string {
	switch {
	case root.tag() == "rss":
		return "rss"
	case root.name == "feed" && (root.ns == "" || root.ns == atomSpace) && field(root, "entry") != nil:
		return "atom"
	}
	return ""
}

func fields(n *xmlNode, name string) []*xmlNode {
	ns := n.ns
	if name == "content:encoded" {
		ns, name = contentSpace, "encoded"
	}
	var out []*xmlNode
	for _, c := range n.kids {
		if c.name == name && c.ns == ns {
			out = append(out, c)
		}
	}
	return out
}

func field(n *xmlNode, name string) *xmlNode {
	if l := fields(n, name); len(l) > 0 {
		return l[0]
	}
	return nil
}

func convertFeed(j *job, f file) (string, error) {
	root, err := parseXML(j, f.data, false)
	if err != nil {
		return "", err
	}
	switch feedType(root) {
	case "rss":
		return j.rss(root)
	case "atom":
		return j.atom(root), nil
	}
	return "", errors.New("Unknown feed type") //nolint:staticcheck // the reference's text
}

func (j *job) rss(root *xmlNode) (string, error) {
	channel := field(root, "channel")
	if channel == nil {
		return "", errors.New("No channel found in RSS feed") //nolint:staticcheck // the reference's text
	}
	var b strings.Builder
	line := func(before, s string) {
		if s != "" {
			b.WriteString(before + s + "\n")
		}
	}
	plain := func(n *xmlNode, name string) string { return flatten(feedText(field(n, name), "text")) }
	line("# ", plain(channel, "title"))
	line("", feedText(field(channel, "description"), "text"))
	for _, item := range fields(channel, "item") {
		line("\n## ", plain(item, "title"))
		line("Published on: ", plain(item, "pubDate"))
		var parts []string
		for _, name := range []string{"description", "content:encoded"} {
			n := field(item, name)
			if s := feedText(n, "html"); s != "" {
				parts = append(parts, j.feedHTML(s, baseURL(n)))
			}
		}
		addBody(&b, parts)
	}
	return b.String(), nil
}

func (j *job) atom(root *xmlNode) string {
	var b strings.Builder
	line := func(before, s string) {
		if s != "" {
			b.WriteString(before + s + "\n")
		}
	}
	heading := func(n *xmlNode, name string) string {
		s, markup := atomContent(field(n, name), false)
		if s != "" && markup {
			s = j.flatHTML(s)
		}
		return flatten(s)
	}
	line("# ", heading(root, "title"))
	line("", heading(root, "subtitle"))
	for _, e := range fields(root, "entry") {
		line("\n## ", heading(e, "title"))
		line("Updated on: ", flatten(feedText(field(e, "updated"), "text")))
		var parts []string
		for _, name := range []string{"summary", "content"} {
			n := field(e, name)
			s, markup := atomContent(n, name == "content")
			if s != "" && markup {
				s = j.feedHTML(s, baseURL(n))
			}
			parts = append(parts, s)
		}
		addBody(&b, parts)
	}
	return b.String()
}

func addBody(b *strings.Builder, parts []string) {
	parts = slices.DeleteFunc(parts, func(s string) bool { return s == "" })
	body := strings.Join(parts, "\n\n")
	if body != "" && b.Len() > 0 && !strings.HasSuffix(b.String(), "\n") {
		b.WriteString("\n\n")
	}
	b.WriteString(body)
}

func flatten(s string) string {
	var parts []string
	for _, l := range splitLines(s) {
		if l = strip(l); l != "" {
			parts = append(parts, l)
		}
	}
	return strings.Join(parts, " ")
}

// atomContent is the value of an Atom field and whether it is markup.
func atomContent(n *xmlNode, media bool) (string, bool) {
	if n == nil {
		return "", true
	}
	var typ string
	for _, a := range n.attrs {
		if a.prefix == "" && a.name == "type" {
			typ = strings.ToLower(strip(a.value))
		}
	}
	kind := "text"
	switch main := strip(strings.SplitN(typ, ";", 2)[0]); {
	case typ == "" || typ == "text":
	case typ == "html" || typ == "xhtml":
		kind = typ
	case !media:
	case main == "text/html":
		kind = "html"
	case strings.HasSuffix(main, "+xml") || strings.HasSuffix(main, "/xml"):
		kind = "xhtml"
	case strings.HasPrefix(main, "text/"):
	default:
		return "", true
	}
	s := feedText(n, kind)
	if kind != "text" {
		return s, true
	}
	if lines := splitLines(s); len(lines) > 1 {
		s = lines[0] + "\n" + dedent(lines[1:])
	}
	return strip(s), false
}

// dedent is textwrap.dedent of the lines.
func dedent(lines []string) string {
	margin, set := "", false
	for i, l := range lines {
		if strings.Trim(l, " \t") == "" {
			lines[i] = ""
			continue
		}
		indent := l[:len(l)-len(strings.TrimLeft(l, " \t"))]
		if !set {
			margin, set = indent, true
			continue
		}
		k := 0
		for k < len(margin) && k < len(indent) && margin[k] == indent[k] {
			k++
		}
		margin = margin[:k]
	}
	for i, l := range lines {
		lines[i] = strings.TrimPrefix(l, margin)
	}
	return strings.Join(lines, "\n")
}

var (
	escapeText = strings.NewReplacer("&", "&amp;", "<", "&lt;", ">", "&gt;")
	escapeAttr = strings.NewReplacer("&", "&amp;", "<", "&lt;", ">", "&gt;", `"`, "&quot;", "'", "&#x27;")
)

// feedText is the value of a field: as text, as HTML whose own markup is escaped text, or as the
// XHTML elements below it.
func feedText(top *xmlNode, kind string) string {
	if top == nil {
		return ""
	}
	var b strings.Builder
	var walk func(n *xmlNode)
	walk = func(n *xmlNode) {
		for _, c := range n.kids {
			if c.name == "" {
				if kind == "text" || kind == "html" && n == top {
					b.WriteString(c.text)
				} else {
					b.WriteString(escapeText.Replace(c.text))
				}
				continue
			}
			if kind == "text" {
				if slices.Contains(breaksText, strings.ToLower(c.name)) {
					b.WriteString("\n")
					walk(c)
					b.WriteString("\n")
				} else {
					walk(c)
				}
				continue
			}
			name := c.tag()
			if c.ns == xhtmlSpace {
				name = c.name
			}
			b.WriteString("<" + name)
			for _, a := range c.attrs {
				full := a.name
				if a.prefix != "" {
					full = a.prefix + ":" + a.name
				}
				b.WriteString(" " + full + `="` + escapeAttr.Replace(a.value) + `"`)
			}
			if len(c.kids) == 0 {
				b.WriteString("/>")
				continue
			}
			b.WriteString(">")
			walk(c)
			b.WriteString("</" + name + ">")
		}
	}
	walk(top)
	return b.String()
}

func baseURL(n *xmlNode) string {
	var bases []string
	for ; n != nil; n = n.parent {
		for _, a := range n.attrs {
			if a.ns == xmlSpace && a.name == "base" {
				bases = append(bases, a.value)
			}
		}
	}
	base := ""
	for _, b := range slices.Backward(bases) {
		base = urljoin(base, b)
	}
	return base
}

// feedHTML is the Markdown of an item's HTML, or the HTML itself when it cannot be parsed.
func (j *job) feedHTML(s, base string) string {
	root, err := parseHTML(j.ctx, s)
	if err != nil {
		return s
	}
	bases := map[*node]string{root: base}
	for n := root; n != nil; n = n.after(root, true) {
		if n.kind != element {
			continue
		}
		own := base
		if n.parent != nil {
			own = bases[n.parent]
		}
		if v, ok := n.attrs["xml:base"]; ok {
			own = urljoin(own, v)
		}
		bases[n] = own
		for _, a := range map[string][]string{"a": {"href"}, "img": {"src", "data-src"}}[n.name] {
			if v, ok := n.attrs[a]; ok && (v != "" || a == "href") {
				n.attrs[a] = urljoin(own, v)
			}
		}
	}
	return markdownOrText(root)
}

// flatHTML is the text of HTML with its blocks on lines of their own.
func (j *job) flatHTML(s string) string {
	root, err := parseHTML(j.ctx, s)
	if err != nil {
		return html.UnescapeString(s)
	}
	var b strings.Builder
	var walk func(n *node, depth int)
	walk = func(n *node, depth int) {
		for c := n.first; c != nil; c = c.next {
			switch {
			case c.kind == text:
				b.WriteString(c.text)
			case c.kind == element && depth < maxXMLDepth:
				if slices.Contains(breaksText, c.name) {
					b.WriteString("\n")
					walk(c, depth+1)
					b.WriteString("\n")
				} else {
					walk(c, depth+1)
				}
			}
		}
	}
	walk(root, 0)
	return b.String()
}
