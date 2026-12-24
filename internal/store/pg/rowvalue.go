package pg

import (
	"encoding/binary"
	"math"
	"strconv"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/nkopylov/hindsight-go-port/internal/pyfmt"
)

// rowReader decodes the values of the common column types without pgx's codecs. What it does not know, it leaves to them.
type rowReader struct {
	block []any  // the values of the next rows
	short []byte // the short texts of a row, which share one string
	spans [][3]int
}

const (
	rowsPerBlock = 32
	shortText    = 128
	pgEpoch      = 946684800 // 2000-01-01, in Unix seconds
)

// values is the row as pyValue would give it; false when a column needs pgx.
func (d *rowReader) values(fds []pgconn.FieldDescription, raw [][]byte) ([]any, bool) {
	n := len(fds)
	if len(d.block) < n {
		d.block = make([]any, n*rowsPerBlock)
	}
	out := d.block[:n:n]
	d.short, d.spans = d.short[:0], d.spans[:0]
	for i := range fds {
		b := raw[i]
		if b == nil {
			out[i] = nil
			continue
		}
		switch fds[i].DataTypeOID {
		case pgtype.TextOID, pgtype.VarcharOID, pgtype.BPCharOID, pgtype.NameOID:
			if len(b) <= shortText {
				d.spans = append(d.spans, [3]int{i, len(d.short), len(d.short) + len(b)})
				d.short = append(d.short, b...)
				continue
			}
			out[i] = string(b)
			continue
		}
		v, ok := decodeValue(fds[i].DataTypeOID, fds[i].Format == pgtype.BinaryFormatCode, b)
		if !ok {
			clear(out)
			return nil, false
		}
		out[i] = v
	}
	if len(d.spans) > 0 {
		all := string(d.short)
		texts := make([]string, len(d.spans))
		for j, s := range d.spans {
			texts[j] = all[s[1]:s[2]]
			out[s[0]] = texts[j]
		}
	}
	d.block = d.block[n:]
	return out, true
}

func decodeValue(oid uint32, bin bool, b []byte) (any, bool) {
	switch oid {
	case pgtype.JSONOID:
		return string(b), true
	case pgtype.JSONBOID:
		if bin && len(b) > 0 {
			b = b[1:]
		}
		return string(b), true
	case pgtype.UUIDOID:
		if bin {
			if len(b) != 16 {
				return nil, false
			}
			return uuid.UUID(b), true
		}
		id, err := uuid.ParseBytes(b)
		return id, err == nil && len(b) == 36
	case pgtype.BoolOID:
		if len(b) != 1 {
			return nil, false
		}
		if bin {
			return b[0] == 1, true
		}
		return b[0] == 't', b[0] == 't' || b[0] == 'f'
	case pgtype.Int2OID, pgtype.Int4OID, pgtype.Int8OID:
		if !bin {
			n, err := strconv.ParseInt(string(b), 10, 64)
			return n, err == nil
		}
		switch {
		case oid == pgtype.Int2OID && len(b) == 2:
			return int64(int16(binary.BigEndian.Uint16(b))), true
		case oid == pgtype.Int4OID && len(b) == 4:
			return int64(int32(binary.BigEndian.Uint32(b))), true
		case oid == pgtype.Int8OID && len(b) == 8:
			return int64(binary.BigEndian.Uint64(b)), true
		}
	case pgtype.Float4OID, pgtype.Float8OID:
		size := 64
		if oid == pgtype.Float4OID {
			size = 32
		}
		if !bin {
			f, err := strconv.ParseFloat(string(b), size)
			return f, err == nil
		}
		switch {
		case size == 32 && len(b) == 4:
			return float64(math.Float32frombits(binary.BigEndian.Uint32(b))), true
		case size == 64 && len(b) == 8:
			return math.Float64frombits(binary.BigEndian.Uint64(b)), true
		}
	case pgtype.TimestamptzOID, pgtype.TimestampOID:
		t, ok := decodeTime(bin, oid == pgtype.TimestamptzOID, b)
		if !ok {
			return nil, false
		}
		if oid == pgtype.TimestampOID {
			return time.Date(t.Year(), t.Month(), t.Day(), t.Hour(), t.Minute(), t.Second(), t.Nanosecond(), pyfmt.Naive), true
		}
		return t, true
	case pgtype.TextArrayOID, pgtype.VarcharArrayOID:
		return decodeArray(bin, b, func(e []byte) (any, bool) { return string(e), true })
	case pgtype.UUIDArrayOID:
		return decodeArray(bin, b, func(e []byte) (any, bool) { return decodeValue(pgtype.UUIDOID, bin, e) })
	}
	return nil, false
}

func decodeTime(bin, zoned bool, b []byte) (time.Time, bool) {
	if bin {
		if len(b) != 8 {
			return time.Time{}, false
		}
		us := int64(binary.BigEndian.Uint64(b))
		if us == math.MaxInt64 || us == math.MinInt64 { // infinity
			return time.Time{}, false
		}
		return time.Unix(pgEpoch+us/1e6, us%1e6*1000).UTC(), true
	}
	s := string(b)
	if zoned {
		var utc bool
		if s, utc = strings.CutSuffix(s, "+00"); !utc {
			return time.Time{}, false
		}
	}
	if len(s) < 19 || s[4] != '-' {
		return time.Time{}, false
	}
	t, err := time.Parse("2006-01-02 15:04:05", s)
	return t, err == nil
}

// decodeArray reads an array of one dimension.
func decodeArray(bin bool, b []byte, element func([]byte) (any, bool)) (any, bool) {
	if !bin {
		if len(b) < 2 || b[0] != '{' || b[len(b)-1] != '}' {
			return nil, false
		}
		inner := string(b[1 : len(b)-1])
		if strings.ContainsAny(inner, `"\{`) || strings.Contains(strings.ToUpper(inner), "NULL") {
			return nil, false
		}
		if inner == "" {
			return []any{}, true
		}
		out := make([]any, 0, strings.Count(inner, ",")+1)
		for e := range strings.SplitSeq(inner, ",") {
			v, ok := element([]byte(e))
			if !ok {
				return nil, false
			}
			out = append(out, v)
		}
		return out, true
	}
	if len(b) < 12 {
		return nil, false
	}
	switch binary.BigEndian.Uint32(b) {
	case 0:
		return []any{}, true
	case 1:
	default:
		return nil, false
	}
	if len(b) < 20 {
		return nil, false
	}
	n := int(int32(binary.BigEndian.Uint32(b[12:])))
	b = b[20:]
	if n < 0 || n > len(b)/4 {
		return nil, false
	}
	out := make([]any, n)
	for i := range out {
		if len(b) < 4 {
			return nil, false
		}
		size := int(int32(binary.BigEndian.Uint32(b)))
		b = b[4:]
		if size == -1 {
			continue
		}
		if size < 0 || size > len(b) {
			return nil, false
		}
		v, ok := element(b[:size])
		if !ok {
			return nil, false
		}
		out[i], b = v, b[size:]
	}
	return out, true
}
