package markitdown

import (
	"archive/zip"
	"bytes"
	"context"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"

	"github.com/nkopylov/hindsight-go-port/internal/pyfmt"
)

const (
	// plainXML bounds the XML the plain text of one Office file is read from.
	plainXML      = 256 << 20
	plainXMLDepth = 1_000_000
)

var plainParts = sync.OnceValue(func() map[string]*regexp.Regexp {
	return map[string]*regexp.Regexp{
		".docx": regexp.MustCompile(`(?i)^word/(?:document|header\p{Nd}*|footer\p{Nd}*|footnotes|endnotes)\.xml$`),
		".pptx": regexp.MustCompile(`(?i)^ppt/slides/slide\p{Nd}+\.xml$`),
		".xlsx": regexp.MustCompile(`(?i)^(?:xl/sharedStrings\.xml|xl/worksheets/sheet\p{Nd}+\.xml)$`),
	}
})

var number = regexp.MustCompile(`[0-9]+`)

// OfficeText is the text of an Office file without its structure, for a file Convert fails on or
// finds nothing in; "" for a type it does not read.
func OfficeText(ctx context.Context, data []byte, ext string) (s string, err error) {
	defer func() {
		if r := recover(); r != nil {
			err = fmt.Errorf("the file is damaged (%v)", r)
		}
	}()
	if ext == ".xls" {
		return xlsText(ctx, data)
	}
	return ooxmlText(ctx, data, plainParts()[ext])
}

func ooxmlText(ctx context.Context, data []byte, parts *regexp.Regexp) (string, error) {
	if parts == nil {
		return "", nil
	}
	z, err := zip.NewReader(bytes.NewReader(data), int64(len(data)))
	if err != nil && !errors.Is(err, zip.ErrInsecurePath) {
		return "", err
	}
	type part struct {
		file *zip.File
		key  []int
	}
	var list []part
	for _, f := range z.File {
		if !parts.MatchString(strings.ReplaceAll(f.Name, `\`, "/")) {
			continue
		}
		p := part{file: f}
		for _, d := range number.FindAllString(f.Name, -1) {
			n, _ := strconv.Atoi(d)
			p.key = append(p.key, n)
		}
		list = append(list, p)
	}
	slices.SortStableFunc(list, func(a, b part) int { return slices.Compare(a.key, b.key) })
	var lines []string
	left := int64(plainXML)
	for _, p := range list {
		r, err := p.file.Open()
		if err != nil {
			return "", err
		}
		xmlData, err := io.ReadAll(io.LimitReader(r, left+1))
		_ = r.Close()
		if err != nil {
			return "", err
		}
		if left -= int64(len(xmlData)); left < 0 {
			return "", limitf("the XML of the file is larger than %d MB", plainXML>>20)
		}
		if lines, err = appendRuns(ctx, lines, xmlData); err != nil {
			return "", err
		}
	}
	return strings.Join(lines, "\n"), nil
}

// appendRuns adds the text runs of a part to lines, a paragraph, shared string or row per line.
func appendRuns(ctx context.Context, lines []string, data []byte) ([]string, error) {
	d, err := xmlDecoder(data)
	if err != nil {
		return nil, err
	}
	var line, run strings.Builder
	flush := func() {
		if line.Len() > 0 {
			lines = append(lines, line.String())
			line.Reset()
		}
	}
	depth, elements, inRun := 0, 0, false
	for n := 0; ; n++ {
		if n&4095 == 0 && ctx.Err() != nil {
			return nil, ctx.Err()
		}
		t, err := d.Token()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return nil, err
		}
		switch t := t.(type) {
		case xml.StartElement:
			if depth++; depth > plainXMLDepth {
				return nil, limitf("the XML document nests deeper than %d elements", plainXMLDepth)
			}
			elements++
			// The text of an element ends at its first child.
			if inRun {
				line.WriteString(run.String())
			}
			run.Reset()
			inRun = t.Name.Local == "t"
		case xml.CharData:
			if inRun {
				run.Write(t)
			}
		case xml.EndElement:
			depth--
			if inRun {
				line.WriteString(run.String())
			}
			inRun = false
			run.Reset()
			if l := t.Name.Local; l == "p" || l == "si" || l == "row" {
				flush()
			}
		}
	}
	if elements == 0 {
		return nil, errors.New("not well-formed XML: no element found")
	}
	flush()
	return lines, nil
}

type xlsCell struct {
	row, col int
	v        any
}

func eachXLSSheet(ctx context.Context, data []byte, f func(name string, cells []xlsCell) error) error {
	b, list, err := openXLS(&job{ctx: ctx}, data)
	if err != nil {
		return err
	}
	for _, s := range list {
		b.pos = s.at
		var cells []xlsCell
		if err := b.cells(func(row, col, _ int, v any) error {
			cells = append(cells, xlsCell{row, col, v})
			return nil
		}); err != nil {
			return err
		}
		if err := f(s.name, cells); err != nil {
			return err
		}
	}
	return nil
}

// XLSCells is how many cells the sheets of a legacy workbook span, empty ones included; 0 when it
// cannot be read.
func XLSCells(ctx context.Context, data []byte) (n int) {
	defer func() {
		if recover() != nil {
			n = 0
		}
	}()
	if eachXLSSheet(ctx, data, func(_ string, cells []xlsCell) error {
		rows, cols := 0, 0
		for _, c := range cells {
			rows, cols = max(rows, c.row+1), max(cols, c.col+1)
		}
		n += rows * cols
		return nil
	}) != nil {
		return 0
	}
	return n
}

func xlsText(ctx context.Context, data []byte) (string, error) {
	var lines []string
	err := eachXLSSheet(ctx, data, func(name string, cells []xlsCell) error {
		lines = append(lines, "## "+name)
		slices.SortStableFunc(cells, func(a, b xlsCell) int {
			if a.row != b.row {
				return a.row - b.row
			}
			return a.col - b.col
		})
		var row []string
		for i, c := range cells {
			// The last value of a cell counts.
			last := i+1 == len(cells)
			if last || cells[i+1].row != c.row || cells[i+1].col != c.col {
				if s := strip(xlsString(c.v)); s != "" {
					row = append(row, s)
				}
			}
			if len(row) > 0 && (last || cells[i+1].row != c.row) {
				lines = append(lines, "| "+strings.Join(row, " | ")+" |")
				row = row[:0]
			}
		}
		return nil
	})
	return strings.Join(lines, "\n"), err
}

// xlsString is str of the value xlrd gives a cell.
func xlsString(v any) string {
	switch v := v.(type) {
	case float64:
		return pyfmt.FloatRepr(v)
	case bool:
		if v {
			return "1"
		}
		return "0"
	case xlsError:
		return strconv.Itoa(int(v))
	case string:
		return v
	}
	return ""
}

// HTMLText is the text of a page, a line per piece, without scripts and styles.
func HTMLText(ctx context.Context, s string) (string, error) {
	root, err := parseHTML(ctx, s)
	if err != nil {
		return "", err
	}
	var out []string
	for n := root.after(root, true); n != nil; {
		hidden := n.kind == element && (n.name == "script" || n.name == "style")
		if n.kind == text || n.kind == otherText {
			if s := strip(n.text); s != "" {
				out = append(out, s)
			}
		}
		n = n.after(root, !hidden)
	}
	return strings.Join(out, "\n"), nil
}
