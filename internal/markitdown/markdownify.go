package markitdown

import (
	"strconv"
	"strings"
)

// maxDepth is where the reference's recursion limit makes it fall back to plain text.
const maxDepth = 480

// tagSet is what a node's ancestors were, as far as a rule asks.
type tagSet uint8

const (
	inPre tagSet = 1 << iota
	noFormat
	inline
	inItem
)

// htmlText is what HtmlConverter makes of a document.
func htmlText(root *node) string {
	for _, n := range root.findAll("script", "style") {
		if n.parent != nil {
			n.extract()
		}
	}
	if body := root.find("body"); body != nil {
		root = body
	}
	return strip(markdownOrText(root))
}

// markdownOrText is the Markdown of a tree, or its plain text when it nests too deep.
func markdownOrText(root *node) string {
	depth, most := 0, 0
	for n := root; n != nil; {
		if n.first != nil {
			n = n.first
			depth++
			most = max(most, depth)
			continue
		}
		for n != root && n.next == nil {
			n = n.parent
			depth--
		}
		if n == root {
			break
		}
		n = n.next
	}
	if most <= maxDepth {
		return processTag(root, 0)
	}
	var out []string
	for _, s := range root.strings() {
		if s = strip(s); s != "" {
			out = append(out, s)
		}
	}
	return strings.Join(out, "\n")
}

func headingLevel(name string) (int, bool) {
	if len(name) < 2 || name[0] != 'h' || !isDigit(name[1]) {
		return 0, false
	}
	end := 1
	for end < len(name) && isDigit(name[end]) {
		end++
	}
	n, err := strconv.Atoi(name[1:end])
	if err != nil {
		n = 6
	}
	return max(1, min(6, n)), true
}

func trimsInside(n *node) bool {
	if !n.isTag() {
		return false
	}
	switch n.name {
	case "p", "blockquote", "article", "div", "section", "ol", "ul", "li", "dl", "dt", "dd",
		"table", "thead", "tbody", "tfoot", "tr", "td", "th":
		return true
	}
	_, h := headingLevel(n.name)
	return h
}

func trimsOutside(n *node) bool { return trimsInside(n) || n.isTag() && n.name == "pre" }

func ignored(n *node, inside bool) bool {
	switch n.kind {
	case element:
		return false
	case comment, doctype:
		return true
	}
	return strip(n.text) == "" &&
		(inside && (n.prev == nil || n.next == nil) || trimsOutside(n.prev) || trimsOutside(n.next))
}

func processTag(n *node, parents tagSet) string {
	inside := trimsInside(n)
	set := parents
	_, heading := headingLevel(n.name)
	switch {
	case heading, n.name == "td", n.name == "th":
		set |= inline
	case n.name == "pre":
		set |= inPre | noFormat
	case n.name == "code", n.name == "kbd", n.name == "samp":
		set |= noFormat
	case n.name == "li":
		set |= inItem
	}
	var b strings.Builder
	pending := 0
	for c := n.first; c != nil; c = c.next {
		if ignored(c, inside) {
			continue
		}
		var s string
		if c.kind == element {
			s = processTag(c, set)
		} else {
			s = processText(c, set)
		}
		if s == "" {
			continue
		}
		if set&inPre != 0 {
			b.WriteString(s)
			continue
		}
		content := strings.TrimLeft(s, "\n")
		lead := len(s) - len(content)
		if pending > 0 && lead > 0 {
			lead = min(2, max(pending, lead))
		} else {
			lead += pending
		}
		pending = 0
		b.WriteString(strings.Repeat("\n", lead))
		if content == "" {
			continue
		}
		body := strings.TrimRight(content, "\n")
		b.WriteString(body)
		pending = len(content) - len(body)
	}
	b.WriteString(strings.Repeat("\n", pending))
	return convertTag(n, b.String(), parents)
}

func processText(n *node, parents tagSet) string {
	s := n.text
	if parents&inPre == 0 {
		s = collapseSpace(s, "\n")
	}
	if parents&noFormat == 0 {
		s = strings.ReplaceAll(strings.ReplaceAll(s, "*", `\*`), "_", `\_`)
	}
	if trimsOutside(n.prev) || trimsInside(n.parent) && n.prev == nil {
		s = strings.TrimLeft(s, htmlSpace)
	}
	if trimsOutside(n.next) || trimsInside(n.parent) && n.next == nil {
		s = rstrip(s)
	}
	return s
}

// collapseSpace makes one character of every run of spaces: a run with a line break becomes nl.
func collapseSpace(s, nl string) string {
	var b strings.Builder
	for i := 0; i < len(s); {
		j := i
		breaks := false
		for j < len(s) && strings.IndexByte(htmlSpace, s[j]) >= 0 {
			breaks = breaks || s[j] == '\n' || s[j] == '\r'
			j++
		}
		switch {
		case j == i:
			for j < len(s) && strings.IndexByte(htmlSpace, s[j]) < 0 {
				j++
			}
			b.WriteString(s[i:j])
		case breaks:
			b.WriteString(nl)
		default:
			b.WriteByte(' ')
		}
		i = j
	}
	return b.String()
}

func chomp(s string) (prefix, suffix, text string) {
	if strings.HasPrefix(s, " ") {
		prefix = " "
	}
	if strings.HasSuffix(s, " ") {
		suffix = " "
	}
	return prefix, suffix, strip(s)
}

// mark wraps text in open and close, which keep outside the space at the text's ends.
func mark(s, open, closing string) string {
	prefix, suffix, s := chomp(s)
	if s == "" {
		return ""
	}
	return prefix + open + s + closing + suffix
}

func block(s string) string {
	if s == "" {
		return ""
	}
	return "\n\n" + s + "\n\n"
}

func indentLines(s, by, empty string) string {
	lines := strings.Split(s, "\n")
	for i, l := range lines {
		if l == "" {
			lines[i] = empty
		} else {
			lines[i] = by + l
		}
	}
	return strings.Join(lines, "\n")
}

func titlePart(n *node) string {
	if t := n.attrs["title"]; t != "" {
		return ` "` + strings.ReplaceAll(t, `"`, `\"`) + `"`
	}
	return ""
}

func colspan(n *node) int {
	if s := n.attrs["colspan"]; isDigits(s) {
		v, err := strconv.Atoi(s)
		if err != nil {
			return 1000
		}
		return max(1, min(1000, v))
	}
	return 1
}

func convertTag(n *node, s string, parents tagSet) string {
	inl, plain := parents&inline != 0, parents&noFormat != 0
	switch n.name {
	case documentName:
		return strings.Trim(s, "\n")
	case "a":
		return convertLink(n, s)
	case "b", "strong":
		if plain {
			return s
		}
		return mark(s, "**", "**")
	case "em", "i":
		if plain {
			return s
		}
		return mark(s, "*", "*")
	case "del", "s", "strike":
		if plain {
			return s
		}
		return mark(s, "~~", "~~")
	case "sub", "sup":
		if plain {
			return s
		}
		return mark(s, "", "")
	case "u":
		if strip(s) == "" {
			return s
		}
		return mark(s, "<u>", "</u>")
	case "blockquote":
		if s = strings.Trim(s, htmlSpace); inl {
			return " " + s + " "
		}
		if s == "" {
			return "\n"
		}
		return "\n" + indentLines(s, "> ", ">") + "\n\n"
	case "br":
		if !inl {
			return "  \n" + s
		}
		return s + " "
	case "code", "kbd", "samp":
		if plain {
			return s
		}
		return convertCode(s)
	case "div", "article", "section", "dl":
		if s = strip(s); inl {
			return " " + s + " "
		}
		return block(s)
	case "dd":
		if s = strip(s); inl {
			return " " + s + " "
		}
		if s == "" {
			return "\n"
		}
		return ":" + indentLines(s, "    ", "")[1:] + "\n"
	case "dt":
		if s = oneLine(strip(s)); inl {
			return " " + s + " "
		}
		if s == "" {
			return "\n"
		}
		return "\n\n" + s + "\n"
	case "hr":
		return "\n\n---\n\n"
	case "img":
		return convertImage(n)
	case "input":
		if n.attrs["type"] != "checkbox" {
			return ""
		}
		if _, ok := n.attrs["checked"]; ok {
			return "[x] "
		}
		return "[ ] "
	case "video":
		return convertVideo(n, s, inl)
	case "ul", "ol", "list":
		if parents&inItem != 0 {
			return "\n" + rstrip(s)
		}
		next := n.next
		for next != nil && next.kind != element && (next.kind == comment || next.kind == doctype || strip(next.text) == "") {
			next = next.next
		}
		if next != nil && (next.kind != element || next.name != "ul" && next.name != "ol") {
			s += "\n"
		}
		return "\n\n" + s
	case "li":
		return convertItem(n, s)
	case "p":
		if s = strings.Trim(s, htmlSpace); inl {
			return " " + s + " "
		}
		return block(s)
	case "pre":
		if s == "" {
			return ""
		}
		if i := len(s) - len(strings.TrimLeft(s, " \n")); strings.Contains(s[:i], "\n") {
			s = s[strings.LastIndexByte(s[:i], '\n')+1:]
		}
		return "\n\n```\n" + strings.TrimRight(s, " \n") + "\n```\n\n"
	case "q":
		return `"` + s + `"`
	case "script", "style":
		return ""
	case "table", "figcaption":
		return "\n\n" + strip(s) + "\n\n"
	case "caption":
		return strip(s) + "\n\n"
	case "td", "th":
		return " " + strings.ReplaceAll(strip(s), "\n", " ") + strings.Repeat(" |", colspan(n))
	case "tr":
		return convertRow(n, s)
	}
	if level, ok := headingLevel(n.name); ok && !inl {
		return "\n\n" + strings.Repeat("#", level) + " " + oneLine(strip(s)) + "\n\n"
	}
	return s
}

func oneLine(s string) string { return collapseSpace(s, " ") }

func convertCode(s string) string {
	prefix, suffix, s := chomp(s)
	if s == "" {
		return ""
	}
	most, run := 0, 0
	for i := range len(s) {
		if s[i] != '`' {
			run = 0
			continue
		}
		run++
		most = max(most, run)
	}
	fence := strings.Repeat("`", most+1)
	if most > 0 {
		s = " " + s + " "
	}
	return prefix + fence + s + fence + suffix
}

func convertLink(n *node, s string) string {
	prefix, suffix, s := chomp(s)
	if s == "" {
		return ""
	}
	if n.hasAncestor("pre") {
		return s
	}
	href := n.attrs["href"]
	if href == "" {
		return s
	}
	u, err := urlparse(href, "")
	if err != nil || u.scheme != "" && u.scheme != "http" && u.scheme != "https" && u.scheme != "file" {
		return prefix + s + suffix
	}
	u.path = quotePath(u.path)
	if href = u.String(); href == "" {
		return s
	}
	if strings.ReplaceAll(s, `\_`, "_") == href && n.attrs["title"] == "" {
		return "<" + href + ">"
	}
	return prefix + "[" + s + "](" + href + titlePart(n) + ")" + suffix
}

func isDataURI(s string) bool { return len(s) >= 5 && strings.EqualFold(s[:5], "data:") }

func convertImage(n *node) string {
	src := n.attrs["src"]
	if d := n.attrs["data-src"]; d != "" && (src == "" || isDataURI(src)) {
		src = d
	}
	if isDataURI(src) {
		src, _, _ = strings.Cut(src, ",")
		src += "..."
	}
	return "![" + strings.ReplaceAll(n.attrs["alt"], "\n", " ") + "](" + src + titlePart(n) + ")"
}

func convertVideo(n *node, s string, inl bool) string {
	if inl {
		return s
	}
	src, poster := n.attrs["src"], n.attrs["poster"]
	if src == "" {
		for _, c := range n.findAll("source") {
			if v, ok := c.attrs["src"]; ok {
				src = v
				break
			}
		}
	}
	switch {
	case src != "" && poster != "":
		return "[![" + s + "](" + poster + ")](" + src + ")"
	case src != "":
		return "[" + s + "](" + src + ")"
	case poster != "":
		return "![" + s + "](" + poster + ")"
	}
	return s
}

func convertItem(n *node, s string) string {
	if s = strip(s); s == "" {
		return "\n"
	}
	var bullet string
	if p := n.parent; p != nil && p.name == "ol" {
		start := 1
		if v, err := strconv.Atoi(p.attrs["start"]); err == nil && isDigits(p.attrs["start"]) {
			start = v
		}
		older := 0
		for c := n.prev; c != nil; c = c.prev {
			if c.kind == element && c.name == "li" {
				older++
				if c.olderItems > 0 {
					older += c.olderItems - 1
					break
				}
			}
		}
		n.olderItems = older + 1
		bullet = strconv.Itoa(start+older) + ". "
	} else {
		depth := -1
		for p := n; p != nil; p = p.parent {
			if p.name == "ul" {
				depth++
			}
		}
		bullet = string("*+-"[(depth+3)%3]) + " "
	}
	return bullet + indentLines(s, strings.Repeat(" ", len(bullet)), "")[len(bullet):] + "\n"
}

func previousTag(n *node) *node {
	for n = n.prev; n != nil && n.kind != element; n = n.prev {
	}
	return n
}

func convertRow(n *node, s string) string {
	cells := n.findAll("td", "th")
	first := previousTag(n) == nil
	if !first {
		return "|" + s + "\n"
	}
	head, span := true, 0
	for _, c := range cells {
		head = head && c.name == "th"
		span += colspan(c)
	}
	if n.parent == nil {
		return "|" + s + "\n"
	}
	head = head || n.parent.name == "thead" && len(n.parent.findAll("tr")) == 1
	rule := "| " + strings.Repeat("--- | ", max(1, span)-1) + "--- |\n"
	if span == 0 {
		rule = "|  |\n"
	}
	if head {
		return "|" + s + "\n" + rule
	}
	missing := n.parent.name != "tbody" || n.parent.parent != nil && n.parent.parent.find("thead") == nil
	if missing || previousTag(n.parent) == nil {
		return "| " + strings.Repeat(" | ", max(1, span)-1) + " |\n" + rule + "|" + s + "\n"
	}
	return "|" + s + "\n"
}
