package admin

import (
	"bytes"
	"context"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
	"math/rand/v2"
	"testing"
	"time"

	"github.com/nkopylov/hindsight-go-port/internal/harness/oracle"
	"github.com/nkopylov/hindsight-go-port/internal/harness/oracle/oracletest"
)

type field struct {
	null bool
	data []byte
}

func encodeStream(ext []byte, tuples [][]field) []byte {
	b := bytes.Clone(copyBinarySignature)
	b = binary.BigEndian.AppendUint32(b, 0)
	b = binary.BigEndian.AppendUint32(b, uint32(len(ext)))
	b = append(b, ext...)
	for _, tup := range tuples {
		b = binary.BigEndian.AppendUint16(b, uint16(len(tup)))
		for _, f := range tup {
			if f.null {
				b = binary.BigEndian.AppendUint32(b, 0xffffffff)
				continue
			}
			b = binary.BigEndian.AppendUint32(b, uint32(len(f.data)))
			b = append(b, f.data...)
		}
	}
	return binary.BigEndian.AppendUint16(b, 0xffff)
}

func TestStripDropsFields(t *testing.T) {
	in := encodeStream([]byte("xy"), [][]field{
		{{data: []byte("a")}, {null: true}, {data: []byte("ccc")}},
		{{data: nil}, {data: []byte("b")}, {null: true}},
	})
	want := encodeStream([]byte("xy"), [][]field{
		{{data: []byte("a")}, {data: []byte("ccc")}},
		{{data: nil}, {null: true}},
	})
	got, err := StripBinaryCopyFields(in, RestorePlan{DroppedFieldIndices: []int{1}, SourceFieldCount: 3})
	if err != nil || !bytes.Equal(got, want) {
		t.Fatalf("got %x, %v\nwant %x", got, err, want)
	}
	same, err := StripBinaryCopyFields([]byte("junk"), RestorePlan{SourceFieldCount: 1})
	if err != nil || string(same) != "junk" {
		t.Fatalf("no dropped fields must return the input unchanged: %q %v", same, err)
	}
}

func negExt(n int32) []byte {
	b := bytes.Clone(copyBinarySignature)
	b = binary.BigEndian.AppendUint32(b, 0)
	b = binary.BigEndian.AppendUint32(b, uint32(n))
	return binary.BigEndian.AppendUint16(b, 0xffff)
}

func TestStripNegativeHeaderExtension(t *testing.T) {
	got, err := StripBinaryCopyFields(negExt(-21), RestorePlan{DroppedFieldIndices: []int{0}, SourceFieldCount: 1})
	if want := "5047434f50590aff0d0a0000000000ffffffebffff"; err != nil || hex.EncodeToString(got) != want {
		t.Fatalf("got %x, %v; want %s", got, err, want)
	}
}

func TestStripErrors(t *testing.T) {
	stream := encodeStream(nil, [][]field{{{data: []byte("a")}, {null: true}}})
	cases := []struct {
		data  []byte
		plan  RestorePlan
		class string
		msg   string
	}{
		{[]byte("PGCOPY"), RestorePlan{DroppedFieldIndices: []int{0}, SourceFieldCount: 2}, "ValueError", "Backup stream is not in PostgreSQL binary COPY format"},
		{stream, RestorePlan{DroppedFieldIndices: []int{0}, SourceFieldCount: 3}, "ValueError", "Backup stream tuple has 2 fields, manifest declares 3"},
		{stream[:len(stream)-1], RestorePlan{DroppedFieldIndices: []int{0}, SourceFieldCount: 2}, "error",
			"unpack_from requires a buffer of at least 32 bytes for unpacking 2 bytes at offset 30 (actual buffer size is 31)"},
		{negExt(-20), RestorePlan{DroppedFieldIndices: []int{0}, SourceFieldCount: 1}, "error", "not enough data to unpack 2 bytes at offset -1"},
		{negExt(-22), RestorePlan{DroppedFieldIndices: []int{0}, SourceFieldCount: 1}, "ValueError", "Backup stream tuple has -5377 fields, manifest declares 1"},
		{negExt(-41), RestorePlan{DroppedFieldIndices: []int{0}, SourceFieldCount: 1}, "error", "offset -22 out of range for 21-byte buffer"},
	}
	for i, c := range cases {
		_, err := StripBinaryCopyFields(c.data, c.plan)
		if err == nil || ErrorClass(err) != c.class || err.Error() != c.msg {
			t.Errorf("case %d: got %v (%s), want %s: %s", i, err, ErrorClass(err), c.class, c.msg)
		}
	}
}

func genStripCase(r *rand.Rand) (data []byte, dropped []int, sourceCount int) {
	nFields := r.IntN(6)
	sourceCount = nFields
	ext := make([]byte, r.IntN(3)*r.IntN(5))
	for i := range ext {
		ext[i] = byte(r.IntN(256))
	}
	var tuples [][]field
	for range r.IntN(5) {
		tup := make([]field, nFields)
		for j := range tup {
			if r.IntN(4) == 0 {
				tup[j].null = true
				continue
			}
			tup[j].data = make([]byte, r.IntN(9))
			for k := range tup[j].data {
				tup[j].data[k] = byte(r.IntN(256))
			}
		}
		tuples = append(tuples, tup)
	}
	data = encodeStream(ext, tuples)
	for i := range nFields + 1 {
		if r.IntN(3) == 0 {
			dropped = append(dropped, i)
		}
	}
	if r.IntN(4) == 0 && len(dropped) > 0 {
		dropped = append(dropped, dropped[0])
	}
	switch r.IntN(12) {
	case 0:
		sourceCount = nFields + 1 + r.IntN(2)
	case 1:
		data = data[:r.IntN(len(data))]
	case 2:
		data = append([]byte{'X'}, data...)
	case 3:
		if pos := copyBinaryHeaderLen + len(ext) + 2; len(tuples) > 0 && nFields > 0 && pos+4 <= len(data) {
			binary.BigEndian.PutUint32(data[pos:], uint32(int32(-2-r.IntN(40))))
		}
	case 4:
		dropped = nil
	case 5:
		binary.BigEndian.PutUint32(data[len(copyBinarySignature)+4:], uint32(int32(-1-r.IntN(len(data)+4))))
	}
	return data, dropped, sourceCount
}

func TestOracleStripBinaryCopyFields(t *testing.T) {
	pool := oracletest.Pool(t, oracle.Options{Procs: 4, Timeout: 5 * time.Minute})
	r := oracletest.Rand(t)
	n := max(oracletest.N(), 10000)
	type gen struct {
		data    []byte
		dropped []int
		count   int
	}
	gens := make([]gen, n)
	calls := make([]oracle.BatchCall, n)
	for i := range gens {
		d, dr, c := genStripCase(r)
		gens[i] = gen{d, dr, c}
		if dr == nil {
			dr = []int{}
		}
		calls[i] = oracle.BatchCall{Fn: "admin.strip_binary_copy_fields", Args: map[string]any{
			"data_hex": hex.EncodeToString(d), "dropped": dr, "source_field_count": c}}
	}
	res, err := pool.CallMany(context.Background(), calls, 200)
	if err != nil {
		t.Fatal(err)
	}
	mismatches, raised := 0, 0
	for i, rr := range res {
		g := gens[i]
		got, gerr := StripBinaryCopyFields(g.data, RestorePlan{DroppedFieldIndices: g.dropped, SourceFieldCount: g.count})
		var oe *oracle.Error
		switch {
		case rr.Err != nil:
			raised++
			if !errors.As(rr.Err, &oe) || gerr == nil || oe.Class != ErrorClass(gerr) || oe.Msg != gerr.Error() {
				mismatches++
				t.Errorf("case %d: python %v, go %v (%x)", i, rr.Err, gerr, g.data)
			}
		case gerr != nil:
			mismatches++
			t.Errorf("case %d: go %v, python answered (%x)", i, gerr, g.data)
		default:
			var want string
			if err := json.Unmarshal(rr.Raw, &want); err != nil || want != hex.EncodeToString(got) {
				mismatches++
				t.Errorf("case %d: python %s, go %x", i, rr.Raw, got)
			}
		}
		if mismatches >= 10 {
			t.Fatal("stopping after 10 mismatches")
		}
	}
	t.Logf("%d cases, %d raised in both, %d mismatches", n, raised, mismatches)
}
