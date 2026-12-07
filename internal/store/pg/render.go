package pg

import (
	"fmt"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/nkopylov/hindsight-go-port/internal/pyfmt"
	"github.com/nkopylov/hindsight-go-port/internal/pyjson"
)

// Record is a result row with the values asyncpg would hand the store: integers as int64, float4
// widened from float32, timestamptz in UTC, timestamp naive (pyfmt.Naive), uuid as uuid.UUID,
// json/jsonb and types without a codec (vector, tsvector) as their text, numeric as Decimal,
// arrays as []any. The pool's exec mode returns text; in binary, tsvector stays pgtype.TSVector.
type Record struct {
	names  []string
	values []any
}

func (r Record) Names() []string { return r.names }
func (r Record) Values() []any   { return r.values }

// Get is the value of the first column called name; it panics when there is none.
func (r Record) Get(name string) any {
	for i, n := range r.names {
		if n == name {
			return r.values[i]
		}
	}
	panic(fmt.Sprintf("store/pg: no column %q", name))
}

// CollectRecords reads all rows and closes them.
func CollectRecords(rows pgx.Rows) ([]Record, error) {
	defer rows.Close()
	fds := rows.FieldDescriptions()
	names := make([]string, len(fds))
	for i, fd := range fds {
		names[i] = fd.Name
	}
	var out []Record
	for rows.Next() {
		vals, err := rows.Values()
		if err != nil {
			return nil, err
		}
		raw := rows.RawValues()
		rec := Record{names: names, values: make([]any, len(vals))}
		for i, fd := range fds {
			if rec.values[i], err = pyValue(fd, vals[i], raw[i]); err != nil {
				return nil, fmt.Errorf("column %s: %w", fd.Name, err)
			}
		}
		out = append(out, rec)
	}
	return out, rows.Err()
}

func pyValue(fd pgconn.FieldDescription, v any, raw []byte) (any, error) {
	if raw == nil {
		return nil, nil
	}
	switch fd.DataTypeOID {
	case pgtype.JSONOID:
		return string(raw), nil
	case pgtype.JSONBOID:
		if fd.Format == pgtype.BinaryFormatCode && len(raw) > 0 {
			raw = raw[1:]
		}
		return string(raw), nil
	case pgtype.NumericOID:
		return numeric(fd.Format, raw)
	case pgtype.TSVectorOID:
		if fd.Format == pgtype.TextFormatCode {
			return string(raw), nil
		}
	case pgtype.TimestampOID:
		if t, ok := v.(time.Time); ok {
			return time.Date(t.Year(), t.Month(), t.Day(), t.Hour(), t.Minute(), t.Second(), t.Nanosecond(), pyfmt.Naive), nil
		}
	}
	return normalize(v), nil
}

func normalize(v any) any {
	switch x := v.(type) {
	case int16:
		return int64(x)
	case int32:
		return int64(x)
	case float32:
		return float64(x)
	case time.Time:
		return x.UTC()
	case [16]byte:
		return uuid.UUID(x)
	case []any:
		out := make([]any, len(x))
		for i, e := range x {
			out[i] = normalize(e)
		}
		return out
	}
	return v
}

// Iso is v.isoformat() for a timestamp value, or nil for NULL.
func Iso(v any) any {
	if t, ok := v.(time.Time); ok {
		return pyfmt.Isoformat(t)
	}
	return nil
}

// IsoOrEmpty is v.isoformat(), or "" for NULL.
func IsoOrEmpty(v any) string {
	if t, ok := v.(time.Time); ok {
		return pyfmt.Isoformat(t)
	}
	return ""
}

// PydanticDatetime is a datetime as pydantic writes it in JSON mode: isoformat, with "Z" for a
// zero UTC offset.
func PydanticDatetime(t time.Time) string {
	s := pyfmt.Isoformat(t)
	if t.Location() != pyfmt.Naive {
		if _, off := t.Zone(); off == 0 {
			return strings.TrimSuffix(s, "+00:00") + "Z"
		}
	}
	return s
}

// ParseJSON decodes a json/jsonb column value: NULL stays nil, text that does not parse comes
// back unchanged, anything else is returned as is.
func ParseJSON(v any) any {
	s, ok := v.(string)
	if !ok {
		return v
	}
	out, err := pyjson.LoadsString(s)
	if err != nil {
		return s
	}
	return out
}
