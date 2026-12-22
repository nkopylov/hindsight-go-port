package markitdown

import (
	"cmp"
	"math"
	"slices"
	"strings"
	"unicode/utf8"
)

// wordGap is pdfplumber's x_tolerance and y_tolerance.
const wordGap = 3

// pdfWord is a run of glyphs; top counts from the upper edge of the page.
type pdfWord struct {
	text    string
	x0, x1  float64
	top     float64
	upright bool
}

// clusterStarts is the lowest value of each group of values that follow each other within the gap.
func clusterStarts[T any](items []T, key func(T) float64) []float64 {
	values := make([]float64, len(items))
	for i, it := range items {
		values[i] = key(it)
	}
	slices.Sort(values)
	var starts []float64
	for i, v := range values {
		if i == 0 || v > values[i-1]+wordGap {
			starts = append(starts, v)
		}
	}
	return starts
}

func clusterOf(starts []float64, v float64) int {
	i, found := slices.BinarySearch(starts, v)
	if !found {
		i--
	}
	return i
}

// words is pdfplumber's extract_words, but a gap of a sixth of the font size parts words too:
// PDFium drops the spaces at the end of a text object.
func (p *pdfPage) words(keepBlank bool) []pdfWord {
	var out []pdfWord
	top := func(g glyph) float64 { return p.height - g.y1 }
	for rest := p.glyphs; len(rest) > 0; {
		n := slices.IndexFunc(rest, func(g glyph) bool { return g.upright != rest[0].upright })
		if n < 0 {
			n = len(rest)
		}
		run := rest[:n]
		rest = rest[n:]
		across, start := top, func(g glyph) float64 { return g.x0 }
		end := func(g glyph) float64 { return g.x1 }
		if !run[0].upright {
			across, start = start, top
			end = func(g glyph) float64 { return p.height - g.y0 }
		}
		starts := clusterStarts(run, across)
		lines := make([][]glyph, len(starts))
		for _, g := range run {
			c := clusterOf(starts, across(g))
			lines[c] = append(lines[c], g)
		}
		for _, line := range lines {
			slices.SortStableFunc(line, func(a, b glyph) int {
				return cmp.Or(cmp.Compare(start(a), start(b)), cmp.Compare(end(a), end(b)))
			})
			var text strings.Builder
			var bounds box
			var last glyph
			flush := func() {
				if text.Len() > 0 {
					out = append(out, pdfWord{text.String(), bounds.x0, bounds.x1, p.height - bounds.y1, last.upright})
					text.Reset()
				}
			}
			for _, g := range line {
				if !keepBlank && strip(g.text) == "" {
					flush()
					continue
				}
				if text.Len() > 0 && start(g)-end(last) >= last.size()/6 && start(g)-end(last) <= wordGap {
					if keepBlank {
						text.WriteString(" ")
					} else {
						flush()
					}
				}
				if text.Len() > 0 && (start(g) < start(last) || start(g) > end(last)+wordGap || math.Abs(across(g)-across(last)) > wordGap) {
					flush()
				}
				if text.Len() == 0 {
					bounds = g.box
				}
				text.WriteString(g.text)
				bounds, last = bounds.union(g.box), g
			}
			flush()
		}
	}
	return out
}

// plain is pdfplumber's extract_text.
func (p *pdfPage) plain() string {
	words := p.words(false)
	starts := clusterStarts(words, func(w pdfWord) float64 { return w.top })
	var out strings.Builder
	last := 0
	for i, w := range words {
		line := clusterOf(starts, w.top)
		if i > 0 && line == last {
			out.WriteString(" ")
		} else if i > 0 {
			out.WriteString("\n")
		}
		out.WriteString(w.text)
		last = line
	}
	return out.String()
}

func joinWords(words []pdfWord) string {
	texts := make([]string, len(words))
	for i, w := range words {
		texts[i] = w.text
	}
	return strings.Join(texts, " ")
}

type formRow struct {
	words  []pdfWord
	text   string
	groups []float64
	prose  bool
	table  bool
}

// form is the page as tables and lines when enough of its rows line up in columns.
func (p *pdfPage) form() (string, bool, error) {
	byTop := map[float64][]pdfWord{}
	for _, w := range p.words(true) {
		k := math.RoundToEven(w.top/5) * 5
		byTop[k] = append(byTop[k], w)
	}
	keys := make([]float64, 0, len(byTop))
	for k := range byTop {
		keys = append(keys, k)
	}
	slices.Sort(keys)

	var rows []formRow
	var starts []float64
	for _, k := range keys {
		words := byTop[k]
		slices.SortStableFunc(words, func(a, b pdfWord) int { return cmp.Compare(a.x0, b.x0) })
		r := formRow{words: words, text: joinWords(words)}
		for _, w := range words {
			if len(r.groups) == 0 || w.x0-r.groups[len(r.groups)-1] > 50 {
				r.groups = append(r.groups, w.x0)
			}
		}
		r.prose = words[len(words)-1].x1-words[0].x0 > p.width*0.55 && utf8.RuneCountInString(r.text) > 60
		if len(r.groups) >= 3 && !r.prose {
			starts = append(starts, r.groups...)
		}
		rows = append(rows, r)
	}
	columns := p.formColumns(starts)
	if columns == nil {
		return "", false, nil
	}

	inTables := 0
	for i := range rows {
		r := &rows[i]
		if r.prose || partialNumber.MatchString(strip(r.words[0].text)) {
			continue
		}
		used := map[int]bool{}
		for _, w := range r.words {
			if c := slices.IndexFunc(columns, func(x float64) bool { return math.Abs(w.x0-x) < 40 }); c >= 0 {
				used[c] = true
			}
		}
		if r.table = len(used) >= 2; r.table {
			inTables++
		}
	}
	if float64(inTables)/float64(len(rows)) < 0.2 {
		return "", false, nil
	}

	var lines []string
	size := 0
	for i := 0; i < len(rows); i++ {
		if !rows[i].table {
			lines = append(lines, rows[i].text)
			size += len(rows[i].text)
			continue
		}
		end := i
		for end < len(rows) && rows[end].table {
			end++
		}
		cells := make([][]string, 0, end-i)
		widths := slices.Repeat([]int{3}, len(columns))
		for _, r := range rows[i:end] {
			row := r.cells(columns)
			for c, s := range row {
				widths[c] = max(widths[c], utf8.RuneCountInString(s))
			}
			cells = append(cells, row)
		}
		rowSize := 3*len(columns) + 1
		for _, w := range widths {
			rowSize += w
		}
		if size += rowSize * (len(cells) + 1); size > pdfOutputChars {
			return "", false, limitf("PDF output character limit exceeded")
		}
		rule := make([]string, len(columns))
		for c, w := range widths {
			rule[c] = strings.Repeat("-", w)
		}
		for _, row := range slices.Insert(cells, 1, rule) {
			for c, s := range row {
				row[c] = s + strings.Repeat(" ", widths[c]-utf8.RuneCountInString(s))
			}
			lines = append(lines, "| "+strings.Join(row, " | ")+" |")
		}
		i = end - 1
	}
	return strings.Join(lines, "\n"), true, nil
}

// formColumns is where the columns of the page start, nil when it has none that look like a form.
func (p *pdfPage) formColumns(starts []float64) []float64 {
	slices.Sort(starts)
	var gaps []float64
	for i := 1; i < len(starts); i++ {
		if gap := starts[i] - starts[i-1]; gap > 5 {
			gaps = append(gaps, gap)
		}
	}
	tolerance := 35.0
	if len(gaps) >= 3 {
		slices.Sort(gaps)
		tolerance = max(25, min(50, gaps[int(float64(len(gaps))*0.70)]))
	}
	var columns []float64
	for _, x := range starts {
		if len(columns) == 0 || x-columns[len(columns)-1] > tolerance {
			columns = append(columns, x)
		}
	}
	if len(columns) < 2 {
		return nil
	}
	n, width := float64(len(columns)), columns[len(columns)-1]-columns[0]
	if width/n < 30 || n/(width/72) > 10 || len(columns) > max(15, int(20*(p.width/612))) {
		return nil
	}
	return columns
}

func (r formRow) cells(columns []float64) []string {
	out := make([]string, len(columns))
	for _, w := range r.words {
		c := slices.IndexFunc(columns[1:], func(next float64) bool { return w.x0 < next-20 })
		if c < 0 {
			c = len(columns) - 1
		}
		if out[c] != "" {
			out[c] += " "
		}
		out[c] += w.text
	}
	return out
}
