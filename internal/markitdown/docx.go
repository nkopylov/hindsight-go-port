package markitdown

import (
	"errors"
	"html"
	"path"
	"regexp"
	"slices"
	"strconv"
	"strings"
)

type wordKind int

const (
	wordText wordKind = iota
	wordTab
	wordRun
	wordParagraph
	wordLink
	wordCheckbox
	wordBookmark
	wordTable
	wordRow
	wordCell
	wordBreak
	wordImage
	wordNote
)

// word is an element of a Word document as the converter to HTML needs it.
type word struct {
	kind wordKind
	kids []*word
	// text is the text, the target of a link, the name of a bookmark, the type of an image, or
	// the kind and number of a note.
	text      string
	style     string // the name of the style
	alt       string
	list      string // o or u, then the level
	tags      []string
	heading   int
	colspan   int
	on        bool // a checked box, or a header row
	continued bool // a cell that is merged into the one above
}

type wordField struct {
	link     string // what a link field points to
	checkbox bool
	checked  bool
	begin    *xmlNode
}

type wordReader struct {
	a          *archive
	types      map[string]string
	styles     map[string]map[string]*xmlNode
	numbers    map[string]string
	abstract   map[string]*xmlNode
	styleLists map[string]string
	rels       relations
	field      string
	fields     []*wordField
	deleted    []*xmlNode
}

func convertDOCX(j *job, f file) (string, error) {
	a, err := j.openArchive(f.data)
	if err != nil {
		return "", err
	}
	defer a.close()
	rels, err := j.relationships(a, "")
	if err != nil {
		return "", err
	}
	main := rels.byKind(a, "officeDocument", "word/document.xml")
	if !a.has(main) {
		return "", errors.New("Could not find main document part. Are you sure this is a valid .docx file?") //nolint:staticcheck // the reference's text
	}
	if rels, err = j.relationships(a, main); err != nil {
		return "", err
	}
	part := func(name string) (*xmlNode, error) {
		p := rels.byKind(a, name, "word/"+name+".xml")
		if !a.has(p) {
			return nil, nil
		}
		data, err := a.read(p)
		if err != nil {
			return nil, err
		}
		return parseXML(j, data, true)
	}
	r := &wordReader{a: a}
	if err := r.readTypes(j); err != nil {
		return "", err
	}
	styles, err := part("styles")
	if err != nil {
		return "", err
	}
	r.readStyles(styles)
	numbering, err := part("numbering")
	if err != nil {
		return "", err
	}
	r.readNumbering(numbering)

	notes := map[string][]*word{}
	for _, kind := range []string{"footnote", "endnote"} {
		root, err := part(kind + "s")
		if err != nil {
			return "", err
		}
		if root == nil {
			continue
		}
		if r.rels, err = j.relationships(a, rels.byKind(a, kind+"s", "word/"+kind+"s.xml")); err != nil {
			return "", err
		}
		prepareWord(root)
		r.fields, r.field, r.deleted = nil, "", nil
		for _, n := range root.children("w:" + kind) {
			if t := n.attr("type"); t != "separator" && t != "continuationSeparator" {
				notes[kind+"-"+n.attr("id")], _ = r.readAll(n.kids)
			}
		}
	}
	data, err := a.read(main)
	if err != nil {
		return "", err
	}
	root, err := parseXML(j, data, true)
	if err != nil {
		return "", err
	}
	body := root.child("w:body")
	if body == nil {
		return "", errors.New("Could not find the body element: are you sure this is a docx file?") //nolint:staticcheck // the reference's text
	}
	prepareWord(root)
	r.rels, r.fields, r.field, r.deleted = rels, nil, "", nil
	content, _ := r.readAll(body.kids)

	w := &wordHTML{}
	nodes := w.all(content, false)
	var list []*tagNode
	for _, id := range slices.Clone(w.notes) {
		back := &tagNode{tags: []string{"p"}, joins: true, kids: []*tagNode{{text: " "}, element1("a", ` href="#`+html.EscapeString(noteRef(id))+`"`, &tagNode{text: "↑"})}}
		note, ok := notes[id]
		if !ok {
			continue
		}
		list = append(list, element1("li", "", append(w.all(note, false), back)...))
	}
	nodes = append(nodes, element1("ol", "", list...))
	var b strings.Builder
	writeTags(&b, joinTags(dropEmpty(nodes)))
	return j.html(b.String())
}

func noteRef(id string) string {
	kind, n, _ := strings.Cut(id, "-")
	return kind + "-ref-" + n
}

// prepareWord puts formulas in as text and keeps the fallback of alternate contents.
func prepareWord(root *xmlNode) {
	formulasToLaTeX(root)
	var walk func(n *xmlNode)
	walk = func(n *xmlNode) {
		for i := 0; i < len(n.kids); i++ {
			if c := n.kids[i]; c.tag() == "mc:AlternateContent" {
				var kids []*xmlNode
				if f := c.child("mc:Fallback"); f != nil {
					kids = f.kids
				}
				n.kids = slices.Replace(n.kids, i, i+1, kids...)
				i += len(kids) - 1
				continue
			}
			walk(n.kids[i])
		}
	}
	walk(root)
}

func (r *wordReader) readTypes(j *job) error {
	r.types = map[string]string{}
	if !r.a.has("[Content_Types].xml") {
		return nil
	}
	data, err := r.a.read("[Content_Types].xml")
	if err != nil {
		return err
	}
	root, err := parseXML(j, data, true)
	for _, d := range root.children("Default") {
		r.types["."+d.attr("Extension")] = d.attr("ContentType")
	}
	for _, o := range root.children("Override") {
		r.types[strings.TrimLeft(o.attr("PartName"), "/")] = o.attr("ContentType")
	}
	return err
}

func (r *wordReader) typeOf(p string) string {
	ext := path.Ext(p)
	for _, key := range []string{p, ext} {
		if t, ok := r.types[key]; ok {
			return t
		}
	}
	switch ext = strings.ToLower(ext); ext {
	case ".png", ".gif", ".jpeg", ".tiff", ".bmp":
		return "image/" + ext[1:]
	case ".jpg":
		return "image/jpeg"
	case ".tif":
		return "image/tiff"
	}
	return "None"
}

func (r *wordReader) readStyles(root *xmlNode) {
	r.styles = map[string]map[string]*xmlNode{"paragraph": {}, "character": {}, "numbering": {}}
	for _, s := range root.children("w:style") {
		id, ok := s.lookup("styleId")
		kind, typed := s.lookup("type")
		if !typed {
			kind = "paragraph"
		}
		if set := r.styles[kind]; ok && set != nil && set[id] == nil {
			set[id] = s
		}
	}
}

func (r *wordReader) readNumbering(root *xmlNode) {
	r.numbers, r.abstract, r.styleLists = map[string]string{}, map[string]*xmlNode{}, map[string]string{}
	for _, n := range root.children("w:num") {
		r.numbers[n.attr("numId")] = n.child("w:abstractNumId").attr("val")
	}
	for _, n := range root.children("w:abstractNum") {
		r.abstract[n.attr("abstractNumId")] = n
	}
	for _, n := range root.children("w:abstractNum") {
		for _, l := range n.children("w:lvl") {
			if id, ok := l.child("w:pStyle").lookup("val"); ok {
				r.styleLists[id] = listLevel(l)
			}
		}
	}
}

func listLevel(l *xmlNode) string {
	level, ok := l.lookup("ilvl")
	if !ok {
		level = "0"
	}
	if l.child("w:numFmt").attr("val") == "bullet" {
		return "u" + level
	}
	return "o" + level
}

func (r *wordReader) level(num, level string) string {
	for range 20 {
		n := r.abstract[r.numbers[num]]
		if n == nil {
			return ""
		}
		link, ok := n.child("w:numStyleLink").lookup("val")
		if !ok {
			found := ""
			for _, l := range n.children("w:lvl") {
				if v, ok := l.lookup("ilvl"); ok && v == level || !ok && level == "0" && found == "" {
					found = listLevel(l)
				}
			}
			return found
		}
		num = r.styles["numbering"][link].path("w:pPr", "w:numPr", "w:numId").attr("val")
	}
	return ""
}

func (r *wordReader) listOf(style string, numPr *xmlNode) string {
	num, ok := numPr.child("w:numId").lookup("val")
	level, leveled := numPr.child("w:ilvl").lookup("val")
	if ok && leveled {
		return r.level(num, level)
	}
	if l := r.styleLists[style]; l != "" {
		return l
	}
	if ok {
		return r.level(num, "0")
	}
	return ""
}

func (r *wordReader) readAll(nodes []*xmlNode) (out, extra []*word) {
	for _, n := range nodes {
		if n.name != "" {
			o, e := r.read(n)
			out, extra = append(out, o...), append(extra, e...)
		}
	}
	return out, extra
}

func one(w *word) ([]*word, []*word) { return []*word{w}, nil }

// wordFlag reads an element that switches something on by being there.
func wordFlag(n *xmlNode) bool {
	v := n.attr("val")
	return n != nil && v != "false" && v != "0"
}

func (r *wordReader) read(n *xmlNode) (out, extra []*word) {
	switch n.tag() {
	case "w:t":
		return one(&word{text: n.allText()})
	case "w:r":
		return r.run(n)
	case "w:p":
		return r.paragraph(n)
	case "w:fldChar":
		return r.fieldMark(n), nil
	case "w:instrText":
		r.field += n.allText()
	case "w:tab":
		return one(&word{kind: wordTab})
	case "w:noBreakHyphen":
		return one(&word{text: "\u2011"})
	case "w:softHyphen":
		return one(&word{text: "\u00ad"})
	case "w:sym":
		if c := symbol(n.attr("font"), n.attr("char")); c != "" {
			return one(&word{text: c})
		}
	case "w:tbl":
		kids, extra := r.readAll(n.kids)
		return []*word{{kind: wordTable, kids: mergeRows(kids)}}, extra
	case "w:tr":
		pr := n.child("w:trPr")
		if pr.child("w:del") != nil {
			return nil, nil
		}
		kids, extra := r.readAll(n.kids)
		return []*word{{kind: wordRow, kids: kids, on: pr.child("w:tblHeader") != nil}}, extra
	case "w:tc":
		pr := n.child("w:tcPr")
		kids, extra := r.readAll(n.kids)
		c := &word{kind: wordCell, kids: kids, colspan: 1}
		if s, err := strconv.Atoi(pr.child("w:gridSpan").attr("val")); err == nil {
			c.colspan = s
		}
		if m := pr.child("w:vMerge"); m != nil {
			c.continued = m.attr("val") == "" || m.attr("val") == "continue"
		}
		return []*word{c}, extra
	case "w:customXml", "w:ins", "w:moveFromRangeEnd", "w:moveFromRangeStart", "w:moveTo", "w:moveToRangeEnd",
		"w:moveToRangeStart", "w:object", "w:smartTag", "w:drawing", "v:group", "v:rect", "v:roundrect",
		"v:shape", "v:textbox", "w:txbxContent":
		return r.readAll(n.kids)
	case "w:pict":
		out, extra := r.readAll(n.kids)
		return nil, append(extra, out...)
	case "w:hyperlink":
		kids, extra := r.readAll(n.kids)
		anchor, anchored := n.lookup("anchor")
		href := "#" + anchor
		if id, ok := n.lookup("id"); ok {
			if href = r.rels.byID(id).raw; anchored {
				href, _, _ = strings.Cut(href, "#")
				href += "#" + anchor
			}
		} else if !anchored {
			return kids, extra
		}
		return []*word{{kind: wordLink, text: href, kids: kids}}, extra
	case "w:bookmarkStart":
		if name := n.attr("name"); name != "_GoBack" {
			return one(&word{kind: wordBookmark, text: name})
		}
	case "w:br":
		if t := n.attr("type"); t == "" || t == "textWrapping" {
			return one(&word{kind: wordBreak})
		}
	case "wp:inline", "wp:anchor":
		return r.picture(n), nil
	case "v:imagedata":
		if id, ok := n.lookup("id"); ok {
			return one(&word{kind: wordImage, text: r.typeOf(r.rels.byID(id).target)})
		}
	case "w:footnoteReference":
		return one(&word{kind: wordNote, text: "footnote-" + n.attr("id")})
	case "w:endnoteReference":
		return one(&word{kind: wordNote, text: "endnote-" + n.attr("id")})
	case "mc:AlternateContent":
		if f := n.child("mc:Fallback"); f != nil {
			return r.readAll(f.kids)
		}
	case "w:sdt":
		return r.control(n)
	}
	return nil, nil
}

func symbol(font, char string) string {
	table := []rune(symbolFonts[font])
	at := func(hex string) string {
		n, err := strconv.ParseInt(hex, 16, 32)
		if err != nil || n < 32 || int(n)-32 >= len(table) || table[n-32] == 0 {
			return ""
		}
		return string(table[n-32])
	}
	if s := at(char); s != "" || len(char) < 4 || !strings.HasPrefix(char, "F0") {
		return s
	}
	return at(char[2:])
}

func (r *wordReader) run(n *xmlNode) (out, extra []*word) {
	pr := n.child("w:rPr")
	w := &word{kind: wordRun}
	if id, ok := pr.child("w:rStyle").lookup("val"); ok {
		w.style = r.styles["character"][id].child("w:name").attr("val")
	}
	add := func(on bool, tag string) {
		if on {
			w.tags = append(w.tags, tag)
		}
	}
	add(wordFlag(pr.child("w:strike", "w:dstrike")), "s")
	switch pr.child("w:u").attr("val") {
	case "", "false", "0", "none":
	default:
		add(true, "u")
	}
	add(pr.child("w:vertAlign").attr("val") == "subscript", "sub")
	add(pr.child("w:vertAlign").attr("val") == "superscript", "sup")
	add(wordFlag(pr.child("w:i")), "em")
	add(wordFlag(pr.child("w:b")), "strong")
	add(strings.EqualFold(w.style, "Strong"), "strong")
	w.kids, extra = r.readAll(n.kids)
	for _, f := range slices.Backward(r.fields) {
		if f.link != "" {
			w.kids = []*word{{kind: wordLink, text: f.link, kids: w.kids}}
			break
		}
	}
	return []*word{w}, extra
}

var headingStyle = regexp.MustCompile(`^(?i:heading) ([1-6])$`)

func (r *wordReader) paragraph(n *xmlNode) (out, extra []*word) {
	pr := n.child("w:pPr")
	if pr.path("w:rPr", "w:del") != nil {
		r.deleted = append(r.deleted, n.kids...)
		return nil, nil
	}
	kids := n.kids
	if len(r.deleted) > 0 {
		kids = slices.Concat(r.deleted, kids)
		r.deleted = nil
	}
	w := &word{kind: wordParagraph}
	id := pr.child("w:pStyle").attr("val")
	name := r.styles["paragraph"][id].child("w:name").attr("val")
	if m := headingStyle.FindStringSubmatch(name); m != nil {
		w.heading = int(m[1][0] - '0')
	}
	if len(id) == 8 && id[:7] == "Heading" && id[7] >= '1' && id[7] <= '6' {
		w.heading = int(id[7] - '0')
	}
	if w.heading == 0 && (id == "Heading" || strings.EqualFold(name, "Heading")) {
		w.heading = 1
	}
	w.list = r.listOf(id, pr.child("w:numPr"))
	w.kids, extra = r.readAll(kids)
	return append([]*word{w}, extra...), nil
}

var (
	linkField     = regexp.MustCompile(`^\s*HYPERLINK\s+(\\l\s+)?(?:"(.*)"|([^\\]\S*))`)
	checkboxField = regexp.MustCompile(`^\s*FORMCHECKBOX`)
)

func (r *wordReader) fieldMark(n *xmlNode) []*word {
	parse := func(f *wordField) *wordField {
		if m := linkField.FindStringSubmatch(r.field); m != nil {
			link := m[2] + m[3]
			if m[1] != "" {
				link = "#" + link
			}
			return &wordField{link: link}
		}
		if checkboxField.MatchString(r.field) {
			box := f.begin.path("w:ffData", "w:checkBox")
			c := box.child("w:checked")
			if c == nil {
				c = box.child("w:default")
			}
			return &wordField{checkbox: true, checked: wordFlag(c)}
		}
		return &wordField{}
	}
	last := len(r.fields) - 1
	switch n.attr("fldCharType") {
	case "begin":
		r.fields = append(r.fields, &wordField{begin: n})
		r.field = ""
	case "separate":
		if last >= 0 {
			r.fields[last] = parse(r.fields[last])
		}
	case "end":
		if last < 0 {
			return nil
		}
		f := r.fields[last]
		r.fields = r.fields[:last]
		if f.begin != nil {
			f = parse(f)
		}
		if f.checkbox {
			return []*word{{kind: wordCheckbox, on: f.checked}}
		}
	}
	return nil
}

func (r *wordReader) picture(n *xmlNode) []*word {
	pr := n.child("wp:docPr")
	alt := pr.attr("descr")
	if strip(alt) == "" {
		alt = pr.attr("title")
	}
	link := r.rels.byID(pr.child("a:hlinkClick").attr("id")).raw
	var out []*word
	for _, g := range n.children("a:graphic") {
		for _, d := range g.children("a:graphicData") {
			for _, p := range d.children("pic:pic") {
				for _, f := range p.children("pic:blipFill") {
					for _, b := range f.children("a:blip") {
						id, ok := b.lookup("embed")
						if !ok {
							if id, ok = b.lookup("link"); !ok {
								continue
							}
						}
						w := &word{kind: wordImage, alt: alt, text: r.typeOf(r.rels.byID(id).target)}
						if link != "" {
							w = &word{kind: wordLink, text: link, kids: []*word{w}}
						}
						out = append(out, w)
					}
				}
			}
		}
	}
	return out
}

// control reads a content control; the text of a checkbox control becomes the box.
func (r *wordReader) control(n *xmlNode) (out, extra []*word) {
	if c := n.child("w:sdtContent"); c != nil {
		out, extra = r.readAll(c.kids)
	}
	box := n.path("w:sdtPr", "w14:checkbox")
	if box == nil {
		return out, extra
	}
	c := box.child("w14:checked")
	v, _ := c.lookup("val")
	mark := word{kind: wordCheckbox, on: c != nil && v != "false" && v != "0"}
	found := false
	var walk func(ws []*word)
	walk = func(ws []*word) {
		for i, w := range ws {
			if w.kind == wordText && w.text != "" && !found {
				found = true
				ws[i] = &mark
			}
			walk(w.kids)
		}
	}
	walk(out)
	if !found {
		out = []*word{&mark}
	}
	return out, extra
}

// mergeRows drops the cells that continue the one above them.
func mergeRows(rows []*word) []*word {
	for _, r := range rows {
		if r.kind != wordRow || slices.ContainsFunc(r.kids, func(c *word) bool { return c.kind != wordCell }) {
			return rows
		}
	}
	used := map[int]bool{}
	for _, r := range rows {
		at := 0
		var kept []*word
		for _, c := range r.kids {
			if !c.continued || !used[at] {
				used[at] = true
				kept = append(kept, c)
			}
			at += c.colspan
		}
		r.kids = kept
	}
	return rows
}

// tagNode is an element of the HTML, a text when it has no tags, or a mark that keeps its parent.
type tagNode struct {
	tags  []string // the first is the name; a list accepts the others when it joins
	attrs string
	text  string
	kids  []*tagNode
	joins bool // goes into the element before it if that is of the same kind
	keep  bool
}

func element1(tag, attrs string, kids ...*tagNode) *tagNode {
	return &tagNode{tags: []string{tag}, attrs: attrs, kids: kids}
}

type wordHTML struct{ notes []string }

func (w *wordHTML) all(ws []*word, header bool) []*tagNode {
	var out []*tagNode
	for _, x := range ws {
		out = append(out, w.node(x, header)...)
	}
	return out
}

func (w *wordHTML) node(x *word, header bool) []*tagNode {
	attr := func(name, value string) string { return " " + name + `="` + html.EscapeString(value) + `"` }
	keep := &tagNode{keep: true}
	switch x.kind {
	case wordText:
		return []*tagNode{{text: x.text}}
	case wordTab:
		return []*tagNode{{text: "\t"}}
	case wordRun:
		nodes := w.all(x.kids, header)
		for _, t := range x.tags {
			nodes = []*tagNode{{tags: []string{t}, joins: true, kids: nodes}}
		}
		return nodes
	case wordParagraph:
		return paragraphPath(x, w.all(x.kids, header))
	case wordLink:
		return []*tagNode{{tags: []string{"a"}, attrs: attr("href", x.text), joins: true, kids: w.all(x.kids, header)}}
	case wordCheckbox:
		a := attr("type", "checkbox")
		if x.on {
			a = attr("checked", "checked") + a
		}
		return []*tagNode{element1("input", a)}
	case wordBookmark:
		return []*tagNode{{tags: []string{"a"}, attrs: attr("id", x.text), joins: true, kids: []*tagNode{keep}}}
	case wordTable:
		body := slices.IndexFunc(x.kids, func(r *word) bool { return r.kind != wordRow || !r.on })
		if body < 0 {
			body = len(x.kids)
		}
		if body == 0 {
			return []*tagNode{element1("table", "", append([]*tagNode{keep}, w.all(x.kids, false)...)...)}
		}
		head := element1("thead", "", w.all(x.kids[:body], true)...)
		return []*tagNode{element1("table", "", keep, head, element1("tbody", "", w.all(x.kids[body:], false)...))}
	case wordRow:
		return []*tagNode{element1("tr", "", append([]*tagNode{keep}, w.all(x.kids, header)...)...)}
	case wordCell:
		tag, a := "td", ""
		if header {
			tag = "th"
		}
		if x.colspan != 1 {
			a = attr("colspan", strconv.Itoa(x.colspan))
		}
		return []*tagNode{element1(tag, a, append([]*tagNode{keep}, w.all(x.kids, header)...)...)}
	case wordBreak:
		return []*tagNode{element1("br", "")}
	case wordImage:
		a := ""
		if x.alt != "" {
			a = attr("alt", x.alt)
		}
		return []*tagNode{element1("img", a+attr("src", "data:"+x.text+";base64,"))}
	case wordNote:
		w.notes = append(w.notes, x.text)
		label := &tagNode{text: "[" + strconv.Itoa(len(w.notes)) + "]"}
		return []*tagNode{element1("sup", "", element1("a", attr("href", "#"+x.text)+attr("id", noteRef(x.text)), label))}
	}
	return nil
}

func paragraphPath(x *word, kids []*tagNode) []*tagNode {
	if x.heading > 0 {
		return []*tagNode{element1("h"+strconv.Itoa(x.heading), "", kids...)}
	}
	if len(x.list) != 2 || x.list[1] < '0' || x.list[1] > '4' {
		return []*tagNode{element1("p", "", kids...)}
	}
	item := element1("li", "", kids...)
	out := &tagNode{tags: []string{x.list[:1] + "l"}, joins: true, kids: []*tagNode{item}}
	for range x.list[1] - '0' {
		li := &tagNode{tags: []string{"li"}, joins: true, kids: []*tagNode{out}}
		out = &tagNode{tags: []string{"ul", "ol"}, joins: true, kids: []*tagNode{li}}
	}
	return []*tagNode{out}
}

func (t *tagNode) void() bool {
	return len(t.kids) == 0 && slices.Contains([]string{"br", "hr", "img", "input"}, t.tags[0])
}

func dropEmpty(nodes []*tagNode) []*tagNode {
	var out []*tagNode
	for _, n := range nodes {
		if n.tags != nil {
			if n.kids = dropEmpty(n.kids); len(n.kids) == 0 && !n.void() {
				continue
			}
		} else if !n.keep && n.text == "" {
			continue
		}
		out = append(out, n)
	}
	return out
}

// joinTags merges neighbours that belong together, such as the items of one list.
func joinTags(nodes []*tagNode) []*tagNode {
	var out []*tagNode
	for _, n := range nodes {
		n.kids = joinTags(n.kids)
		out = joinTag(out, n)
	}
	return out
}

func joinTag(out []*tagNode, n *tagNode) []*tagNode {
	if len(out) > 0 && n.joins {
		last := out[len(out)-1]
		if last.tags != nil && slices.Contains(n.tags, last.tags[0]) && last.attrs == n.attrs {
			for _, k := range n.kids {
				last.kids = joinTag(last.kids, k)
			}
			return out
		}
	}
	return append(out, n)
}

func writeTags(b *strings.Builder, nodes []*tagNode) {
	for _, n := range nodes {
		switch {
		case n.keep:
		case n.tags == nil:
			b.WriteString(html.EscapeString(n.text))
		case n.void():
			b.WriteString("<" + n.tags[0] + n.attrs + " />")
		default:
			b.WriteString("<" + n.tags[0] + n.attrs + ">")
			writeTags(b, n.kids)
			b.WriteString("</" + n.tags[0] + ">")
		}
	}
}
