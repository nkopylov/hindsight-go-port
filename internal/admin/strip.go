package admin

import (
	"bytes"
	"encoding/binary"
	"errors"
	"fmt"
)

var copyBinarySignature = []byte("PGCOPY\n\xff\r\n\x00")

const copyBinaryHeaderLen = 11 + 8

// RestorePlan is how one table's binary COPY stream is replayed onto the target: Columns is the
// target column list in stream order, DroppedFieldIndices the source fields the target lacks.
type RestorePlan struct {
	Columns             []string
	DroppedFieldIndices []int
	SourceFieldCount    int
}

// ValueError is a malformed stream or an incompatible backup.
type ValueError struct{ Msg string }

func (e *ValueError) Error() string { return e.Msg }

// StructError is a read outside the stream.
type StructError struct{ Msg string }

func (e *StructError) Error() string { return e.Msg }

func unpackFrom(data []byte, size, offset int) ([]byte, error) {
	if offset < 0 {
		if offset+size > 0 {
			return nil, &StructError{Msg: fmt.Sprintf("not enough data to unpack %d bytes at offset %d", size, offset)}
		}
		if offset+len(data) < 0 {
			return nil, &StructError{Msg: fmt.Sprintf("offset %d out of range for %d-byte buffer", offset, len(data))}
		}
		offset += len(data)
	}
	if offset+size > len(data) {
		return nil, &StructError{Msg: fmt.Sprintf("unpack_from requires a buffer of at least %d bytes for unpacking %d bytes at offset %d (actual buffer size is %d)",
			offset+size, size, offset, len(data))}
	}
	return data[offset : offset+size], nil
}

// pySlice is data[start:stop] where a negative index counts from the end and indices clamp to the buffer.
func pySlice(data []byte, start, stop int) []byte {
	n := len(data)
	norm := func(i int) int {
		if i < 0 {
			i += n
			if i < 0 {
				i = 0
			}
		}
		return min(i, n)
	}
	start, stop = norm(start), norm(stop)
	if start >= stop {
		return nil
	}
	return data[start:stop]
}

// StripBinaryCopyFields drops plan.DroppedFieldIndices from every tuple of a binary COPY stream.
func StripBinaryCopyFields(data []byte, plan RestorePlan) ([]byte, error) {
	if len(plan.DroppedFieldIndices) == 0 {
		return data, nil
	}
	if !bytes.HasPrefix(data, copyBinarySignature) {
		return nil, &ValueError{Msg: "Backup stream is not in PostgreSQL binary COPY format"}
	}
	b, err := unpackFrom(data, 4, len(copyBinarySignature)+4)
	if err != nil {
		return nil, err
	}
	pos := copyBinaryHeaderLen + int(int32(binary.BigEndian.Uint32(b)))
	out := bytes.Clone(pySlice(data, 0, pos))

	dropped := map[int]bool{}
	for _, i := range plan.DroppedFieldIndices {
		dropped[i] = true
	}
	kept := plan.SourceFieldCount - len(dropped)
	for {
		b, err := unpackFrom(data, 2, pos)
		if err != nil {
			return nil, err
		}
		fieldCount := int(int16(binary.BigEndian.Uint16(b)))
		pos += 2
		if fieldCount == -1 {
			out = binary.BigEndian.AppendUint16(out, 0xffff)
			break
		}
		if fieldCount != plan.SourceFieldCount {
			return nil, &ValueError{Msg: fmt.Sprintf("Backup stream tuple has %d fields, manifest declares %d", fieldCount, plan.SourceFieldCount)}
		}
		out = binary.BigEndian.AppendUint16(out, uint16(int16(kept)))
		for index := range fieldCount {
			b, err := unpackFrom(data, 4, pos)
			if err != nil {
				return nil, err
			}
			length := int(int32(binary.BigEndian.Uint32(b)))
			pos += 4
			var payload []byte
			if length != -1 {
				payload = pySlice(data, pos, pos+length)
			}
			pos += max(length, 0)
			if dropped[index] {
				continue
			}
			out = binary.BigEndian.AppendUint32(out, uint32(int32(length)))
			out = append(out, payload...)
		}
	}
	return out, nil
}

// ErrorClass is the error class name the admin CLI reports for an error from this package, or "".
func ErrorClass(err error) string {
	var ve *ValueError
	var se *StructError
	var ke *KeyError
	switch {
	case errors.As(err, &ve):
		return "ValueError"
	case errors.As(err, &se):
		return "error"
	case errors.As(err, &ke):
		return "KeyError"
	}
	return ""
}
