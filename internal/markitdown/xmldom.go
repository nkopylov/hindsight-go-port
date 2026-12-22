package markitdown

import (
	"bytes"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"slices"
	"strings"
	"unicode/utf8"

	"golang.org/x/text/encoding/htmlindex"
)

const (
	maxXMLDepth = 2000
	maxXMLNodes = 4_000_000
)

type xmlAttr struct{ prefix, name, ns, value string }

// xmlNode is an element of an XML document, or a text when its name is empty.
type xmlNode struct {
	prefix, name, ns string
	attrs            []xmlAttr
	parent           *xmlNode
	kids             []*xmlNode
	text             string
}

// tag is the name as the document writes it.
func (n *xmlNode) tag() string {
	if n.prefix != "" {
		return n.prefix + ":" + n.name
	}
	return n.name
}

// attr is an attribute by its local name.
func (n *xmlNode) attr(name string) string {
	v, _ := n.lookup(name)
	return v
}

func (n *xmlNode) lookup(name string) (string, bool) {
	if n == nil {
		return "", false
	}
	for _, a := range n.attrs {
		if a.name == name {
			return a.value, true
		}
	}
	return "", false
}

// child is the first child element with one of the tags, written with the usual prefixes.
func (n *xmlNode) child(tags ...string) *xmlNode {
	if n != nil {
		for _, c := range n.kids {
			if c.name != "" && slices.Contains(tags, c.tag()) {
				return c
			}
		}
	}
	return nil
}

func (n *xmlNode) children(tags ...string) []*xmlNode {
	var out []*xmlNode
	if n != nil {
		for _, c := range n.kids {
			if c.name != "" && slices.Contains(tags, c.tag()) {
				out = append(out, c)
			}
		}
	}
	return out
}

// path follows first children.
func (n *xmlNode) path(tags ...string) *xmlNode {
	for _, t := range tags {
		n = n.child(t)
	}
	return n
}

// all calls f for every element below n, in document order.
func (n *xmlNode) all(f func(*xmlNode)) {
	if n == nil {
		return
	}
	for _, c := range n.kids {
		if c.name != "" {
			f(c)
			c.all(f)
		}
	}
}

func (n *xmlNode) descendants(tags ...string) []*xmlNode {
	var out []*xmlNode
	n.all(func(c *xmlNode) {
		if slices.Contains(tags, c.tag()) {
			out = append(out, c)
		}
	})
	return out
}

// allText is the text of n and everything below it.
func (n *xmlNode) allText() string {
	var b strings.Builder
	var walk func(*xmlNode)
	walk = func(n *xmlNode) {
		b.WriteString(n.text)
		for _, c := range n.kids {
			walk(c)
		}
	}
	if n != nil {
		walk(n)
	}
	return b.String()
}

func xmlDecoder(data []byte) (*xml.Decoder, error) {
	for _, b := range boms[1:] {
		if rest, ok := bytes.CutPrefix(data, b.mark); ok {
			s, ok := decodeWith(b.enc, rest)
			if !ok {
				return nil, errors.New("not well-formed XML")
			}
			data = []byte(s)
			break
		}
	}
	d := xml.NewDecoder(bytes.NewReader(bytes.TrimPrefix(data, boms[0].mark)))
	d.CharsetReader = func(label string, r io.Reader) (io.Reader, error) {
		if utf8.Valid(data) {
			return r, nil
		}
		e, err := htmlindex.Get(label)
		if err != nil {
			return nil, err
		}
		return e.NewDecoder().Reader(r), nil
	}
	return d, nil
}

// known prefixes the office formats are read by, whatever prefix a file declares.
var officeSpaces = map[string]string{
	"http://schemas.openxmlformats.org/wordprocessingml/2006/main":           "w",
	"http://purl.oclc.org/ooxml/wordprocessingml/main":                       "w",
	"http://schemas.openxmlformats.org/officeDocument/2006/relationships":    "r",
	"http://purl.oclc.org/ooxml/officeDocument/relationships":                "r",
	"http://schemas.openxmlformats.org/drawingml/2006/wordprocessingDrawing": "wp",
	"http://purl.oclc.org/ooxml/drawingml/wordprocessingDrawing":             "wp",
	"http://schemas.openxmlformats.org/drawingml/2006/main":                  "a",
	"http://purl.oclc.org/ooxml/drawingml/main":                              "a",
	"http://schemas.openxmlformats.org/drawingml/2006/picture":               "pic",
	"http://purl.oclc.org/ooxml/drawingml/picture":                           "pic",
	"http://schemas.openxmlformats.org/drawingml/2006/chart":                 "c",
	"http://schemas.openxmlformats.org/presentationml/2006/main":             "p",
	"http://schemas.openxmlformats.org/spreadsheetml/2006/main":              "s",
	"http://schemas.openxmlformats.org/drawingml/2006/spreadsheetDrawing":    "xdr",
	"http://schemas.openxmlformats.org/officeDocument/2006/math":             "m",
	"http://schemas.openxmlformats.org/package/2006/content-types":           "",
	"http://schemas.openxmlformats.org/package/2006/relationships":           "",
	"http://schemas.openxmlformats.org/markup-compatibility/2006":            "mc",
	"http://schemas.microsoft.com/office/word/2010/wordml":                   "w14",
	"http://schemas.microsoft.com/office/drawing/2016/SVG/main":              "asvg",
	"urn:schemas-microsoft-com:vml":                                          "v",
	"urn:schemas-microsoft-com:office:word":                                  "w10",
	"urn:schemas-microsoft-com:office:office":                                "o",
}

// parseXML reads a document. With office set, elements and attributes get the usual prefix of
// their namespace.
func parseXML(j *job, data []byte, office bool) (*xmlNode, error) {
	d, err := xmlDecoder(data)
	if err != nil {
		return nil, err
	}
	doc := &xmlNode{}
	cur := doc
	spaces := []map[string]string{{"xml": "http://www.w3.org/XML/1998/namespace"}}
	lookup := func(prefix string) string {
		for i := len(spaces) - 1; i >= 0; i-- {
			if ns, ok := spaces[i][prefix]; ok {
				return ns
			}
		}
		return ""
	}
	for nodes := 0; ; nodes++ {
		if nodes&4095 == 0 && j.ctx.Err() != nil {
			return nil, j.ctx.Err()
		}
		if nodes > maxXMLNodes {
			return nil, limitf("the XML document has more than %d nodes", maxXMLNodes)
		}
		t, err := d.RawToken()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return nil, fmt.Errorf("not well-formed XML: %w", err)
		}
		switch t := t.(type) {
		case xml.StartElement:
			if len(spaces) > maxXMLDepth {
				return nil, limitf("the XML document nests deeper than %d elements", maxXMLDepth)
			}
			if cur == doc && len(doc.kids) > 0 {
				return nil, errors.New("not well-formed XML: junk after document element")
			}
			var decl map[string]string
			for _, a := range t.Attr {
				if a.Name.Space == "xmlns" || a.Name.Space == "" && a.Name.Local == "xmlns" {
					if decl == nil {
						decl = map[string]string{}
					}
					if a.Name.Space == "" {
						decl[""] = a.Value
					} else {
						decl[a.Name.Local] = a.Value
					}
				}
			}
			spaces = append(spaces, decl)
			n := &xmlNode{prefix: t.Name.Space, name: t.Name.Local, ns: lookup(t.Name.Space), parent: cur}
			if office {
				if p, ok := officeSpaces[n.ns]; ok {
					n.prefix = p
				}
			}
			for _, a := range t.Attr {
				x := xmlAttr{prefix: a.Name.Space, name: a.Name.Local, value: a.Value}
				if x.prefix != "" {
					x.ns = lookup(x.prefix)
				}
				if office {
					if p, ok := officeSpaces[x.ns]; ok {
						x.prefix = p
					}
				}
				n.attrs = append(n.attrs, x)
			}
			cur.kids = append(cur.kids, n)
			cur = n
		case xml.EndElement:
			if cur == doc || cur.name != t.Name.Local {
				return nil, errors.New("not well-formed XML: mismatched tag")
			}
			cur = cur.parent
			spaces = spaces[:len(spaces)-1]
		case xml.CharData:
			if cur == doc {
				if strings.TrimSpace(string(t)) != "" {
					return nil, errors.New("not well-formed XML: text outside of the document element")
				}
				continue
			}
			if k := len(cur.kids); k > 0 && cur.kids[k-1].name == "" {
				cur.kids[k-1].text += string(t)
			} else {
				cur.kids = append(cur.kids, &xmlNode{text: string(t), parent: cur})
			}
		}
	}
	if cur != doc || len(doc.kids) == 0 {
		return nil, errors.New("not well-formed XML: no element found")
	}
	return doc.kids[0], nil
}
