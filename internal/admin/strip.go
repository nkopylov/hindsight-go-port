package admin

import (
	"bytes"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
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

var errMidTuple = &ValueError{Msg: "Backup stream ends mid-tuple"}

// copyExact copies n bytes of src to dst; a negative n or a short src is a stream that ends mid-tuple.
func copyExact(dst io.Writer, src io.Reader, n int64) error {
	if n < 0 {
		return errMidTuple
	}
	if _, err := io.CopyN(dst, src, n); err != nil {
		if errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) {
			return errMidTuple
		}
		return err
	}
	return nil
}

// WriteStrippedCopy writes the binary COPY stream of src to dst with plan.DroppedFieldIndices
// removed from every tuple, in writes of about chunkSize bytes, so memory stays bounded by the
// largest field rather than the table.
func WriteStrippedCopy(dst io.Writer, src io.Reader, plan RestorePlan, chunkSize int) error {
	var out bytes.Buffer
	if err := copyExact(&out, src, copyBinaryHeaderLen); err != nil {
		return err
	}
	if !bytes.HasPrefix(out.Bytes(), copyBinarySignature) {
		return &ValueError{Msg: "Backup stream is not in PostgreSQL binary COPY format"}
	}
	extLen := int32(binary.BigEndian.Uint32(out.Bytes()[len(copyBinarySignature)+4:]))
	if err := copyExact(&out, src, int64(extLen)); err != nil {
		return err
	}
	dropped := map[int]bool{}
	for _, i := range plan.DroppedFieldIndices {
		dropped[i] = true
	}
	kept := plan.SourceFieldCount - len(dropped)
	var word [4]byte
	for {
		if _, err := io.ReadFull(src, word[:2]); err != nil {
			return midTuple(err)
		}
		fieldCount := int(int16(binary.BigEndian.Uint16(word[:2])))
		if fieldCount == -1 {
			out.Write(word[:2])
			break
		}
		if fieldCount != plan.SourceFieldCount {
			return &ValueError{Msg: fmt.Sprintf("Backup stream tuple has %d fields, manifest declares %d", fieldCount, plan.SourceFieldCount)}
		}
		out.Write(binary.BigEndian.AppendUint16(nil, uint16(int16(kept))))
		for index := range fieldCount {
			if _, err := io.ReadFull(src, word[:]); err != nil {
				return midTuple(err)
			}
			length := int32(binary.BigEndian.Uint32(word[:]))
			var payload io.Writer = &out
			if dropped[index] {
				payload = io.Discard
			} else {
				out.Write(word[:])
			}
			if length != -1 {
				if err := copyExact(payload, src, int64(length)); err != nil {
					return err
				}
			}
		}
		if out.Len() >= chunkSize {
			if _, err := dst.Write(out.Bytes()); err != nil {
				return err
			}
			out.Reset()
		}
	}
	_, err := dst.Write(out.Bytes())
	return err
}

func midTuple(err error) error {
	if errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) {
		return errMidTuple
	}
	return err
}

// ErrorClass is the error class name the admin CLI reports for an error from this package, or "".
func ErrorClass(err error) string {
	var ve *ValueError
	var ke *KeyError
	switch {
	case errors.As(err, &ve):
		return "ValueError"
	case errors.As(err, &ke):
		return "KeyError"
	}
	return ""
}
