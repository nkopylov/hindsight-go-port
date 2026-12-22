package markitdown

import (
	"cmp"
	"container/heap"
	"math"
	"slices"
	"strings"
)

// The defaults of pdfminer's LAParams.
const (
	lineOverlap = 0.5
	charMargin  = 2.0
	lineMargin  = 0.5
	wordMargin  = 0.1
	boxesFlow   = 0.5
)

// layoutBoxes is how many text boxes of a page are put in reading order by grouping, which takes
// the square of their number; more are read from top to bottom.
const layoutBoxes = 2000

// layoutWork is how many steps the layout of a page may take, about a second of work.
const layoutWork = 200_000_000

// layoutNode is a line, a box of lines or a group of boxes.
type layoutNode struct {
	box
	id       int
	text     string
	children []*layoutNode
}

func newNode(id int, children ...*layoutNode) *layoutNode {
	n := &layoutNode{id: id, box: children[0].box, children: children}
	for _, c := range children {
		n.box = n.union(c.box)
	}
	return n
}

// layout is the text of the page as pdfminer's extract_text gives it, or the plain text of a page
// too complex for that.
func (p *pdfPage) layout() string {
	var out, blank strings.Builder
	var lines []*layoutNode
	for _, l := range p.textLines() {
		if l.width() <= 0 || l.height() <= 0 || strip(l.text) == "" {
			blank.WriteString(l.text + "\n")
			continue
		}
		l.id = len(lines)
		lines = append(lines, l)
	}
	left := layoutWork
	boxes := p.textBoxes(lines, &left)
	p.order(boxes, &left)
	if left <= 0 {
		return p.plain() + "\f"
	}
	for _, b := range boxes {
		slices.SortStableFunc(b.children, func(a, b *layoutNode) int { return cmp.Compare(b.y1, a.y1) })
		for _, l := range b.children {
			out.WriteString(l.text + "\n")
		}
		out.WriteString("\n")
	}
	return out.String() + blank.String() + "\f"
}

func (p *pdfPage) textLines() []*layoutNode {
	var out []*layoutNode
	var line *layoutNode
	var text strings.Builder
	var last glyph
	add := func(g glyph) {
		if line == nil {
			line = &layoutNode{box: g.box}
		} else if last.x1 < g.x0-wordMargin*max(g.width(), g.height()) {
			text.WriteString(" ")
		}
		text.WriteString(g.text)
		line.box = line.union(g.box)
		last = g
	}
	flush := func() {
		line.text = text.String()
		out = append(out, line)
		line = nil
		text.Reset()
	}
	for i, g := range p.glyphs {
		if i > 0 && !sameLine(p.glyphs[i-1].box, g.box) {
			flush()
		}
		add(g)
	}
	if line != nil {
		flush()
	}
	return out
}

func sameLine(a, b box) bool {
	if b.y0 > a.y1 || a.y0 > b.y1 {
		return false
	}
	overlap := min(math.Abs(a.y0-b.y1), math.Abs(a.y1-b.y0))
	distance := 0.0
	if b.x0 > a.x1 || a.x0 > b.x1 {
		distance = min(math.Abs(a.x0-b.x1), math.Abs(a.x1-b.x0))
	}
	return min(a.height(), b.height())*lineOverlap < overlap && distance < max(a.width(), b.width())*charMargin
}

func (p *pdfPage) textBoxes(lines []*layoutNode, left *int) []*layoutNode {
	pl := p.plane(left)
	for _, l := range lines {
		pl.add(l)
	}
	boxOf := make([]*[]*layoutNode, len(lines))
	for _, l := range lines {
		if *left <= 0 {
			return nil
		}
		d := lineMargin * l.height()
		members := []*layoutNode{l}
		near := func(a, b float64) bool { return math.Abs(a-b) <= d }
		pl.find(box{l.x0, l.y0 - d, l.x1, l.y1 + d}, func(o *layoutNode) bool {
			if near(o.height(), l.height()) && (near(o.x0, l.x0) || near(o.x1, l.x1) || near((o.x0+o.x1)/2, (l.x0+l.x1)/2)) {
				members = append(members, o)
				if b := boxOf[o.id]; b != nil {
					members = append(members, *b...)
					boxOf[o.id] = nil
				}
			}
			return true
		})
		*left -= 10 * len(members)
		seen := map[int]bool{}
		joined := slices.DeleteFunc(members, func(o *layoutNode) bool {
			again := seen[o.id]
			seen[o.id] = true
			return again
		})
		for _, o := range joined {
			boxOf[o.id] = &joined
		}
	}
	var out []*layoutNode
	done := map[*[]*layoutNode]bool{}
	for _, l := range lines {
		if b := boxOf[l.id]; b != nil && !done[b] {
			done[b] = true
			out = append(out, newNode(len(out), *b...))
		}
	}
	return out
}

type boxPair struct {
	checked  bool
	distance float64
	a, b     *layoutNode
}

type pairHeap []boxPair

func (h pairHeap) Len() int      { return len(h) }
func (h pairHeap) Swap(i, j int) { h[i], h[j] = h[j], h[i] }
func (h pairHeap) Less(i, j int) bool {
	a, b := h[i], h[j]
	if a.checked != b.checked {
		return b.checked
	}
	return cmp.Or(cmp.Compare(a.distance, b.distance), cmp.Compare(a.a.id, b.a.id), cmp.Compare(a.b.id, b.b.id)) < 0
}
func (h *pairHeap) Push(x any) { *h = append(*h, x.(boxPair)) }
func (h *pairHeap) Pop() any {
	last := len(*h) - 1
	x := (*h)[last]
	*h = (*h)[:last]
	return x
}

func newPair(a, b *layoutNode) boxPair {
	u := a.union(b.box)
	return boxPair{false, u.width()*u.height() - a.width()*a.height() - b.width()*b.height(), a, b}
}

// order sorts the boxes for reading: the nearest two are grouped again and again, and each group
// is read from its upper left.
func (p *pdfPage) order(boxes []*layoutNode, left *int) {
	if len(boxes) < 2 {
		return
	}
	if len(boxes) > layoutBoxes {
		slices.SortStableFunc(boxes, func(a, b *layoutNode) int {
			return cmp.Or(cmp.Compare(b.y0, a.y0), cmp.Compare(a.x0, b.x0))
		})
		return
	}
	pairs := make(pairHeap, 0, len(boxes)*(len(boxes)-1)/2)
	pl := p.plane(left)
	alive := map[int]*layoutNode{}
	for i, a := range boxes {
		pl.add(a)
		alive[a.id] = a
		for _, b := range boxes[i+1:] {
			pairs = append(pairs, newPair(a, b))
		}
	}
	heap.Init(&pairs)
	next := len(boxes)
	var root *layoutNode
	for len(pairs) > 0 {
		if *left <= 0 {
			return
		}
		pair := heap.Pop(&pairs).(boxPair)
		if alive[pair.a.id] == nil || alive[pair.b.id] == nil {
			continue
		}
		if !pair.checked {
			between := false
			pl.find(pair.a.union(pair.b.box), func(o *layoutNode) bool {
				between = o != pair.a && o != pair.b
				return !between
			})
			if between {
				pair.checked = true
				heap.Push(&pairs, pair)
				continue
			}
		}
		root = newNode(next, pair.a, pair.b)
		next++
		pl.remove(pair.a)
		pl.remove(pair.b)
		delete(alive, pair.a.id)
		delete(alive, pair.b.id)
		for _, o := range alive {
			heap.Push(&pairs, newPair(root, o))
		}
		pl.add(root)
		alive[root.id] = root
	}
	place := 0
	var walk func(n *layoutNode)
	walk = func(n *layoutNode) {
		if n.id < len(boxes) {
			boxes[place] = n
			place++
			return
		}
		key := func(n *layoutNode) float64 { return (1-boxesFlow)*n.x0 - (1+boxesFlow)*(n.y0+n.y1) }
		slices.SortStableFunc(n.children, func(a, b *layoutNode) int { return cmp.Compare(key(a), key(b)) })
		for _, c := range n.children {
			walk(c)
		}
	}
	walk(root)
}

// plane finds the nodes of an area in the order of pdfminer's grid.
type plane struct {
	width, height, cell float64
	cells               map[[2]int][]*layoutNode
	left                *int
}

func (p *pdfPage) plane(left *int) *plane {
	return &plane{p.width, p.height, max(50, p.width/200, p.height/200), map[[2]int][]*layoutNode{}, left}
}

func (p *plane) each(b box, visit func(cell [2]int) bool) {
	if b.x1 <= 0 || p.width <= b.x0 || b.y1 <= 0 || p.height <= b.y0 {
		return
	}
	at := func(v, upper float64) int { return int(min(max(v, 0), upper) / p.cell) }
	for y := at(b.y0, p.height); y <= at(b.y1, p.height); y++ {
		for x := at(b.x0, p.width); x <= at(b.x1, p.width); x++ {
			if *p.left--; *p.left <= 0 || !visit([2]int{y, x}) {
				return
			}
		}
	}
}

func (p *plane) add(n *layoutNode) {
	p.each(n.box, func(c [2]int) bool {
		p.cells[c] = append(p.cells[c], n)
		return true
	})
}

func (p *plane) remove(n *layoutNode) {
	p.each(n.box, func(c [2]int) bool {
		p.cells[c] = slices.DeleteFunc(p.cells[c], func(o *layoutNode) bool { return o == n })
		return true
	})
}

func (p *plane) find(b box, visit func(*layoutNode) bool) {
	seen := map[*layoutNode]bool{}
	p.each(b, func(c [2]int) bool {
		*p.left -= len(p.cells[c])
		for _, n := range p.cells[c] {
			if seen[n] || n.x1 <= b.x0 || b.x1 <= n.x0 || n.y1 <= b.y0 || b.y1 <= n.y0 {
				continue
			}
			seen[n] = true
			if !visit(n) {
				return false
			}
		}
		return true
	})
}
