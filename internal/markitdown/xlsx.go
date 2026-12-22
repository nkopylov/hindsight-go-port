package markitdown

import (
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"math"
	"math/big"
	"path"
	"regexp"
	"strconv"
	"strings"
	"time"
)

type relation struct {
	id, kind string
	raw      string
	target   string // the part it names, or the address of an external one
}

type relations []relation

func (r relations) byID(id string) relation {
	for _, x := range r {
		if x.id == id {
			return x
		}
	}
	return relation{}
}

// byKind is the target of the first relation of that kind whose part exists.
func (r relations) byKind(a *archive, kind, fallback string) string {
	for _, x := range r {
		if path.Base(x.kind) == kind && a.has(x.target) {
			return x.target
		}
	}
	return fallback
}

// relationships lists what a package part refers to.
func (j *job) relationships(a *archive, part string) (relations, error) {
	dir, name := path.Split(part)
	if !a.has(dir + "_rels/" + name + ".rels") {
		return nil, nil
	}
	data, err := a.read(dir + "_rels/" + name + ".rels")
	if err != nil {
		return nil, err
	}
	root, err := parseXML(j, data, true)
	if err != nil {
		return nil, err
	}
	var out relations
	for _, r := range root.children("Relationship") {
		x := relation{id: r.attr("Id"), kind: r.attr("Type"), raw: r.attr("Target"), target: r.attr("Target")}
		switch {
		case r.attr("TargetMode") == "External":
		case strings.HasPrefix(x.raw, "/"):
			x.target = path.Clean(x.raw)[1:]
		default:
			x.target = path.Join(dir, x.raw)
		}
		out = append(out, x)
	}
	return out, nil
}

// workbook is what the cells of an XLSX sheet refer to.
type workbook struct {
	strings     []string
	dates, long map[int]bool // the styles of dates, and of those the durations
	from1904    bool
}

func convertXLSX(j *job, f file) (string, error) {
	a, err := j.openArchive(f.data)
	if err != nil {
		return "", err
	}
	defer a.close()
	rels, err := j.relationships(a, "")
	if err != nil {
		return "", err
	}
	part := rels.byKind(a, "officeDocument", "xl/workbook.xml")
	data, err := a.read(part)
	if err != nil {
		return "", err
	}
	root, err := parseXML(j, data, true)
	if err != nil {
		return "", err
	}
	if rels, err = j.relationships(a, part); err != nil {
		return "", err
	}
	wb := &workbook{dates: map[int]bool{}, long: map[int]bool{}}
	switch root.child("s:workbookPr").attr("date1904") {
	case "1", "true":
		wb.from1904 = true
	}
	if p := rels.byKind(a, "sharedStrings", ""); p != "" {
		if err := j.sharedStrings(a, p, wb); err != nil {
			return "", err
		}
	}
	if p := rels.byKind(a, "styles", ""); p != "" {
		if err := j.dateStyles(a, p, wb); err != nil {
			return "", err
		}
	}
	var names []string
	var sheets [][][]any
	for _, s := range root.child("s:sheets").children("s:sheet") {
		rel := rels.byID(s.attr("id"))
		if !a.has(rel.target) || strings.Contains(rel.kind, "chartsheet") {
			continue
		}
		data, err := a.read(rel.target)
		if err != nil {
			return "", err
		}
		rows, err := j.sheetRows(data, wb)
		if err == nil {
			rows, err = trimSheet(rows)
		}
		if err != nil {
			return "", fmt.Errorf("sheet %s: %w", s.attr("name"), err)
		}
		names = append(names, s.attr("name"))
		sheets = append(sheets, rows)
	}
	return j.sheetsMarkdown(names, sheets)
}

func (j *job) sharedStrings(a *archive, part string, wb *workbook) error {
	data, err := a.read(part)
	if err != nil {
		return err
	}
	root, err := parseXML(j, data, true)
	if err != nil {
		return err
	}
	for _, si := range root.children("s:si") {
		var b strings.Builder
		b.WriteString(si.child("s:t").allText())
		for _, r := range si.children("s:r") {
			b.WriteString(r.child("s:t").allText())
		}
		wb.strings = append(wb.strings, strings.ReplaceAll(b.String(), "x005F_", ""))
	}
	return nil
}

var (
	formatNoise   = regexp.MustCompile(`"[^"\n]*"|\[[^\]]*\]`)
	elapsedFormat = regexp.MustCompile(`(?i)\[(hh?|mm?|ss?)\]`)
	keptBracket   = regexp.MustCompile(`^\[(hh?|mm?|ss?)\]`)
)

func isDateFormat(f string) bool {
	f, _, _ = strings.Cut(f, ";")
	f = formatNoise.ReplaceAllStringFunc(f, func(s string) string {
		if keptBracket.MatchString(s) {
			return s
		}
		return ""
	})
	for i := range len(f) {
		if strings.IndexByte("dmhysDMHYS", f[i]) >= 0 && (i == 0 || f[i-1] != '_' && f[i-1] != '\\') {
			return true
		}
	}
	return false
}

func (j *job) dateStyles(a *archive, part string, wb *workbook) error {
	data, err := a.read(part)
	if err != nil {
		return err
	}
	root, err := parseXML(j, data, true)
	if err != nil {
		return err
	}
	custom := map[string]string{}
	for _, n := range root.child("s:numFmts").children("s:numFmt") {
		custom[n.attr("numFmtId")] = n.attr("formatCode")
	}
	for i, x := range root.child("s:cellXfs").children("s:xf") {
		id := x.attr("numFmtId")
		if f, ok := custom[id]; ok {
			wb.dates[i] = isDateFormat(f)
			first, _, _ := strings.Cut(f, ";")
			wb.long[i] = elapsedFormat.MatchString(first)
			continue
		}
		n, _ := strconv.Atoi(id)
		wb.dates[i] = n >= 14 && n <= 22 || n >= 45 && n <= 47
		wb.long[i] = n == 46
	}
	return nil
}

// sheetRows reads the cells of a sheet as they come; a tree of a large sheet would not fit in memory.
func (j *job) sheetRows(data []byte, wb *workbook) ([][]any, error) {
	d, err := xmlDecoder(data)
	if err != nil {
		return nil, err
	}
	var rows [][]any
	var row []any
	var c struct{ kind, style, value, inline string }
	var text *string
	rowNo, col, cells, phonetic := 0, 0, 0, 0
	for n := 0; ; n++ {
		if n&4095 == 0 && j.ctx.Err() != nil {
			return nil, j.ctx.Err()
		}
		t, err := d.RawToken()
		if errors.Is(err, io.EOF) {
			return rows, nil
		}
		if err != nil {
			return nil, fmt.Errorf("not well-formed XML: %w", err)
		}
		switch t := t.(type) {
		case xml.StartElement:
			switch t.Name.Local {
			case "row":
				rowNo++
				if r := xmlAttrOf(t, "r"); r != "" {
					v, err := strconv.ParseFloat(r, 64)
					if err != nil || v != math.Trunc(v) || v < 1 || v > 1<<20 {
						return nil, fmt.Errorf("%s is not a valid row number", r)
					}
					rowNo = int(v)
				}
				col, row = 0, nil
			case "c":
				c.kind, c.style, c.value, c.inline = xmlAttrOf(t, "t"), xmlAttrOf(t, "s"), "", ""
				col++
				if r := xmlAttrOf(t, "r"); r != "" {
					if col = columnOf(r); col == 0 {
						return nil, fmt.Errorf("%s is not a valid cell reference", r)
					}
				}
			case "v":
				text = &c.value
			case "t":
				if phonetic == 0 {
					text = &c.inline
				}
			case "rPh":
				phonetic++
			}
		case xml.CharData:
			if text != nil {
				*text += string(t)
			}
		case xml.EndElement:
			switch t.Name.Local {
			case "v", "t":
				text = nil
			case "rPh":
				phonetic--
			case "c":
				v, err := wb.cell(c.kind, c.style, c.value, c.inline)
				if err != nil {
					return nil, err
				}
				if v == nil {
					continue
				}
				if cells += max(1, col-len(row)); cells > maxCells {
					return nil, limitf("the sheet has more than %d cells", maxCells)
				}
				for len(row) < col {
					row = append(row, nil)
				}
				row[col-1] = v
			case "row":
				if len(row) == 0 || rowNo <= len(rows) {
					continue
				}
				for len(rows) < rowNo {
					rows = append(rows, nil)
				}
				rows[rowNo-1] = row
			}
		}
	}
}

func xmlAttrOf(t xml.StartElement, name string) string {
	for _, a := range t.Attr {
		if a.Name.Local == name && a.Name.Space == "" {
			return a.Value
		}
	}
	return ""
}

// columnOf is the column of a reference such as AB12, 0 when it is none.
func columnOf(ref string) int {
	n := 0
	for i := range len(ref) {
		if ref[i] == '$' {
			continue
		}
		if !isAlpha(ref[i]) {
			break
		}
		if n = n*26 + int(ref[i]|0x20-'a') + 1; n > 18278 {
			return 0
		}
	}
	return n
}

func (wb *workbook) cell(kind, style, value, inline string) (any, error) {
	if kind == "inlineStr" {
		if inline == "" {
			return nil, nil
		}
		return inline, nil
	}
	if value == "" {
		return nil, nil
	}
	switch kind {
	case "", "n":
		v, err := parseNumber(value)
		if err != nil {
			return nil, err
		}
		s, _ := strconv.Atoi(style)
		if wb.dates[s] {
			return wb.date(v, wb.long[s]), nil
		}
		if f, ok := v.(float64); ok {
			return wholeNumber(f), nil
		}
		return v, nil
	case "s":
		i, err := strconv.Atoi(strings.TrimSpace(value))
		if err != nil || i < 0 || i >= len(wb.strings) {
			return nil, errors.New("list index out of range")
		}
		return wb.strings[i], nil
	case "b":
		n, err := strconv.Atoi(strings.TrimSpace(value))
		return n != 0, err
	case "e":
		return notANumber{}, nil
	case "d":
		return isoValue(value)
	}
	return value, nil
}

func parseNumber(s string) (any, error) {
	s = strip(s)
	if !strings.ContainsAny(s, ".Ee") {
		if n, ok := new(big.Int).SetString(s, 10); ok {
			if n.IsInt64() {
				return n.Int64(), nil
			}
			return n, nil
		}
	}
	f, err := strconv.ParseFloat(s, 64)
	if err != nil {
		return nil, fmt.Errorf("could not convert string to float: '%s'", s)
	}
	return f, nil
}

// wholeNumber is a float as an integer when it is one.
func wholeNumber(f float64) any {
	if f != math.Trunc(f) || math.IsInf(f, 0) {
		return f
	}
	if math.Abs(f) < 1<<62 {
		return int64(f)
	}
	n, _ := big.NewFloat(f).Int(nil)
	return n
}

var (
	epoch1900 = time.Date(1899, 12, 30, 0, 0, 0, 0, time.UTC)
	epoch1904 = time.Date(1904, 1, 1, 0, 0, 0, 0, time.UTC)
)

// date is a serial number as a date, as a time below one day, or as a duration.
func (wb *workbook) date(v any, long bool) any {
	var f float64
	switch v := v.(type) {
	case int64:
		f = float64(v)
	case float64:
		f = v
	default:
		return notANumber{}
	}
	if math.Abs(f) > 3_000_000 {
		return notANumber{}
	}
	day := math.Floor(f)
	ms := time.Duration(math.RoundToEven((f-day)*86_400_000)) * time.Millisecond
	if long {
		if math.Abs(f) > 100_000 {
			return notANumber{}
		}
		return time.Duration(day)*24*time.Hour + ms
	}
	if f >= 0 && f < 1 && ms < 24*time.Hour {
		return clock(ms)
	}
	epoch := epoch1904
	if !wb.from1904 {
		epoch = epoch1900
		if f > 0 && f < 60 {
			day++
		}
	}
	t := epoch.AddDate(0, 0, int(day)).Add(ms)
	if t.Year() < 1 || t.Year() > 9999 {
		return notANumber{}
	}
	return t
}

func isoValue(s string) (any, error) {
	s = strings.TrimSuffix(s, "Z")
	for _, l := range []string{"2006-01-02T15:04:05.999", "2006-01-02T15:04", "2006-01-02"} {
		if t, err := time.Parse(l, s); err == nil {
			return t, nil
		}
	}
	for _, l := range []string{"15:04:05.999", "15:04"} {
		if t, err := time.Parse(l, strings.TrimPrefix(s, "T")); err == nil {
			return clock(t.Sub(time.Date(0, 1, 1, 0, 0, 0, 0, time.UTC))), nil
		}
	}
	return nil, fmt.Errorf("Invalid datetime value %s", s) //nolint:staticcheck // the reference's text
}
