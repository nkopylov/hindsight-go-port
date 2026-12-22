package markitdown

import (
	"bytes"
	"cmp"
	"fmt"
	"html"
	"math"
	"path"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/nkopylov/hindsight-go-port/internal/pyfmt"
)

// slide is a part of a presentation with what its shapes refer to and take their places from.
type slide struct {
	j      *job
	a      *archive
	tree   *xmlNode
	rels   relations
	parent *slide // the layout of a slide, the master of a layout
}

func convertPPTX(j *job, f file) (string, error) {
	a, err := j.openArchive(f.data)
	if err != nil {
		return "", err
	}
	defer a.close()
	rels, err := j.relationships(a, "")
	if err != nil {
		return "", err
	}
	main := rels.byKind(a, "officeDocument", "ppt/presentation.xml")
	data, err := a.read(main)
	if err != nil {
		return "", err
	}
	root, err := parseXML(j, data, true)
	if err != nil {
		return "", err
	}
	if rels, err = j.relationships(a, main); err != nil {
		return "", err
	}
	var b strings.Builder
	layouts := map[string]*slide{}
	for i, id := range root.child("p:sldIdLst").children("p:sldId") {
		s, err := j.slide(a, rels.byID(id.rel("id")).target)
		if err != nil {
			return "", fmt.Errorf("slide %d: %w", i+1, err)
		}
		if s.parent, err = s.above("slideLayout", layouts); err != nil {
			return "", err
		}
		if s.parent != nil && s.parent.parent == nil {
			if s.parent.parent, err = s.parent.above("slideMaster", layouts); err != nil {
				return "", err
			}
		}
		text := fmt.Sprintf("\n\n<!-- Slide number: %d -->\n", i+1)
		var title *xmlNode
		for _, x := range s.shapes(s.tree) {
			if ph := placeholder(x); ph != nil && placeholderIndex(ph) == "0" {
				title = x
				break
			}
		}
		var body strings.Builder
		if err := s.write(&body, s.sorted(s.tree, true), title); err != nil {
			return "", err
		}
		b.WriteString(rstrip(text + body.String()))
		notes, err := s.notes()
		if err != nil {
			return "", err
		}
		if strip(notes) != "" {
			b.WriteString(rstrip("\n\n### Notes:\n" + notes))
		}
	}
	return strip(b.String()), nil
}

// rel is an attribute that names a relationship.
func (n *xmlNode) rel(name string) string {
	if n != nil {
		for _, a := range n.attrs {
			if a.prefix == "r" && a.name == name {
				return a.value
			}
		}
	}
	return ""
}

func (j *job) slide(a *archive, part string) (*slide, error) {
	data, err := a.read(part)
	if err != nil {
		return nil, err
	}
	root, err := parseXML(j, data, true)
	if err != nil {
		return nil, err
	}
	rels, err := j.relationships(a, part)
	return &slide{j: j, a: a, tree: root.path("p:cSld", "p:spTree"), rels: rels}, err
}

func (s *slide) above(kind string, seen map[string]*slide) (*slide, error) {
	part := s.rels.byKind(s.a, kind, "")
	if part == "" {
		return nil, nil
	}
	if seen[part] == nil {
		p, err := s.j.slide(s.a, part)
		if err != nil {
			return nil, err
		}
		seen[part] = p
	}
	return seen[part], nil
}

func (s *slide) notes() (string, error) {
	part := s.rels.byKind(s.a, "notesSlide", "")
	if part == "" {
		return "", nil
	}
	n, err := s.j.slide(s.a, part)
	if err != nil {
		return "", err
	}
	for _, x := range n.shapes(n.tree) {
		if ph := placeholder(x); ph != nil && ph.attr("type") == "body" {
			return frameText(x.child("p:txBody")), nil
		}
	}
	return "", nil
}

func (s *slide) shapes(tree *xmlNode) []*xmlNode {
	return tree.children("p:sp", "p:grpSp", "p:graphicFrame", "p:cxnSp", "p:pic")
}

// details are the non-visual properties of a shape.
func details(x *xmlNode) *xmlNode {
	return x.child("p:nvSpPr", "p:nvGrpSpPr", "p:nvGraphicFramePr", "p:nvCxnSpPr", "p:nvPicPr")
}

func placeholder(x *xmlNode) *xmlNode { return details(x).path("p:nvPr", "p:ph") }

func placeholderIndex(ph *xmlNode) string {
	if i, ok := ph.lookup("idx"); ok {
		return i
	}
	return "0"
}

func offset(x *xmlNode) (top, left float64, ok bool) {
	at := x.child("p:xfrm")
	if x.name != "graphicFrame" {
		at = x.child("p:spPr", "p:grpSpPr").child("a:xfrm")
	}
	off := at.child("a:off")
	if off == nil {
		return math.Inf(-1), math.Inf(-1), false
	}
	top, _ = strconv.ParseFloat(off.attr("y"), 64)
	left, _ = strconv.ParseFloat(off.attr("x"), 64)
	return top, left, true
}

// place is where a shape is; a placeholder may take it from the layout or the master.
func (s *slide) place(x *xmlNode) (top, left float64) {
	top, left, ok := offset(x)
	ph := placeholder(x)
	if ok || ph == nil || s.parent == nil {
		return top, left
	}
	for _, l := range s.parent.shapes(s.parent.tree) {
		lph := placeholder(l)
		if lph == nil || placeholderIndex(lph) != placeholderIndex(ph) {
			continue
		}
		if top, left, ok = offset(l); ok || l.name != "sp" || s.parent.parent == nil {
			return top, left
		}
		kind := lph.attr("type")
		switch kind {
		case "", "obj", "chart", "clipArt", "dgm", "media", "pic", "subTitle", "tbl":
			kind = "body"
		case "ctrTitle":
			kind = "title"
		}
		for _, m := range s.parent.parent.shapes(s.parent.parent.tree) {
			if mph := placeholder(m); mph != nil && mph.attr("type") == kind {
				top, left, _ = offset(m)
				break
			}
		}
		return top, left
	}
	return top, left
}

func (s *slide) sorted(tree *xmlNode, inherit bool) []*xmlNode {
	type placed struct {
		x         *xmlNode
		top, left float64
	}
	var list []placed
	for _, x := range s.shapes(tree) {
		p := placed{x: x}
		if inherit {
			p.top, p.left = s.place(x)
		} else {
			p.top, p.left, _ = offset(x)
		}
		list = append(list, p)
	}
	slices.SortStableFunc(list, func(a, b placed) int {
		return cmp.Or(cmp.Compare(a.top, b.top), cmp.Compare(a.left, b.left))
	})
	out := make([]*xmlNode, len(list))
	for i, p := range list {
		out[i] = p.x
	}
	return out
}

func (s *slide) write(b *strings.Builder, shapes []*xmlNode, title *xmlNode) error {
	for _, x := range shapes {
		switch x.name {
		case "pic":
			if err := s.picture(b, x); err != nil {
				return err
			}
		case "graphicFrame":
			data := x.path("a:graphic", "a:graphicData")
			if t := data.child("a:tbl"); t != nil {
				md, err := s.table(t)
				if err != nil {
					return err
				}
				b.WriteString(strip(md) + "\n")
			}
			if c := data.child("c:chart"); c != nil {
				md, err := s.chart(c.rel("id"))
				if err != nil {
					return err
				}
				b.WriteString(md)
			}
		case "sp":
			text := frameText(x.child("p:txBody"))
			if x != title {
				b.WriteString(text + "\n")
			} else if strip(text) != "" {
				b.WriteString("# " + lstrip(text) + "\n")
			}
		case "grpSp":
			if err := s.write(b, s.sorted(x, false), nil); err != nil {
				return err
			}
		}
	}
	return nil
}

func frameText(body *xmlNode) string {
	var lines []string
	for _, p := range body.children("a:p") {
		var b strings.Builder
		for _, c := range p.children("a:r", "a:br", "a:fld") {
			if c.name == "br" {
				b.WriteByte('\v')
			} else {
				b.WriteString(c.child("a:t").allText())
			}
		}
		lines = append(lines, b.String())
	}
	return strings.Join(lines, "\n")
}

func (s *slide) table(t *xmlNode) (string, error) {
	var b strings.Builder
	b.WriteString("<html><body><table>")
	tag := "th"
	for _, r := range t.children("a:tr") {
		b.WriteString("<tr>")
		for _, c := range r.children("a:tc") {
			b.WriteString("<" + tag + ">" + html.EscapeString(frameText(c.child("a:txBody"))) + "</" + tag + ">")
		}
		b.WriteString("</tr>")
		tag = "td"
	}
	b.WriteString("</table></body></html>")
	return s.j.html(b.String())
}

var (
	notWord     = regexp.MustCompile(`[^\p{L}\p{N}_]`)
	altBrackets = regexp.MustCompile(`[\r\n\[\]]`)
)

func (s *slide) picture(b *strings.Builder, x *xmlNode) error {
	pr := details(x)
	if pr.path("p:nvPr", "a:videoFile") != nil && placeholder(x) == nil {
		return nil
	}
	target := ""
	blip := x.path("p:blipFill", "a:blip")
	if target = s.rels.byID(blip.rel("embed")).target; target == "" {
		for _, svg := range x.descendants("asvg:svgBlip") {
			if target = s.rels.byID(svg.rel("embed")).target; target != "" {
				break
			}
		}
	}
	if placeholder(x) != nil && !s.a.has(target) {
		return nil
	}
	var texts []string
	if s.j.Caption != nil && s.a.has(target) {
		image, err := s.a.read(target)
		if err != nil {
			return err
		}
		if mime := imageType(image, target); mime != "" {
			// A picture the model cannot read keeps its own description.
			if c, err := s.j.caption(mime, path.Ext(target), image); err == nil && strip(c) != "" {
				texts = append(texts, c)
			}
		}
	}
	name := pr.child("p:cNvPr").attr("name")
	if d := pr.child("p:cNvPr").attr("descr"); strip(d) != "" {
		texts = append(texts, d)
	}
	alt := strings.Join(texts, "\n")
	if alt == "" {
		alt = name
	}
	alt = altBrackets.ReplaceAllString(alt, " ")
	b.WriteString("\n![" + strings.Join(strings.FieldsFunc(alt, isSpace), " ") + "](" + notWord.ReplaceAllString(name, "") + ".jpg)\n")
	return s.j.ctx.Err()
}

func imageType(data []byte, name string) string {
	for mark, mime := range map[string]string{
		"\x89PNG": "image/png", "\xff\xd8\xff": "image/jpeg", "GIF8": "image/gif",
		"BM": "image/bmp", "II*\x00": "image/tiff", "MM\x00*": "image/tiff",
	} {
		if bytes.HasPrefix(data, []byte(mark)) {
			return mime
		}
	}
	if strings.EqualFold(path.Ext(name), ".svg") {
		return "image/svg+xml"
	}
	return ""
}

const noChart = "\n\n[unsupported chart]\n\n"

var chartKinds = []string{
	"c:areaChart", "c:barChart", "c:bubbleChart", "c:doughnutChart", "c:lineChart",
	"c:pieChart", "c:radarChart", "c:scatterChart",
}

func (s *slide) chart(id string) (string, error) {
	part := s.rels.byID(id).target
	if !s.a.has(part) {
		return noChart, nil
	}
	data, err := s.a.read(part)
	if err != nil {
		return "", err
	}
	root, err := parseXML(s.j, data, true)
	if err != nil {
		return noChart, s.j.ctx.Err()
	}
	chart := root.child("c:chart")
	md := "\n\n### Chart"
	if rich := chart.path("c:title", "c:tx", "c:rich"); rich != nil {
		md += ": " + frameText(rich)
	}
	var plots []*xmlNode
	for _, p := range chart.child("c:plotArea").children(append([]string{
		"c:area3DChart", "c:bar3DChart", "c:line3DChart", "c:pie3DChart", "c:ofPieChart", "c:stockChart", "c:surfaceChart", "c:surface3DChart",
	}, chartKinds...)...) {
		if !slices.Contains(chartKinds, p.tag()) {
			return noChart, nil
		}
		plots = append(plots, p)
	}
	if len(plots) == 0 {
		return noChart, nil
	}

	var series []*xmlNode
	for _, p := range plots {
		sers := p.children("c:ser")
		slices.SortStableFunc(sers, func(a, b *xmlNode) int {
			x, _ := strconv.Atoi(a.child("c:order").attr("val"))
			y, _ := strconv.Atoi(b.child("c:order").attr("val"))
			return cmp.Compare(x, y)
		})
		series = append(series, sers...)
	}
	var cat *xmlNode
	count := 0
	for i, ser := range plots[0].children("c:ser") {
		c := ser.child("c:cat")
		if i == 0 {
			cat = c
		}
		if n := c.descendants("c:ptCount"); len(n) > 0 {
			count, _ = strconv.Atoi(n[0].attr("val"))
			break
		}
	}
	if count*(len(series)+1) > maxCells {
		return "", limitf("the chart has more than %d values", maxCells)
	}
	labels := points(cat)
	if l := cat.descendants("c:lvl"); len(l) > 0 {
		labels = points(l[0])
	}

	rows := make([][]string, count+1)
	rows[0] = []string{"Category"}
	for i := range count {
		rows[i+1] = []string{labels[i]}
	}
	for _, ser := range series {
		name := ""
		if n := ser.child("c:tx").descendants("c:v"); len(n) > 0 {
			name = n[0].allText()
		}
		rows[0] = append(rows[0], name)
		values := ser.child("c:val")
		if p := ser.parent.name; p == "scatterChart" || p == "bubbleChart" {
			values = ser.child("c:yVal")
		}
		vs := points(values)
		size := 0
		if n := values.descendants("c:ptCount"); len(n) > 0 {
			size, _ = strconv.Atoi(n[0].attr("val"))
		}
		for i := range count {
			cell := "None"
			if v, ok := vs[i]; ok && i < size {
				f, err := strconv.ParseFloat(strip(v), 64)
				if err != nil {
					return noChart, nil
				}
				cell = pyfmt.FloatRepr(f)
			}
			rows[i+1] = append(rows[i+1], cell)
		}
	}
	md += "\n\n"
	for i, r := range rows {
		if i > 0 {
			md += "\n"
		}
		md += "| " + strings.Join(r, " | ") + " |"
		if i == 0 {
			md += "\n|" + strings.Repeat("---|", len(r))
		}
	}
	return md, nil
}

// points are the values of the points below n, by index.
func points(n *xmlNode) map[int]string {
	out := map[int]string{}
	for _, p := range n.descendants("c:pt") {
		if i, err := strconv.Atoi(p.attr("idx")); err == nil {
			out[i] = p.child("c:v").allText()
		}
	}
	return out
}
