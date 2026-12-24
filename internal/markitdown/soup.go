package markitdown

import (
	"context"
	"errors"
	"html"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"unicode/utf8"
)

type nodeKind uint8

const (
	element nodeKind = iota
	text
	otherText   // ruby and template text: shown, but not part of get_text
	instruction // instructions and declarations, shown like otherText
	comment
	doctype
)

// node is an element or a string of a parsed HTML document.
type node struct {
	kind        nodeKind
	name, text  string
	attrs       map[string]string
	parent      *node
	prev, next  *node
	first, last *node
	olderItems  int // list items before this one, plus one, once counted
}

func (n *node) isTag() bool { return n != nil && n.kind == element }

func (n *node) append(c *node) {
	c.parent, c.prev, c.next = n, n.last, nil
	if n.last != nil {
		n.last.next = c
	} else {
		n.first = c
	}
	n.last = c
}

func (n *node) extract() {
	if n.prev != nil {
		n.prev.next = n.next
	} else {
		n.parent.first = n.next
	}
	if n.next != nil {
		n.next.prev = n.prev
	} else {
		n.parent.last = n.prev
	}
	n.parent, n.prev, n.next = nil, nil, nil
}

// after is the node that follows n in the document order of root, below n itself when down is set.
func (n *node) after(root *node, down bool) *node {
	if down && n.first != nil {
		return n.first
	}
	for n != root && n != nil {
		if n.next != nil {
			return n.next
		}
		n = n.parent
	}
	return nil
}

func (n *node) findAll(names ...string) []*node {
	var out []*node
	for c := n.after(n, true); c != nil; c = c.after(n, true) {
		if c.kind == element && slices.Contains(names, c.name) {
			out = append(out, c)
		}
	}
	return out
}

func (n *node) find(names ...string) *node {
	for c := n.after(n, true); c != nil; c = c.after(n, true) {
		if c.kind == element && slices.Contains(names, c.name) {
			return c
		}
	}
	return nil
}

func (n *node) hasAncestor(name string) bool {
	for p := n.parent; p != nil; p = p.parent {
		if p.name == name {
			return true
		}
	}
	return false
}

// strings are the text pieces of n as get_text sees them.
func (n *node) strings() []string {
	var out []string
	for c := n.after(n, true); c != nil; c = c.after(n, true) {
		if c.kind == text {
			out = append(out, c.text)
		}
	}
	return out
}

const documentName = "[document]"

var voidTags = map[string]bool{"area": true, "base": true, "br": true, "col": true, "embed": true, "hr": true, "img": true,
	"input": true, "keygen": true, "link": true, "menuitem": true, "meta": true, "param": true, "source": true, "track": true,
	"wbr": true, "basefont": true, "bgsound": true, "command": true, "frame": true, "image": true, "isindex": true,
	"nextid": true, "spacer": true}

var errMarkup = errors.New("ParserRejectedMarkup")

// soup builds the tree BeautifulSoup builds with Python's html.parser, which follows none of the
// HTML5 repair rules.
type soup struct {
	ctx      context.Context
	raw      string
	root     *node
	stack    []*node
	open     map[string]int
	data     []string
	pre      int
	odd      int
	closed   []string
	cdata    string
	cdataEnd *regexp.Regexp
}

func parseHTML(ctx context.Context, s string) (*node, error) {
	p := &soup{ctx: ctx, raw: s, root: &node{name: documentName}, open: map[string]int{}}
	p.stack = []*node{p.root}
	i, err := p.goahead(0, false)
	if err == nil {
		_, err = p.goahead(i, true)
	}
	if err != nil {
		return nil, err
	}
	p.endData(text)
	return p.root, nil
}

func (p *soup) handleData(s string) { p.data = append(p.data, s) }

func (p *soup) endData(kind nodeKind) {
	if len(p.data) == 0 {
		return
	}
	s := strings.Join(p.data, "")
	p.data = p.data[:0]
	if p.pre == 0 && strings.Trim(s, " \n\t\f\r") == "" {
		if strings.Contains(s, "\n") {
			s = "\n"
		} else {
			s = " "
		}
	}
	if kind == text && p.odd > 0 {
		kind = otherText
	}
	p.stack[len(p.stack)-1].append(&node{kind: kind, text: s})
}

func keepsSpace(name string) bool { return name == "pre" || name == "textarea" }
func oddStrings(name string) bool {
	return name == "rt" || name == "rp" || name == "style" || name == "script" || name == "template"
}

func (p *soup) startTag(name string, attrs map[string]string, selfClosing bool) {
	p.endData(text)
	n := &node{name: name, attrs: attrs}
	p.stack[len(p.stack)-1].append(n)
	p.stack = append(p.stack, n)
	p.open[name]++
	if keepsSpace(name) {
		p.pre++
	}
	if oddStrings(name) {
		p.odd++
	}
	if selfClosing {
		p.closeTag(name)
	} else if voidTags[name] {
		p.closeTag(name)
		p.closed = append(p.closed, name)
	}
}

func (p *soup) endTag(name string) {
	if i := slices.Index(p.closed, name); i >= 0 {
		p.closed = slices.Delete(p.closed, i, i+1)
		return
	}
	p.closeTag(name)
}

func (p *soup) closeTag(name string) {
	p.endData(text)
	for p.open[name] > 0 {
		n := p.stack[len(p.stack)-1]
		p.stack = p.stack[:len(p.stack)-1]
		p.open[n.name]--
		if keepsSpace(n.name) {
			p.pre--
		}
		if oddStrings(n.name) {
			p.odd--
		}
		if n.name == name {
			return
		}
	}
}

func (p *soup) goahead(i int, end bool) (int, error) {
	raw, n := p.raw, len(p.raw)
	for steps := 0; i < n; steps++ {
		if steps&1023 == 0 && p.ctx.Err() != nil {
			return i, p.ctx.Err()
		}
		j := n
		if p.cdata != "" {
			m := p.cdataEnd.FindStringIndex(raw[i:])
			if m == nil {
				break
			}
			j = i + m[0]
		} else if k := strings.IndexAny(raw[i:], "&<"); k >= 0 {
			j = i + k
		}
		if i < j {
			p.handleData(raw[i:j])
		}
		if i = j; i == n {
			break
		}
		rest := raw[i:]
		switch {
		case rest[0] == '<':
			var k int
			var err error
			switch {
			case len(rest) > 1 && isAlpha(rest[1]):
				k = p.parseStartTag(i)
			case strings.HasPrefix(rest, "</"):
				k = p.parseEndTag(i)
			case strings.HasPrefix(rest, "<!--"):
				k = p.parseComment(i)
			case strings.HasPrefix(rest, "<?"):
				if k = strings.IndexByte(raw[i+2:], '>'); k >= 0 {
					p.special(raw[i+2:i+2+k], instruction)
					k += i + 3
				}
			case strings.HasPrefix(rest, "<!"):
				k, err = p.parseDeclaration(i)
			case i+1 < n:
				p.handleData("<")
				k = i + 1
			default:
				return p.flush(i, end), nil
			}
			if err != nil {
				return i, err
			}
			if k < 0 {
				if !end {
					return i, nil
				}
				if g := strings.IndexByte(raw[i+1:], '>'); g >= 0 {
					k = i + 1 + g + 1
				} else if l := strings.IndexByte(raw[i+1:], '<'); l >= 0 {
					k = i + 1 + l
				} else {
					k = i + 1
				}
				p.handleData(raw[i:k])
			}
			i = k
		case strings.HasPrefix(rest, "&#"):
			k := 2
			digit := isDigit
			if k < len(rest) && rest[k]|0x20 == 'x' {
				k++
				digit = isHex
			}
			from := k
			for k < len(rest) && digit(rest[k]) {
				k++
			}
			if k == from || k == len(rest) || isHex(rest[k]) {
				if strings.Contains(rest, ";") {
					p.handleData("&#")
					i += 2
				}
				return p.flush(i, end), nil
			}
			p.handleData(charRef(rest[from:k], from == 3))
			if rest[k] == ';' {
				k++
			}
			i += k
		default:
			k := 1
			for k < len(rest) && (isAlpha(rest[k]) || k > 1 && (isDigit(rest[k]) || rest[k] == '-' || rest[k] == '.')) {
				k++
			}
			if k == len(rest) {
				for k--; k > 1 && rest[k] != '-' && rest[k] != '.'; k-- {
				}
			}
			switch {
			case k > 1:
				p.handleData(entity(rest[1:k]))
				if rest[k] == ';' {
					k++
				}
				i += k
			case len(rest) > 1 && isAlpha(rest[1]):
				if end && len(rest) == 2 {
					i++
				}
				return p.flush(i, end), nil
			case len(rest) > 1:
				p.handleData("&")
				i++
			default:
				return p.flush(i, end), nil
			}
		}
	}
	return p.flush(i, end), nil
}

// flush hands over what is left at the end of the document.
func (p *soup) flush(i int, end bool) int {
	if end && i < len(p.raw) && p.cdata == "" {
		p.handleData(p.raw[i:])
		return len(p.raw)
	}
	return i
}

func (p *soup) special(s string, kind nodeKind) {
	p.endData(text)
	p.handleData(s)
	p.endData(kind)
}

var windows1252 = [32]rune{0x20ac, 0, 0x201a, 0x192, 0x201e, 0x2026, 0x2020, 0x2021, 0x2c6, 0x2030, 0x160, 0x2039, 0x152, 0,
	0x17d, 0, 0, 0x2018, 0x2019, 0x201c, 0x201d, 0x2022, 0x2013, 0x2014, 0x2dc, 0x2122, 0x161, 0x203a, 0x153, 0, 0x17e, 0x178}

func charRef(digits string, hexadecimal bool) string {
	base := 10
	if hexadecimal {
		base = 16
	}
	v, err := strconv.ParseInt(digits, base, 32)
	if err != nil || v == 0 || v > 0x10ffff || v >= 0xd800 && v <= 0xdfff {
		return "�"
	}
	if v >= 0x80 && v <= 0x9f && windows1252[v-0x80] != 0 {
		v = int64(windows1252[v-0x80])
	}
	return string(rune(v))
}

func entity(name string) string {
	s := html.UnescapeString("&" + name + ";")
	if strings.HasSuffix(s, ";") && name != "semi" {
		return "&" + name
	}
	return s
}

var (
	commentClose    = regexp.MustCompile(`--[\s\v\x{1c}-\x{1f}\x{85}\p{Z}]*>`)
	sectionClose    = regexp.MustCompile(`\][\s\v\x{1c}-\x{1f}\x{85}\p{Z}]*\][\s\v\x{1c}-\x{1f}\x{85}\p{Z}]*>`)
	msSectionClose  = regexp.MustCompile(`\][\s\v\x{1c}-\x{1f}\x{85}\p{Z}]*>`)
	declarationName = regexp.MustCompile(`^[a-zA-Z][-_.a-zA-Z0-9]*[\s\v\x{1c}-\x{1f}\x{85}\p{Z}]*`)
	endTagWhole     = regexp.MustCompile(`^</[\s\v\x{1c}-\x{1f}\x{85}\p{Z}]*([a-zA-Z][-.a-zA-Z0-9:_]*)[\s\v\x{1c}-\x{1f}\x{85}\p{Z}]*>`)
	cdataEnds       = map[string]*regexp.Regexp{
		"script": regexp.MustCompile(`(?i)</[\s\v\x{1c}-\x{1f}\x{85}\p{Z}]*script[\s\v\x{1c}-\x{1f}\x{85}\p{Z}]*>`),
		"style":  regexp.MustCompile(`(?i)</[\s\v\x{1c}-\x{1f}\x{85}\p{Z}]*style[\s\v\x{1c}-\x{1f}\x{85}\p{Z}]*>`),
	}
)

func (p *soup) parseComment(i int) int {
	m := commentClose.FindStringIndex(p.raw[i+4:])
	if m == nil {
		return -1
	}
	p.special(p.raw[i+4:i+4+m[0]], comment)
	return i + 4 + m[1]
}

func (p *soup) parseDeclaration(i int) (int, error) {
	raw := p.raw
	if strings.HasPrefix(raw[i:], "<![") {
		s := declarationName.FindString(raw[i+3:])
		if i+3+len(s) == len(raw) {
			return -1, nil
		}
		var end *regexp.Regexp
		switch strings.ToLower(strip(s)) {
		case "temp", "cdata", "ignore", "include", "rcdata":
			end = sectionClose
		case "if", "else", "endif":
			end = msSectionClose
		default:
			return 0, errMarkup
		}
		m := end.FindStringIndex(raw[i+3:])
		if m == nil {
			return -1, nil
		}
		body, kind := raw[i+3:i+3+m[0]], instruction
		if len(body) >= 6 && strings.EqualFold(body[:6], "CDATA[") {
			body, kind = body[6:], text
		}
		p.special(body, kind)
		return i + 3 + m[1], nil
	}
	const dt = "<!doctype"
	isDoctype := len(raw)-i >= len(dt) && strings.EqualFold(raw[i:i+len(dt)], dt)
	from := i + 2
	if isDoctype {
		from = i + len(dt)
	}
	g := strings.IndexByte(raw[from:], '>')
	if g < 0 {
		return -1, nil
	}
	if isDoctype {
		p.special("", doctype)
	} else {
		p.special("", comment)
	}
	return from + g + 1, nil
}

func (p *soup) parseEndTag(i int) int {
	raw := p.raw
	g := strings.IndexByte(raw[i+1:], '>')
	if g < 0 {
		return -1
	}
	gt := i + 1 + g + 1
	if m := endTagWhole.FindStringSubmatchIndex(raw[i:]); m != nil {
		name := strings.ToLower(raw[i+m[2] : i+m[3]])
		if p.cdata != "" && name != p.cdata {
			p.handleData(raw[i:gt])
			return gt
		}
		p.endTag(name)
		p.cdata = ""
		return gt
	}
	if p.cdata != "" {
		p.handleData(raw[i:gt])
		return gt
	}
	if i+2 >= len(raw) || !isAlpha(raw[i+2]) {
		if raw[i+2] != '>' {
			p.special("", comment)
		}
		return gt
	}
	name, k := tagName(raw, i+2)
	p.endTag(strings.ToLower(name))
	return k + strings.IndexByte(raw[k:], '>') + 1
}

// tagName reads a tag name and the spaces and slashes behind it.
func tagName(raw string, i int) (string, int) {
	k := i
	for k < len(raw) && strings.IndexByte("\t\n\r\f />\x00", raw[k]) < 0 {
		k++
	}
	return raw[i:k], skipGap(raw, k)
}

// skipGap is (?:\s|/(?!>))*.
func skipGap(raw string, k int) int {
	for {
		j := skipSpace(raw, k)
		if j < len(raw) && raw[j] == '/' && (j+1 == len(raw) || raw[j+1] != '>') {
			j++
		}
		if j == k {
			return k
		}
		k = j
	}
}

func skipSpace(raw string, k int) int {
	return len(raw) - len(lstrip(raw[k:]))
}

// attribute reads one attribute at k; end is k when there is none.
func attribute(raw string, k int) (name, value string, end int) {
	prev := raw[k-1]
	if prev != '\'' && prev != '"' && prev != '/' && len(rstrip(raw[max(0, k-4):k])) == k-max(0, k-4) {
		return "", "", k
	}
	stop := func(r rune) bool { return isSpace(r) || r == '/' || r == '>' }
	r, first := utf8.DecodeRuneInString(raw[k:])
	if first == 0 || stop(r) {
		return "", "", k
	}
	j := len(raw)
	if x := strings.IndexFunc(raw[k+first:], func(r rune) bool { return stop(r) || r == '=' }); x >= 0 {
		j = k + first + x
	}
	name = raw[k:j]
	v := skipSpace(raw, j)
	eq := v
	for eq < len(raw) && raw[eq] == '=' {
		eq++
	}
	if eq == v {
		return name, "", skipGap(raw, j)
	}
	from := skipSpace(raw, eq)
	if from < len(raw) && (raw[from] == '\'' || raw[from] == '"') {
		if q := strings.IndexByte(raw[from+1:], raw[from]); q >= 0 {
			return name, raw[from+1 : from+1+q], skipGap(raw, from+1+q+1)
		}
		switch {
		case from > eq:
			return name, "", skipGap(raw, from)
		case eq-v > 1:
			from = eq - 1
		default:
			return name, "", skipGap(raw, j)
		}
	}
	to := len(raw)
	if x := strings.IndexFunc(raw[from:], func(r rune) bool { return isSpace(r) || r == '>' }); x >= 0 {
		to = from + x
	}
	return name, raw[from:to], skipGap(raw, to)
}

func (p *soup) parseStartTag(i int) int {
	raw := p.raw
	tag, k := tagName(raw, i+1)
	tag = strings.ToLower(tag)
	attrs := map[string]string{}
	for {
		name, value, end := attribute(raw, k)
		if end == k {
			break
		}
		attrs[strings.ToLower(name)] = html.UnescapeString(value)
		k = end
	}
	k = skipSpace(raw, k)
	selfClosing := false
	switch {
	case k == len(raw):
		return -1
	case raw[k] == '>':
		k++
	case strings.HasPrefix(raw[k:], "/>"):
		k += 2
		selfClosing = true
	case raw[k] == '/' || raw[k] == '=' || isAlpha(raw[k]):
		return -1
	default:
		p.handleData(raw[i:k])
		return k
	}
	p.startTag(tag, attrs, selfClosing)
	if !selfClosing && cdataEnds[tag] != nil {
		p.cdata, p.cdataEnd = tag, cdataEnds[tag]
	}
	return k
}
