package admin

import (
	"bytes"
	"context"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
	"math/rand/v2"
	"slices"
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

// stripChunks runs WriteStrippedCopy over data and returns what each Write carried.
func stripChunks(data []byte, plan RestorePlan, chunkSize int) ([][]byte, error) {
	var w chunkRecorder
	err := WriteStrippedCopy(&w, bytes.NewReader(data), plan, chunkSize)
	return w.chunks, err
}

type chunkRecorder struct{ chunks [][]byte }

func (c *chunkRecorder) Write(p []byte) (int, error) {
	c.chunks = append(c.chunks, bytes.Clone(p))
	return len(p), nil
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
	got, err := stripChunks(in, RestorePlan{DroppedFieldIndices: []int{1}, SourceFieldCount: 3}, 1<<20)
	if err != nil || len(got) != 1 || !bytes.Equal(got[0], want) {
		t.Fatalf("got %x, %v\nwant %x", got, err, want)
	}
}

// Restore rewrites the stream in pieces; where the pieces split must not change the bytes.
func TestStrippedCopyIsTheSameWhateverTheChunkSize(t *testing.T) {
	rows := [][]field{
		{{data: []byte("a")}, {data: []byte("drop-me")}, {data: []byte("keep")}},
		{{data: bytes.Repeat([]byte("b"), 1000)}, {null: true}, {null: true}},
		{{data: []byte("c")}, {data: []byte{}}, {data: []byte("x")}},
	}
	var kept [][]field
	for _, r := range rows {
		kept = append(kept, []field{r[0], r[2]})
	}
	want := encodeStream(nil, kept)
	plan := RestorePlan{Columns: []string{"id", "kept"}, DroppedFieldIndices: []int{1}, SourceFieldCount: 3}
	for _, size := range []int{1, 7, 1 << 20} {
		chunks, err := stripChunks(encodeStream(nil, rows), plan, size)
		if got := bytes.Join(chunks, nil); err != nil || !bytes.Equal(got, want) {
			t.Fatalf("chunk size %d: got %x, %v", size, got, err)
		}
		if size == 1 && len(chunks) != len(rows)+1 {
			t.Errorf("chunk size 1: %d writes, want one per tuple and the trailer", len(chunks))
		}
	}
}

// A cut-off backup member fails restore loudly instead of loading half a table.
func TestStrippedCopyRejectsATruncatedStream(t *testing.T) {
	stream := encodeStream(nil, [][]field{{{data: []byte("a")}, {data: []byte("b")}}})
	_, err := stripChunks(stream[:len(stream)-5], RestorePlan{Columns: []string{"id"}, DroppedFieldIndices: []int{1}, SourceFieldCount: 2}, 1<<20)
	if err == nil || ErrorClass(err) != "ValueError" || err.Error() != "Backup stream ends mid-tuple" {
		t.Fatalf("err %v", err)
	}
}

func negExt(n int32) []byte {
	b := bytes.Clone(copyBinarySignature)
	b = binary.BigEndian.AppendUint32(b, 0)
	b = binary.BigEndian.AppendUint32(b, uint32(n))
	return binary.BigEndian.AppendUint16(b, 0xffff)
}

func TestStripErrors(t *testing.T) {
	stream := encodeStream(nil, [][]field{{{data: []byte("a")}, {null: true}}})
	negField := encodeStream(nil, [][]field{{{data: []byte("a")}}})
	binary.BigEndian.PutUint32(negField[copyBinaryHeaderLen+2:], uint32(0xfffffffb))
	cases := []struct {
		data []byte
		plan RestorePlan
		msg  string
	}{
		{[]byte("PGCOPY"), RestorePlan{DroppedFieldIndices: []int{0}, SourceFieldCount: 2}, "Backup stream ends mid-tuple"},
		{append([]byte("X"), stream...), RestorePlan{DroppedFieldIndices: []int{0}, SourceFieldCount: 2}, "Backup stream is not in PostgreSQL binary COPY format"},
		{stream, RestorePlan{DroppedFieldIndices: []int{0}, SourceFieldCount: 3}, "Backup stream tuple has 2 fields, manifest declares 3"},
		{stream, RestorePlan{SourceFieldCount: 3}, "Backup stream tuple has 2 fields, manifest declares 3"},
		{stream[:len(stream)-1], RestorePlan{DroppedFieldIndices: []int{0}, SourceFieldCount: 2}, "Backup stream ends mid-tuple"},
		{negExt(-1), RestorePlan{DroppedFieldIndices: []int{0}, SourceFieldCount: 1}, "Backup stream ends mid-tuple"},
		{negExt(-22), RestorePlan{DroppedFieldIndices: []int{0}, SourceFieldCount: 1}, "Backup stream ends mid-tuple"},
		{negField, RestorePlan{DroppedFieldIndices: []int{0}, SourceFieldCount: 1}, "Backup stream ends mid-tuple"},
	}
	for i, c := range cases {
		_, err := stripChunks(c.data, c.plan, 1<<20)
		if err == nil || ErrorClass(err) != "ValueError" || err.Error() != c.msg {
			t.Errorf("case %d: got %v (%s), want ValueError: %s", i, err, ErrorClass(err), c.msg)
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

func TestOracleIterStrippedCopy(t *testing.T) {
	pool := oracletest.Pool(t, oracle.Options{Procs: 4, Timeout: 5 * time.Minute})
	r := oracletest.Rand(t)
	n := max(oracletest.N(), 10000)
	type gen struct {
		data      []byte
		dropped   []int
		count     int
		chunkSize int
	}
	gens := make([]gen, n)
	calls := make([]oracle.BatchCall, n)
	for i := range gens {
		d, dr, c := genStripCase(r)
		g := gen{d, dr, c, 1 + r.IntN(40)}
		if r.IntN(4) == 0 {
			g.chunkSize = 1 << 20
		}
		gens[i] = g
		if dr == nil {
			dr = []int{}
		}
		calls[i] = oracle.BatchCall{Fn: "admin.iter_stripped_copy", Args: map[string]any{
			"data_hex": hex.EncodeToString(d), "dropped": dr, "source_field_count": c, "chunk_size": g.chunkSize}}
	}
	res, err := pool.CallMany(context.Background(), calls, 200)
	if err != nil {
		t.Fatal(err)
	}
	mismatches, raised := 0, 0
	for i, rr := range res {
		g := gens[i]
		chunks, gerr := stripChunks(g.data, RestorePlan{DroppedFieldIndices: g.dropped, SourceFieldCount: g.count}, g.chunkSize)
		got := make([]string, len(chunks))
		for j, c := range chunks {
			got[j] = hex.EncodeToString(c)
		}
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
			var want []string
			if err := json.Unmarshal(rr.Raw, &want); err != nil || !slices.Equal(want, got) {
				mismatches++
				t.Errorf("case %d: python %s, go %q", i, rr.Raw, got)
			}
		}
		if mismatches >= 10 {
			t.Fatal("stopping after 10 mismatches")
		}
	}
	t.Logf("%d cases, %d raised in both, %d mismatches", n, raised, mismatches)
}
