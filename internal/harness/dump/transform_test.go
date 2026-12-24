package dump

import (
	"bytes"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/nkopylov/hindsight-go-port/internal/harness/jcs"
)

var testT0 = time.Date(2026, 3, 1, 9, 0, 0, 0, time.UTC)

func TestTransformTime(t *testing.T) {
	for _, c := range []struct {
		at   time.Time
		want string
	}{
		{testT0, "T0+0.000000"},
		{testT0.Add(86400 * time.Second), "T0+86400.000000"},
		{testT0.Add(1500 * time.Microsecond), "T0+0.001500"},
		{testT0.Add(-3600*time.Second - 250*time.Millisecond), "T0-3600.250000"},
		{time.Date(1, 1, 1, 0, 0, 0, 0, time.UTC), "T0-63907952400.000000"},
	} {
		if got := FormatTime(c.at, testT0); got != c.want {
			t.Errorf("FormatTime(%s) = %s, want %s", c.at, got, c.want)
		}
	}
}

func TestTransformISOTime(t *testing.T) {
	for in, want := range map[string]string{
		"2026-03-01T09:00:00+00:00":        "T0+0.000000",
		"2026-03-01T09:00:00Z":             "T0+0.000000",
		"2026-03-01 09:00:01.5+00":         "T0+1.500000",
		"2026-03-01T11:00:00+0200":         "T0+0.000000",
		"2026-03-01T10:00:00":              "T0+3600.000000",
		"2026-03-01T09:00:00.123456+00:00": "T0+0.123456",
	} {
		at, ok := ParseISOTime(in)
		if !ok {
			t.Errorf("ParseISOTime(%q) rejected", in)
			continue
		}
		if got := FormatTime(at, testT0); got != want {
			t.Errorf("%q → %s, want %s", in, got, want)
		}
	}
	for _, in := range []string{"2026-03-01", "on 2026-03-01T09:00:00Z", "2026-03-01T09:00", "yesterday"} {
		if _, ok := ParseISOTime(in); ok {
			t.Errorf("ParseISOTime(%q) accepted", in)
		}
	}
}

func TestTransformVector(t *testing.T) {
	if got := vectorBytes([]float32{1, -2}); !bytes.Equal(got, []byte{0, 0, 0x80, 0x3f, 0, 0, 0, 0xc0}) {
		t.Fatalf("vectorBytes = % x", got)
	}
	// python3 -c "import hashlib,struct;print(hashlib.sha256(struct.pack('<f',1.0)).hexdigest())"
	const want = "vec1:e00e5eb9444182f352323374ef4e08ebcb784725fdd4fd612d7730540b3e0c8c"
	if got := VectorDigest([]float32{1}); got != want {
		t.Fatalf("VectorDigest = %s, want %s", got, want)
	}
	if VectorDigest([]float32{1, 0}) == VectorDigest([]float32{1, float32(1e-45)}) {
		t.Fatal("digest ignores the last bit")
	}
}

func TestTransformErrorClass(t *testing.T) {
	for in, want := range map[string]string{
		"ValueError: bad json\n\nTraceback:\n  File \"x.py\"\nValueError: bad json": "ValueError",
		"TimeoutError": "TimeoutError",
		"asyncpg.exceptions.UniqueViolationError: duplicate key":                    "asyncpg.exceptions.UniqueViolationError",
		"Traceback (most recent call last):\n  File \"x\", line 1\nKeyError: 'a'\n": "KeyError",
		"orphaned batch_retain parent: no child sub-batches were persisted":         "orphaned batch_retain parent: no child sub-batches were persisted",
		"Operation timed out after 3600s":                                           "Operation timed out after 3600s",
		"RuntimeError:":                                                             "RuntimeError",
	} {
		if got := ErrorClass(in); got != want {
			t.Errorf("ErrorClass(%q) = %q, want %q", in, got, want)
		}
	}
}

func testRenderer(t *testing.T, labels map[string]string) *renderer {
	t.Helper()
	cfg, err := LoadConfig("../../../harness/dump/tables.yaml")
	if err != nil {
		t.Fatal(err)
	}
	return &renderer{cfg: cfg, t0: testT0, ids: func(k string) string {
		if lb, ok := labels[k]; ok {
			return lb
		}
		return "?"
	}}
}

func TestTransformJSON(t *testing.T) {
	const op = "0b6a3c3e-6f2e-4b0e-9a51-1c7a1c6d2e10"
	const mm = "mm-0123456789abcdef0123456789abcdef"
	r := testRenderer(t, map[string]string{op: "OP1", mm: "MM1", "bankuid:0123456789abcdef": "BK1"})
	in, err := jcs.Decode([]byte(`{
		"operation_id": "0B6A3C3E-6F2E-4B0E-9A51-1C7A1C6D2E10",
		"by_id": {"` + op + `": 1, "` + mm + `": [2.50, "x"]},
		"doc": "retain_` + op + `",
		"index": "idx_mu_emb_obsv_0123456789abcdef",
		"other": "11111111-2222-3333-4444-555555555555",
		"processing_ms": 12, "llm_duration": 1.5, "elapsed": 3, "worker_id": "h:1", "trace_id": "t", "span_id": "s",
		"recorded_at": "x", "nested": [{"total_ms": 1, "keep": "2026-03-01T09:00:02+00:00"}],
		"last_retry_error": "TimeoutError\n\nTraceback:\n...",
		"n": 1.0
	}`))
	if err != nil {
		t.Fatal(err)
	}
	got, err := jcs.Marshal(r.json(in))
	if err != nil {
		t.Fatal(err)
	}
	want := `{"by_id":{"MM1":[2.5,"x"],"OP1":1},"doc":"retain_OP1","index":"idx_mu_emb_obsv_BK1","last_retry_error":"TimeoutError",` +
		`"n":1,"nested":[{"keep":"T0+2.000000"}],"operation_id":"OP1","other":"?"}`
	if string(got) != want {
		t.Errorf("got  %s\nwant %s", got, want)
	}
}

func TestTransformValues(t *testing.T) {
	r := testRenderer(t, map[string]string{"0b6a3c3e-6f2e-4b0e-9a51-1c7a1c6d2e10": "MU1"})
	s := "0b6a3c3e-6f2e-4b0e-9a51-1c7a1c6d2e10"
	for _, c := range []struct {
		tr   string
		in   any
		want any
	}{
		{"", nil, nil},
		{TransformWorker, "host:123", "W"},
		{TransformErrorClass, "KeyError: 'x'\n\nTraceback:\n...", "KeyError"},
		{TransformInputCount, jsonValue{map[string]any{"input_count": json.Number("3"), "request": map[string]any{"a": "b"}}}, json.Number("3")},
		{TransformInputCount, jsonValue{map[string]any{"finish_reason": "stop"}}, nil},
		{TransformInputCount, jsonValue{[]any{}}, nil},
		{"", int64(42), json.Number("42")},
		{"", 0.1, 0.1},
		{"", true, true},
		{"", testT0, "T0+0.000000"},
		{"", infinity("infinity"), "infinity"},
		{"", vectorValue("vec2:ab"), "vec2:ab"},
		{"", label("H1"), "H1"},
		{"", []*string{&s, nil}, []any{"MU1", nil}},
		{"", "chunk alpha_retain_" + s + "_3", "chunk alpha_retain_MU1_3"},
	} {
		got, _ := jcs.Marshal(r.value(c.tr, c.in))
		want, _ := jcs.Marshal(c.want)
		if string(got) != string(want) {
			t.Errorf("value(%q, %v) = %s, want %s", c.tr, c.in, got, want)
		}
	}
}

func TestFailedEndIsMasked(t *testing.T) {
	for _, c := range []struct{ a, b, want string }{
		{`{"status":"failed","completed_at":null}`, `{"status":"failed","completed_at":"2026-01-01T00:00:00Z"}`, ""},
		{`{"status":"completed","completed_at":null}`, `{"status":"completed","completed_at":"2026-01-01T00:00:00Z"}`, "$.completed_at"},
	} {
		cfg := &Config{}
		t0 := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
		a, err := NormalizeResponse([]byte(c.a), nil, t0, cfg)
		if err != nil {
			t.Fatal(err)
		}
		b, err := NormalizeResponse([]byte(c.b), nil, t0, cfg)
		if err != nil {
			t.Fatal(err)
		}
		diffs := strings.Join(CompareResponses("GET /x", a, b, cfg), "\n")
		if (c.want == "") != (diffs == "") || !strings.Contains(diffs, c.want) {
			t.Errorf("%s and %s: %q", c.a, c.b, diffs)
		}
	}
}
