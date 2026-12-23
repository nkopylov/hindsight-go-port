package markitdown

import (
	"errors"
	"fmt"
	"math"
	"regexp"
	"slices"
	"strings"
	"time"
	"unicode/utf16"

	"golang.org/x/text/encoding"
	"golang.org/x/text/encoding/charmap"
)

// biff reads the records of a BIFF5 or BIFF8 workbook.
type biff struct {
	j        *job
	data     []byte
	pos      int
	v8       bool
	enc      encoding.Encoding
	strings  []string
	formats  map[int]bool // the number formats that are dates
	xfs      []int
	from1904 bool
}

func (b *biff) next() (int, []byte, bool) {
	if b.pos+4 > len(b.data) {
		return 0, nil, false
	}
	code, n := int(le.Uint16(b.data[b.pos:])), int(le.Uint16(b.data[b.pos+2:]))
	from := b.pos + 4
	b.pos = from + n
	return code, b.data[from:min(len(b.data), b.pos)], from+n <= len(b.data)
}

func (b *biff) peek() int {
	if b.pos+4 > len(b.data) {
		return 0
	}
	return int(le.Uint16(b.data[b.pos:]))
}

const (
	recBOF, recEOF, recContinue = 0x809, 0x0a, 0x3c
	recString                   = 0x207
)

type xlsSheet struct {
	name string
	at   int
}

func convertXLS(j *job, f file) (string, error) {
	b, list, err := openXLS(j, f.data)
	if err != nil {
		return "", err
	}
	var names []string
	var sheets [][][]any
	for _, s := range list {
		b.pos = s.at
		rows, err := b.sheet()
		if err != nil {
			return "", err
		}
		names = append(names, s.name)
		sheets = append(sheets, rows)
	}
	return j.sheetsMarkdown(names, sheets)
}

// openXLS reads what the sheets of a workbook share.
func openXLS(j *job, file []byte) (*biff, []xlsSheet, error) {
	data, err := oleStream(file, "Workbook", "Book")
	if err != nil {
		return nil, nil, err
	}
	b := &biff{j: j, data: data, enc: charmap.Windows1252, formats: map[int]bool{}}
	code, r, ok := b.next()
	if !ok || code != recBOF || len(r) < 4 {
		return nil, nil, errors.New("Unsupported format, or corrupt file: Expected BOF record") //nolint:staticcheck // the reference's text
	}
	switch le.Uint16(r) {
	case 0x600:
		b.v8 = true
	case 0x500:
	default:
		return nil, nil, errors.New("Excel files older than version 5 are not supported") //nolint:staticcheck // the reference's text
	}
	var list []xlsSheet
	for {
		code, r, ok := b.next()
		if !ok || code == recEOF {
			break
		}
		switch code {
		case 0x2f:
			return nil, nil, errors.New("Workbook is encrypted") //nolint:staticcheck // the reference's text
		case 0x22:
			b.from1904 = le.Uint16(r) == 1
		case 0x42:
			if cp := int(le.Uint16(r)); cp != 1200 {
				b.enc = encodingNamed(fmt.Sprintf("windows-%d", cp))
			}
		case 0x85:
			name, _ := b.str(r[6:], 1)
			if r[5] == 0 {
				list = append(list, xlsSheet{name, int(le.Uint32(r))})
			}
		case 0xfc:
			parts := [][]byte{r}
			for b.peek() == recContinue {
				_, c, _ := b.next()
				parts = append(parts, c)
			}
			if b.strings, err = sharedStringTable(parts); err != nil {
				return nil, nil, err
			}
		case 0x41e:
			size := 2
			if !b.v8 {
				size = 1
			}
			s, _ := b.str(r[2:], size)
			b.formats[int(le.Uint16(r))] = xlsDateFormat(s)
		case 0xe0:
			b.xfs = append(b.xfs, int(le.Uint16(r[2:])))
		}
	}
	return b, list, nil
}

// str reads a string whose length takes size bytes, and what follows it.
func (b *biff) str(r []byte, size int) (string, []byte) {
	n := int(r[0])
	if size == 2 {
		n = int(le.Uint16(r))
	}
	r = r[size:]
	if !b.v8 {
		s, _ := decodeWith(b.enc, r[:n])
		return s, r[n:]
	}
	if n == 0 {
		return "", r
	}
	flags := r[0]
	r = r[1:]
	if flags&8 != 0 {
		r = r[2:]
	}
	if flags&4 != 0 {
		r = r[4:]
	}
	if flags&1 == 0 {
		return latin1(r[:n]), r[n:]
	}
	return utf16Text(r[:2*n]), r[2*n:]
}

func latin1(b []byte) string {
	r := make([]rune, len(b))
	for i, c := range b {
		r[i] = rune(c)
	}
	return string(r)
}

func utf16Text(b []byte) string {
	u := make([]uint16, len(b)/2)
	for i := range u {
		u[i] = le.Uint16(b[2*i:])
	}
	return string(utf16.Decode(u))
}

// sharedStringTable reads the strings of the SST record, which go on over its CONTINUE records.
func sharedStringTable(parts [][]byte) ([]string, error) {
	count := int(le.Uint32(parts[0][4:]))
	data, rest := parts[0][8:], parts[1:]
	more := func() bool {
		if len(rest) == 0 {
			return false
		}
		data, rest = rest[0], rest[1:]
		return true
	}
	skip := func(n int) {
		for n >= len(data) {
			n -= len(data)
			if !more() {
				data = nil
				return
			}
		}
		data = data[n:]
	}
	var out []string
	for range count {
		if len(data) < 3 {
			break
		}
		n, flags := int(le.Uint16(data)), data[2]
		data = data[3:]
		tail := 0
		if flags&8 != 0 {
			tail = 4 * int(le.Uint16(data))
			data = data[2:]
		}
		if flags&4 != 0 {
			tail += int(le.Uint32(data))
			data = data[4:]
		}
		var units []uint16
		for {
			need := n - len(units)
			if flags&1 != 0 {
				k := min(need, len(data)/2)
				for i := range k {
					units = append(units, le.Uint16(data[2*i:]))
				}
				data = data[2*k:]
			} else {
				k := min(need, len(data))
				for _, c := range data[:k] {
					units = append(units, uint16(c))
				}
				data = data[k:]
			}
			if len(units) == n {
				break
			}
			if !more() || len(data) == 0 {
				return nil, errors.New("the string table of the workbook is damaged")
			}
			flags = data[0]
			data = data[1:]
		}
		skip(tail)
		out = append(out, string(utf16.Decode(units)))
	}
	return out, nil
}

var bracketed = regexp.MustCompile(`\[[^\]]*\]`)

func xlsDateFormat(f string) bool {
	var b strings.Builder
	quoted, skip := false, false
	for _, c := range f {
		switch {
		case skip:
			skip = false
		case c == '"':
			quoted = !quoted
		case quoted:
		case strings.ContainsRune(`\_*`, c):
			skip = true
		case strings.ContainsRune("$-+/(): ", c):
		default:
			b.WriteRune(c)
		}
	}
	s := bracketed.ReplaceAllString(b.String(), "")
	if slices.Contains([]string{"0.00E+00", "##0.0E+0", "General", "GENERAL", "general", "@"}, s) {
		return false
	}
	dates, digits := 0, 0
	for _, c := range s {
		if strings.ContainsRune("ymdhsYMDHS", c) {
			dates++
		} else if strings.ContainsRune("0#?", c) {
			digits++
		}
	}
	return dates > digits
}

func (b *biff) isDate(xf int) bool {
	if xf >= len(b.xfs) {
		return false
	}
	n := b.xfs[xf]
	if d, ok := b.formats[n]; ok {
		return d
	}
	return n >= 14 && n <= 22 || n >= 27 && n <= 36 || n >= 45 && n <= 47 || n >= 50 && n <= 58 || n >= 71 && n <= 81
}

func (b *biff) number(f float64, xf int) any {
	if !b.isDate(xf) {
		return wholeNumber(f)
	}
	epoch := epoch1904
	if !b.from1904 {
		if epoch = epoch1900; f < 60 {
			epoch = epoch.AddDate(0, 0, 1)
		}
	}
	if math.IsNaN(f) || math.Abs(f) > 3_000_000 {
		return f
	}
	day := math.Trunc(f)
	t := epoch.AddDate(0, 0, int(day)).Add(time.Duration(math.RoundToEven((f-day)*86_400_000)) * time.Millisecond)
	if t.Before(epoch.AddDate(0, 0, 1)) && !t.Before(epoch) && (b.from1904 || f < 60) {
		return clock(t.Sub(epoch))
	}
	return t
}

func rk(v uint32) float64 {
	var f float64
	if v&2 != 0 {
		f = float64(int32(v) >> 2)
	} else {
		f = math.Float64frombits(uint64(v&^3) << 32)
	}
	if v&1 != 0 {
		f /= 100
	}
	return f
}

func (b *biff) sheet() ([][]any, error) {
	var rows [][]any
	width, cells := 0, 0
	err := b.cells(func(row, col, xf int, v any) error {
		switch x := v.(type) {
		case float64:
			v = b.number(x, xf)
		case xlsError:
			v = notANumber{}
		}
		for len(rows) <= row {
			rows = append(rows, nil)
		}
		if cells += max(1, col+1-len(rows[row])); cells > maxCells {
			return limitf("the sheet has more than %d cells", maxCells)
		}
		for len(rows[row]) <= col {
			rows[row] = append(rows[row], nil)
		}
		rows[row][col] = v
		width = max(width, col+1)
		return nil
	})
	if err != nil {
		return nil, err
	}
	if len(rows)*width > maxCells {
		return nil, limitf("the sheet is too large: %d rows of %d columns", len(rows), width)
	}
	for i, r := range rows {
		rows[i] = append(r, make([]any, width-len(r))...)
	}
	return rows, nil
}

// xlsError is the code of an error cell.
type xlsError byte

// cells hands over the cells of the sheet at the position: float64, string, bool or xlsError.
func (b *biff) cells(each func(row, col, xf int, v any) error) error {
	if code, _, ok := b.next(); !ok || code != recBOF {
		return errors.New("Expected BOF record") //nolint:staticcheck // the reference's text
	}
	var err error
	put := func(r []byte, col, xf int, v any) {
		if err == nil {
			err = each(int(le.Uint16(r)), col, xf, v)
		}
	}
	depth := 0
	for n := 0; err == nil; n++ {
		if n&4095 == 0 && b.j.ctx.Err() != nil {
			return b.j.ctx.Err()
		}
		code, r, ok := b.next()
		if !ok {
			break
		}
		if code == recBOF {
			depth++
		}
		if code == recEOF {
			if depth == 0 {
				break
			}
			depth--
			continue
		}
		if depth > 0 {
			continue
		}
		switch code {
		case 0x203:
			put(r, int(le.Uint16(r[2:])), int(le.Uint16(r[4:])), math.Float64frombits(le.Uint64(r[6:])))
		case 0x27e:
			put(r, int(le.Uint16(r[2:])), int(le.Uint16(r[4:])), rk(le.Uint32(r[6:])))
		case 0xbd:
			col := int(le.Uint16(r[2:]))
			for x := r[4:]; len(x) >= 8; x = x[6:] {
				put(r, col, int(le.Uint16(x)), rk(le.Uint32(x[2:])))
				col++
			}
		case 0xfd:
			i := int(le.Uint32(r[6:]))
			if i >= len(b.strings) {
				return errors.New("list index out of range")
			}
			put(r, int(le.Uint16(r[2:])), 0, b.strings[i])
		case 0x204, 0xd6:
			s, _ := b.str(r[6:], 2)
			put(r, int(le.Uint16(r[2:])), 0, s)
		case 0x205:
			var v any = r[6] != 0
			if r[7] != 0 {
				v = xlsError(r[6])
			}
			put(r, int(le.Uint16(r[2:])), 0, v)
		case 0x06, 0x206, 0x406:
			col, xf := int(le.Uint16(r[2:])), int(le.Uint16(r[4:]))
			if r[12] != 0xff || r[13] != 0xff {
				put(r, col, xf, math.Float64frombits(le.Uint64(r[6:])))
				continue
			}
			switch r[6] {
			case 0:
				for i := 0; b.peek() != recString && i < 2; i++ {
					b.next()
				}
				if b.peek() != recString {
					return errors.New("Expected STRING record") //nolint:staticcheck // the reference's text
				}
				_, s, _ := b.next()
				parts := slices.Clone(s)
				for b.peek() == recContinue {
					_, c, _ := b.next()
					if b.v8 && len(c) > 0 {
						c = c[1:]
					}
					parts = append(parts, c...)
				}
				v, _ := b.str(parts, 2)
				put(r, col, xf, v)
			case 1:
				put(r, col, xf, r[8] != 0)
			case 2:
				put(r, col, xf, xlsError(r[8]))
			case 3:
				put(r, col, xf, "")
			}
		}
	}
	return err
}
