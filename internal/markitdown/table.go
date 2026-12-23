package markitdown

import (
	"fmt"
	"math"
	"math/big"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/nkopylov/hindsight-go-port/internal/pyfmt"
)

// notANumber is an Excel error value, clock a time of day; the other cell values are nil for an
// empty cell, string, bool, int64, *big.Int, float64, time.Time and time.Duration.
type (
	notANumber struct{}
	clock      time.Duration
)

// sheetsMarkdown is what pandas' read_excel and to_html(index=False) make of the sheets.
func (j *job) sheetsMarkdown(names []string, sheets [][][]any) (string, error) {
	var b strings.Builder
	for i, name := range names {
		s, err := j.html(frameHTML(sheets[i]))
		if err != nil {
			return "", err
		}
		b.WriteString("## " + name + "\n" + s + "\n\n")
	}
	return strip(b.String()), nil
}

// trimSheet drops the trailing empty cells of the rows and the trailing empty rows.
func trimSheet(rows [][]any) ([][]any, error) {
	width, last := 0, 0
	for i, r := range rows {
		n := len(r)
		for n > 0 && (r[n-1] == nil || r[n-1] == "") {
			n--
		}
		rows[i] = r[:n]
		if n > 0 {
			last = i + 1
		}
		width = max(width, n)
	}
	rows = rows[:last]
	if len(rows)*width > maxCells {
		return nil, limitf("the sheet is too large: %d rows of %d columns", len(rows), width)
	}
	for i, r := range rows {
		rows[i] = append(slices.Clip(r), make([]any, width-len(r))...)
	}
	return rows, nil
}

func frameHTML(rows [][]any) string {
	var b strings.Builder
	b.WriteString("<table>\n<thead>\n<tr>\n")
	var head []string
	if len(rows) > 0 {
		head = columnNames(rows[0])
		rows = rows[1:]
	}
	cell := func(kind, s string) {
		s = strings.ReplaceAll(strip(escapeText.Replace(s)), "  ", "&nbsp;&nbsp;")
		b.WriteString("<" + kind + ">" + s + "</" + kind + ">\n")
	}
	for _, h := range head {
		cell("th", h)
	}
	b.WriteString("</tr>\n</thead>\n<tbody>\n")
	columns := make([][]string, len(head))
	col := make([]any, len(rows))
	for c := range head {
		for r := range rows {
			col[r] = rows[r][c]
		}
		columns[c] = formatColumn(col)
	}
	for r := range rows {
		b.WriteString("<tr>\n")
		for c := range head {
			cell("td", columns[c][r])
		}
		b.WriteString("</tr>\n")
	}
	b.WriteString("</tbody>\n</table>")
	return b.String()
}

// columnNames names the empty headers and tells apart the repeated ones.
func columnNames(row []any) []string {
	floats, times, dates := true, true, false
	for _, v := range row {
		switch v.(type) {
		case time.Time:
			dates = true
		case notANumber:
		default:
			times = false
		}
		switch v.(type) {
		case int64, float64, notANumber:
		default:
			floats = false
		}
	}
	allInts := !slices.ContainsFunc(row, func(v any) bool { _, ok := v.(int64); return !ok })
	key := func(v any) string {
		if f, ok := v.(float64); ok && floats && !allInts {
			return pyfmt.FloatRepr(f)
		}
		if v == (notANumber{}) && times && dates {
			return "NaT"
		}
		return pyStr(v)
	}
	names, keys := make([]string, len(row)), make([]string, len(row))
	var order, unnamed []int
	for i, v := range row {
		if v == nil || v == "" {
			names[i] = "Unnamed: " + strconv.Itoa(i)
			keys[i] = names[i]
			unnamed = append(unnamed, i)
			continue
		}
		order = append(order, i)
		names[i], keys[i] = key(v), pyStr(v)
		if b, ok := v.(bool); ok && b {
			v = int64(1)
		} else if ok {
			v = int64(0)
		}
		if _, text := v.(string); text {
			continue
		}
		if f, _, ok := numberOf(v); ok {
			keys[i] = "\x00" + strconv.FormatFloat(f, 'g', -1, 64)
		}
	}
	counts := map[string]int{}
	renamed := false
	for _, i := range append(order, unnamed...) {
		old, name := keys[i], keys[i]
		n := counts[name]
		for n > 0 {
			counts[old] = n + 1
			name = names[i] + "." + strconv.Itoa(n)
			if slices.Contains(keys, name) {
				n++
			} else {
				n = counts[name]
			}
			renamed = true
		}
		if name != old {
			names[i], keys[i] = name, name
		}
		counts[name]++
	}
	if floats && !allInts && !renamed {
		for i, v := range row {
			if n, ok := v.(int64); ok {
				names[i] = pyfmt.FloatRepr(float64(n))
			}
		}
	}
	return names
}

// pyStr is str() of a cell value.
func pyStr(v any) string {
	switch v := v.(type) {
	case string:
		return v
	case bool:
		if v {
			return "True"
		}
		return "False"
	case int64:
		return strconv.FormatInt(v, 10)
	case *big.Int:
		return v.String()
	case float64:
		return pyfmt.FloatRepr(v)
	case notANumber:
		return "nan"
	case time.Time:
		return v.Format("2006-01-02 15:04:05") + micros(v.Nanosecond())
	case clock:
		return time.Time{}.Add(time.Duration(v)).Format("15:04:05") + micros(int(time.Duration(v)%time.Second))
	case time.Duration:
		days, rest := splitDays(v)
		s := fmt.Sprintf("%d:%02d:%02d", int(rest.Hours()), int(rest.Minutes())%60, int(rest.Seconds())%60) + micros(int(rest%time.Second))
		switch days {
		case 0:
			return s
		case 1, -1:
			return fmt.Sprintf("%d day, %s", days, s)
		}
		return fmt.Sprintf("%d days, %s", days, s)
	}
	return ""
}

func micros(ns int) string {
	if us := ns / 1000; us > 0 {
		return fmt.Sprintf(".%06d", us)
	}
	return ""
}

func splitDays(d time.Duration) (int, time.Duration) {
	const day = 24 * time.Hour
	days := d / day
	rest := d % day
	if rest < 0 {
		days--
		rest += day
	}
	return int(days), rest
}

var naStrings = []string{"", "#N/A", "#N/A N/A", "#NA", "-1.#IND", "-1.#QNAN", "-NaN", "-nan", "1.#IND", "1.#QNAN", "<NA>",
	"N/A", "NA", "NULL", "NaN", "None", "n/a", "nan", "null"}

func isNA(v any) bool {
	switch v := v.(type) {
	case nil, notANumber:
		return true
	case string:
		return slices.Contains(naStrings, v)
	case float64:
		return math.IsNaN(v)
	}
	return false
}

var numberText = regexp.MustCompile(`^[+-]?([0-9]+\.?[0-9]*|\.[0-9]+)([eE][+-]?[0-9]+)?$`)

// numberOf is the number pandas reads in a cell of a column it takes for numbers.
func numberOf(v any) (f float64, i *big.Int, ok bool) {
	switch v := v.(type) {
	case int64:
		return float64(v), big.NewInt(v), true
	case *big.Int:
		f, _ := new(big.Float).SetInt(v).Float64()
		return f, v, true
	case float64:
		return v, nil, true
	case string:
		s := strings.TrimSpace(v)
		switch strings.ToLower(strings.TrimLeft(s, "+-")) {
		case "inf", "infinity":
			if strings.HasPrefix(s, "-") {
				return math.Inf(-1), nil, true
			}
			return math.Inf(1), nil, true
		}
		if !numberText.MatchString(s) {
			return 0, nil, false
		}
		f, err := strconv.ParseFloat(s, 64)
		if err != nil && !math.IsInf(f, 0) {
			return 0, nil, false
		}
		if !strings.ContainsAny(s, ".eE") {
			i, _ = new(big.Int).SetString(strings.TrimPrefix(s, "+"), 10)
		}
		return f, i, true
	}
	return 0, nil, false
}

var maxUint64 = new(big.Int).SetUint64(math.MaxUint64)

// formatColumn finds the type of a column and writes its values as that type is written.
func formatColumn(col []any) []string {
	out := make([]string, len(col))
	if s, ok := formatNumbers(col); ok {
		return s
	}
	if s, ok := formatTimes(col); ok {
		return s
	}
	col = readBools(col)
	for i, v := range col {
		switch x := v.(type) {
		case float64:
			if isNA(v) {
				out[i] = "NaN"
				continue
			}
			s := strings.TrimRight(strconv.FormatFloat(x, 'f', 6, 64), "0")
			if strings.HasSuffix(s, ".") {
				s += "0"
			}
			out[i] = s
		case string:
			if isNA(v) {
				out[i] = "NaN"
				continue
			}
			out[i] = strings.NewReplacer("\t", `\t`, "\r", `\r`, "\n", `\n`).Replace(x)
		default:
			if isNA(v) {
				out[i] = "NaN"
			} else {
				out[i] = pyStr(v)
			}
		}
	}
	return out
}

// readBools turns the words for true and false into booleans in a column that has nothing else.
func readBools(col []any) []any {
	out := make([]any, len(col))
	for i, v := range col {
		out[i] = v
		switch v := v.(type) {
		case bool:
		case string:
			switch v {
			case "True", "TRUE", "true":
				out[i] = true
			case "False", "FALSE", "false":
				out[i] = false
			default:
				if !isNA(v) {
					return col
				}
			}
		default:
			if !isNA(v) {
				return col
			}
		}
	}
	return out
}

func formatNumbers(col []any) ([]string, bool) {
	floats := make([]float64, len(col))
	ints := make([]*big.Int, len(col))
	var hasNA, hasFloat, hasBool, hasNumber, large, huge, negative bool
	for i, v := range col {
		if isNA(v) {
			floats[i], hasNA = math.NaN(), true
			continue
		}
		if b, ok := v.(bool); ok {
			hasBool = true
			ints[i] = new(big.Int)
			if b {
				floats[i] = 1
				ints[i].SetInt64(1)
			}
			continue
		}
		f, n, ok := numberOf(v)
		if !ok {
			return nil, false
		}
		hasNumber = true
		floats[i], ints[i] = f, n
		if n == nil {
			hasFloat = true
			continue
		}
		negative = negative || n.Sign() < 0
		large = large || n.IsUint64() && !n.IsInt64()
		if n.CmpAbs(maxUint64) > 0 || n.Sign() < 0 && !n.IsInt64() {
			huge = true
		}
	}
	if huge && !hasFloat && !hasNA || large && negative && !hasNA {
		return nil, false
	}
	out := make([]string, len(col))
	if large && hasNA {
		for i, v := range col {
			if out[i] = pyStr(v); v == (notANumber{}) {
				out[i] = "NaN"
			}
		}
		return out, true
	}
	switch {
	case hasFloat || hasNA:
		return formatFloats(floats), true
	case hasBool && !hasNumber:
		for i, v := range col {
			out[i] = pyStr(v)
		}
	default:
		for i, n := range ints {
			out[i] = n.String()
		}
	}
	return out, true
}

// formatFloats writes a column with six decimals less the zeros all values end with, or with
// exponents when it has very small or very long values.
func formatFloats(col []float64) []string {
	write := func(verb byte) []string {
		out := make([]string, len(col))
		for i, f := range col {
			switch {
			case math.IsNaN(f):
				out[i] = "NaN"
			case math.IsInf(f, 0):
				out[i] = strings.ToLower(strings.TrimPrefix(strconv.FormatFloat(f, 'f', 6, 64), "+"))
			default:
				out[i] = strconv.FormatFloat(f, verb, 6, 64)
			}
		}
		if verb == 'e' {
			return out
		}
		zeros := 6
		number := func(s string) bool { return strings.Contains(s, ".") }
		for _, s := range out {
			if number(s) {
				zeros = min(zeros, len(s)-len(strings.TrimRight(s, "0")))
			}
		}
		for i, s := range out {
			if number(s) {
				if s = s[:len(s)-zeros]; strings.HasSuffix(s, ".") {
					s += "0"
				}
				out[i] = s
			}
		}
		return out
	}
	out := write('f')
	long, big, small := false, false, false
	for i, s := range out {
		long = long || len(s) > 12
		a := math.Abs(col[i])
		big = big || a > 1e6
		small = small || a > 0 && a < 1e-6
	}
	if small || long && big {
		return write('e')
	}
	return out
}

// formatTimes writes a column of only dates or only durations.
func formatTimes(col []any) ([]string, bool) {
	var dates, spans int
	clean, thousandths, whole := true, true, true
	for _, v := range col {
		switch v := v.(type) {
		case time.Time:
			dates++
			clean = clean && v.Hour() == 0 && v.Minute() == 0 && v.Second() == 0 && v.Nanosecond() == 0
			whole = whole && v.Nanosecond() == 0
			thousandths = thousandths && v.Nanosecond()%1_000_000 == 0
		case time.Duration:
			spans++
			_, rest := splitDays(v)
			clean = clean && rest == 0
			whole = whole && v%time.Second == 0
		default:
			if !isNA(v) {
				return nil, false
			}
		}
	}
	if (dates == 0) == (spans == 0) {
		return nil, false
	}
	out := make([]string, len(col))
	for i, v := range col {
		switch v := v.(type) {
		case time.Time:
			switch {
			case clean:
				out[i] = v.Format("2006-01-02")
			case whole:
				out[i] = v.Format("2006-01-02 15:04:05")
			case thousandths:
				out[i] = v.Format("2006-01-02 15:04:05.000")
			default:
				out[i] = v.Format("2006-01-02 15:04:05.000000")
			}
		case time.Duration:
			days, rest := splitDays(v)
			out[i] = fmt.Sprintf("%d days", days)
			if !clean && days < 0 {
				out[i] += " +"
			} else if !clean {
				out[i] += " "
			}
			if !clean {
				out[i] += time.Time{}.Add(rest).Format("15:04:05")
			}
			if !whole {
				out[i] += fmt.Sprintf(".%06d", rest%time.Second/time.Microsecond)
			}
		default:
			out[i] = "NaT"
		}
	}
	return out, true
}
