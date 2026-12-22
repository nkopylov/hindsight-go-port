package markitdown

import (
	"errors"
	"fmt"
	"strings"
	"unicode/utf8"

	"github.com/nkopylov/hindsight-go-port/internal/pyjson"
)

var errBinary = errors.New("the file holds binary data, not text")

func convertPlain(_ *job, f file) (string, error) {
	s, ok := decodeText(f.data)
	if !ok {
		return "", errBinary
	}
	return s, nil
}

func convertCSV(_ *job, f file) (string, error) {
	s, ok := decodeText(f.data)
	if !ok {
		return "", errBinary
	}
	rows, err := csvRows(strings.TrimLeft(s, "\ufeff"))
	if err != nil {
		return "", err
	}
	rows = trimBlankRows(rows)
	if len(rows) == 0 {
		return "", nil
	}
	width := 0
	for _, r := range rows {
		width = max(width, len(r))
	}
	if len(rows)*width > maxCells {
		return "", fmt.Errorf("the table is too large: %d rows of %d columns", len(rows), width)
	}
	var b strings.Builder
	line := func(cells []string, blank string) {
		b.WriteString("|")
		for i := range width {
			c := blank
			if i < len(cells) {
				c = cells[i]
			}
			b.WriteString(" " + c + " |")
		}
	}
	for i, r := range rows {
		if i > 0 {
			b.WriteByte('\n')
		}
		for j := range r {
			r[j] = escapeCell(r[j])
		}
		line(r, "")
		if i == 0 {
			b.WriteByte('\n')
			line(nil, "---")
		}
	}
	return b.String(), nil
}

// maxCells bounds a table, whose rows are all padded to the widest.
const maxCells = 20_000_000

func escapeCell(s string) string {
	if strings.Contains(s, "|") {
		var b strings.Builder
		slashes := 0
		for i := range len(s) {
			if s[i] == '|' {
				b.WriteString(strings.Repeat(`\`, slashes+1))
			}
			if s[i] == '\\' {
				slashes++
			} else {
				slashes = 0
			}
			b.WriteByte(s[i])
		}
		s = b.String()
	}
	return strings.NewReplacer("\r\n", " ", "\n", " ", "\r", " ").Replace(s)
}

// trimBlankRows drops the empty rows at both ends and right under the header.
func trimBlankRows(rows [][]string) [][]string {
	for len(rows) > 0 && len(rows[0]) == 0 {
		rows = rows[1:]
	}
	if len(rows) == 0 {
		return nil
	}
	for len(rows[len(rows)-1]) == 0 {
		rows = rows[:len(rows)-1]
	}
	n := 1
	for n < len(rows) && len(rows[n]) == 0 {
		n++
	}
	return append([][]string{rows[0]}, rows[n:]...)
}

const csvFieldLimit = 131072

// csvRows reads what Python's csv.reader reads; encoding/csv refuses files it accepts.
func csvRows(s string) ([][]string, error) {
	var rows [][]string
	for s != "" {
		var row []string
		if s[0] != '\n' && s[0] != '\r' {
			for {
				var field string
				field, s = csvField(s)
				if len(field) > csvFieldLimit && utf8.RuneCountInString(field) > csvFieldLimit {
					return nil, fmt.Errorf("field larger than field limit (%d)", csvFieldLimit)
				}
				row = append(row, field)
				if s == "" || s[0] != ',' {
					break
				}
				s = s[1:]
			}
		}
		switch {
		case strings.HasPrefix(s, "\r\n"):
			s = s[2:]
		case s != "":
			s = s[1:]
		}
		rows = append(rows, row)
	}
	return rows, nil
}

// csvField reads one field and leaves its delimiter or line end.
func csvField(s string) (string, string) {
	var quoted strings.Builder
	if strings.HasPrefix(s, `"`) {
		s = s[1:]
		for {
			i := strings.IndexByte(s, '"')
			if i < 0 {
				return quoted.String() + s, ""
			}
			quoted.WriteString(s[:i])
			if s = s[i+1:]; !strings.HasPrefix(s, `"`) {
				break
			}
			quoted.WriteByte('"')
			s = s[1:]
		}
	}
	i := strings.IndexAny(s, ",\r\n")
	if i < 0 {
		i = len(s)
	}
	return quoted.String() + s[:i], s[i:]
}

func convertNotebook(_ *job, f file) (string, error) {
	s, ok := decodeText(f.data)
	if !ok {
		return "", errBinary
	}
	v, err := pyjson.LoadsString(strings.TrimLeft(s, "\ufeff"))
	if err != nil {
		return "", err
	}
	nb, ok := v.(*pyjson.OrderedMap)
	if !ok {
		return "", errors.New("the notebook is not a JSON object")
	}
	cells, _ := nb.Get("cells")
	list, ok := cells.([]any)
	if !ok && cells != nil {
		return "", errors.New("the cells of the notebook are not a list")
	}
	var out []string
	for _, c := range list {
		cell, ok := c.(*pyjson.OrderedMap)
		if !ok {
			return "", errors.New("a cell of the notebook is not an object")
		}
		src, _ := cell.Get("source")
		var text string
		switch x := src.(type) {
		case nil:
		case string:
			text = x
		case []any:
			var b strings.Builder
			for _, l := range x {
				line, ok := l.(string)
				if !ok {
					return "", errors.New("a source line of the notebook is not a string")
				}
				b.WriteString(line)
			}
			text = b.String()
		default:
			return "", errors.New("the source of a notebook cell is not text")
		}
		switch kind, _ := cell.Get("cell_type"); kind {
		case "markdown":
			out = append(out, text)
		case "code":
			out = append(out, "```python\n"+text+"\n```")
		case "raw":
			out = append(out, "```\n"+text+"\n```")
		}
	}
	return strings.Join(out, "\n\n"), nil
}
