//go:build oracle

package apiresp

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"math"
	"math/rand/v2"
	"os"
	"reflect"
	"slices"
	"sort"
	"strconv"
	"strings"
	"testing"

	"github.com/nkopylov/hindsight-go-port/internal/harness/oracle"
	"github.com/nkopylov/hindsight-go-port/internal/harness/oracle/oracletest"
	"github.com/nkopylov/hindsight-go-port/internal/pyjson"
)

type pyModel struct {
	Kind   string   `json:"kind"`
	Extra  *string  `json:"extra"`
	Fields []string `json:"fields"`
	Route  bool     `json:"route"`
}

// TestOracleShapes: for every response schema of the phase-1 routes, the reference builds a
// pydantic instance and serializes it the FastAPI way; Go decodes those bytes into the generated
// struct and must encode the same bytes back.
func TestOracleShapes(t *testing.T) {
	spec := loadSchemas(t)
	names := phase1Schemas(t, spec)
	pool := oracletest.Pool(t, oracle.Options{})
	ctx := context.Background()

	var models map[string]pyModel
	if err := pool.CallInto(ctx, "apiresp.models", map[string]any{}, &models); err != nil {
		t.Fatal(err)
	}
	var objects []string
	for _, name := range names {
		py, ok := models[strings.TrimSuffix(name, "-Output")]
		if !ok {
			t.Errorf("%s: no reference class", name)
			continue
		}
		if py.Kind == "enum" {
			continue
		}
		v := New(name)
		if v == nil {
			t.Errorf("%s: no generated type", name)
			continue
		}
		_, open := reflect.TypeOf(v).Elem().FieldByName("Extra")
		if want := py.Extra != nil && *py.Extra == "allow"; open != want {
			t.Errorf("%s: Go open row %v, reference extra=%v", name, open, py.Extra)
		}
		objects = append(objects, name)
	}

	r := oracletest.Rand(t)
	g := &gen{r: r, spec: spec, models: models}
	type tcase struct {
		schema, mode string
		value        []byte
	}
	var cases []tcase
	for _, name := range objects {
		for _, mode := range []string{"full", "nulls"} {
			g.mode = mode
			cases = append(cases, tcase{name, mode, g.ref(name, 0)})
		}
		g.mode = "random"
		for range oracletest.N() {
			cases = append(cases, tcase{name, "random", g.ref(name, 0)})
		}
	}
	calls := make([]oracle.BatchCall, len(cases))
	for i, c := range cases {
		calls[i] = oracle.BatchCall{Fn: "apiresp.dump", Args: json.RawMessage(
			`{"schema":` + jq(c.schema) + `,"value":` + string(c.value) + `}`)}
	}
	res, err := pool.CallMany(ctx, calls, 200)
	if err != nil {
		t.Fatal(err)
	}
	perSchema := map[string][2]int{}
	bad := 0
	for i, c := range cases {
		n := perSchema[c.schema]
		n[0]++
		if err := checkCase(c.schema, res[i]); err != nil {
			n[1]++
			if bad++; bad <= 20 {
				t.Errorf("%s (%s): %v\n  value: %s", c.schema, c.mode, err, c.value)
			}
		}
		perSchema[c.schema] = n
	}
	for _, name := range objects {
		n := perSchema[name]
		t.Logf("%-36s cases %6d  mismatches %d", name, n[0], n[1])
	}
	t.Logf("%d schemas, %d cases, %d mismatches; time shapes: %v", len(objects), len(cases), bad, g.timeShapes())
	if bad > 0 {
		t.Fatalf("%d mismatches", bad)
	}
}

func checkCase(schema string, res oracle.Result) error {
	if res.Err != nil {
		return res.Err
	}
	var py string
	if err := json.Unmarshal(res.Raw, &py); err != nil {
		return err
	}
	v := New(schema)
	if err := json.Unmarshal([]byte(py), v); err != nil {
		return fmt.Errorf("decode: %v\n  python: %s", err, py)
	}
	out, err := Marshal(v)
	if err != nil {
		return fmt.Errorf("encode: %v\n  python: %s", err, py)
	}
	if !bytes.Equal(out, []byte(py)) {
		return fmt.Errorf("bytes differ\n  python: %s\n  go:     %s", py, out)
	}
	return nil
}

func loadSchemas(t *testing.T) *pyjson.OrderedMap {
	t.Helper()
	b, err := os.ReadFile("../../../testdata/openapi/served.json")
	if err != nil {
		t.Fatal(err)
	}
	doc, err := pyjson.Loads(b)
	if err != nil {
		t.Fatal(err)
	}
	return get(get(doc, "components"), "schemas").(*pyjson.OrderedMap)
}

// phase1Schemas is the closure of the response models of the phase-1 routes in docs/routes.tsv.
func phase1Schemas(t *testing.T, schemas *pyjson.OrderedMap) []string {
	t.Helper()
	b, err := os.ReadFile("../../../docs/routes.tsv")
	if err != nil {
		t.Fatal(err)
	}
	var roots []string
	for _, line := range strings.Split(strings.TrimSpace(string(b)), "\n")[1:] {
		f := strings.Split(line, "\t")
		if f[8] == "1" && f[7] != "" && !slices.Contains(roots, f[7]) {
			roots = append(roots, f[7])
		}
	}
	var seen []string
	var walk func(v any)
	walk = func(v any) {
		switch x := v.(type) {
		case *pyjson.OrderedMap:
			if ref, ok := x.Get("$ref"); ok {
				name := refName(ref.(string))
				if !slices.Contains(seen, name) {
					seen = append(seen, name)
					walk(get(schemas, name))
				}
			}
			for _, e := range x.All() {
				walk(e)
			}
		case []any:
			for _, e := range x {
				walk(e)
			}
		}
	}
	for _, r := range roots {
		if !slices.Contains(seen, r) {
			seen = append(seen, r)
			walk(get(schemas, r))
		}
	}
	sort.Strings(seen)
	return seen
}

func get(v any, k string) any {
	m, ok := v.(*pyjson.OrderedMap)
	if !ok {
		return nil
	}
	x, _ := m.Get(k)
	return x
}

func refName(ref string) string { return ref[strings.LastIndexByte(ref, '/')+1:] }

func jq(s string) string {
	b, err := json.Marshal(s)
	if err != nil {
		panic(err)
	}
	return string(b)
}

// gen writes random instances of response schemas as decode_tags JSON: floats as {"$f64": bits},
// datetimes as {"$datetime": parts}. Mode "full" sets every field to a non-null value, "nulls"
// sets every nullable field to null, "random" mixes, leaves out optional fields and adds extra
// keys to open rows.
type gen struct {
	r      *rand.Rand
	spec   *pyjson.OrderedMap
	models map[string]pyModel
	mode   string
	shapes map[string]int
}

func (g *gen) timeShapes() map[string]int { return g.shapes }

func (g *gen) ref(name string, depth int) []byte {
	s := get(g.spec, name)
	if props, ok := get(s, "properties").(*pyjson.OrderedMap); ok {
		return g.object(name, s, props, depth)
	}
	return g.value(s, depth)
}

func (g *gen) object(name string, s any, props *pyjson.OrderedMap, depth int) []byte {
	required, _ := get(s, "required").([]any)
	var b bytes.Buffer
	b.WriteByte('{')
	n := 0
	key := func(k string) {
		if n > 0 {
			b.WriteByte(',')
		}
		n++
		b.WriteString(jq(k))
		b.WriteByte(':')
	}
	for k, p := range props.All() {
		if g.mode == "random" && !slices.Contains(required, any(k)) && g.r.IntN(5) == 0 {
			continue
		}
		key(k)
		b.Write(g.value(p, depth+1))
	}
	if py := g.models[strings.TrimSuffix(name, "-Output")]; g.mode == "random" && py.Extra != nil && *py.Extra == "allow" {
		for range g.r.IntN(4) {
			k := g.extraKey(props)
			if k == "" {
				continue
			}
			key(k)
			b.Write(g.anyValue(depth + 1))
		}
	}
	b.WriteByte('}')
	return b.Bytes()
}

func (g *gen) extraKey(props *pyjson.OrderedMap) string {
	cands := []string{"extra", "zeta", "a", "Text", "ID", "x_col", "ключ", "😀", "", "id ", "_"}
	k := cands[g.r.IntN(len(cands))]
	if g.r.IntN(3) == 0 {
		k = g.str()
	}
	if _, clash := props.Get(k); clash {
		return ""
	}
	return k
}

func (g *gen) value(s any, depth int) []byte {
	if ref, ok := get(s, "$ref").(string); ok {
		return g.ref(refName(ref), depth)
	}
	if anyOf, ok := get(s, "anyOf").([]any); ok {
		var branches []any
		nullable := false
		for _, a := range anyOf {
			if get(a, "type") == "null" {
				nullable = true
				continue
			}
			branches = append(branches, a)
		}
		if nullable && (g.mode == "nulls" || g.mode == "random" && g.r.IntN(3) == 0 || depth > 5) {
			return []byte("null")
		}
		return g.value(branches[g.r.IntN(len(branches))], depth)
	}
	if c, ok := get(s, "const").(string); ok {
		return []byte(jq(c))
	}
	if enum, ok := get(s, "enum").([]any); ok {
		return []byte(jq(enum[g.r.IntN(len(enum))].(string)))
	}
	switch get(s, "type") {
	case "string":
		if get(s, "format") == "date-time" {
			return g.datetime()
		}
		return []byte(jq(g.str()))
	case "integer":
		return []byte(strconv.FormatInt(g.integer(s), 10))
	case "number":
		return g.float()
	case "boolean":
		return []byte(strconv.FormatBool(g.r.IntN(2) == 0))
	case "array":
		return g.array(func() []byte { return g.value(get(s, "items"), depth+1) }, depth)
	case "object":
		ap := get(s, "additionalProperties")
		if ap == nil || ap == true {
			return g.anyDict(depth)
		}
		return g.dict(func() []byte { return g.value(ap, depth+1) }, depth)
	case nil:
		return g.anyValue(depth)
	}
	panic(fmt.Sprintf("schema not generated: %v", s))
}

func (g *gen) count(depth int) int {
	switch {
	case depth > 5:
		return 0
	case g.mode == "random":
		return g.r.IntN(4)
	}
	return 1 + g.r.IntN(2)
}

func (g *gen) array(item func() []byte, depth int) []byte {
	var parts [][]byte
	for range g.count(depth) {
		parts = append(parts, item())
	}
	return append(append([]byte{'['}, bytes.Join(parts, []byte{','})...), ']')
}

func (g *gen) dict(item func() []byte, depth int) []byte {
	var parts [][]byte
	for range g.count(depth) {
		parts = append(parts, append([]byte(jq(g.str())+":"), item()...))
	}
	return append(append([]byte{'{'}, bytes.Join(parts, []byte{','})...), '}')
}

func (g *gen) anyDict(depth int) []byte {
	return g.dict(func() []byte { return g.anyValue(depth + 1) }, depth)
}

func (g *gen) anyValue(depth int) []byte {
	k := g.r.IntN(9)
	if depth > 4 {
		k = g.r.IntN(6)
	}
	switch k {
	case 0:
		return []byte("null")
	case 1:
		return []byte(strconv.FormatBool(g.r.IntN(2) == 0))
	case 2:
		return []byte(jq(g.str()))
	case 3:
		if g.r.IntN(8) == 0 {
			return []byte("1" + strings.Repeat("0", 18+g.r.IntN(30)))
		}
		return []byte(strconv.FormatInt(g.integer(nil), 10))
	case 4:
		return g.float()
	case 5:
		return g.datetime()
	case 6, 7:
		return g.anyDict(depth)
	}
	return g.array(func() []byte { return g.anyValue(depth + 1) }, depth)
}

var interesting = []string{"", "a", "alive", "Привет, мир", "日本語", "😀👨‍👩‍👧", "line\u2028sep\u2029", "<b>&amp;</b>",
	"quote \" back \\ slash /", "\x00\x01\x1b\x1f\x7f\u0080\u009f", "tab\tcr\r\nlf\nff\fbs\b", "é́ ß İ", "\ufeff\u200b", "None", "N/A"}

func (g *gen) str() string {
	if g.r.IntN(3) == 0 {
		return interesting[g.r.IntN(len(interesting))]
	}
	ranges := [][2]rune{{0x20, 0x7e}, {0x20, 0x7e}, {0, 0x1f}, {0x7f, 0xff}, {0x400, 0x4ff}, {0x4e00, 0x4fff},
		{0x2000, 0x206f}, {0x1f300, 0x1f64f}, {0xe000, 0xfffd}, {0x10000, 0x10ffff}}
	var sb strings.Builder
	for range g.r.IntN(12) {
		rg := ranges[g.r.IntN(len(ranges))]
		sb.WriteRune(rg[0] + g.r.Int32N(rg[1]-rg[0]+1))
	}
	return sb.String()
}

func (g *gen) integer(s any) int64 {
	lo, hi := int64(math.MinInt64), int64(math.MaxInt64)
	if v, ok := get(s, "minimum").(float64); ok {
		lo = int64(v)
	}
	if v, ok := get(s, "maximum").(float64); ok {
		hi = int64(v)
	}
	if lo > math.MinInt64 || hi < math.MaxInt64 {
		return lo + g.r.Int64N(min(hi-lo+1, 1<<40))
	}
	switch g.r.IntN(4) {
	case 0:
		return g.r.Int64N(10)
	case 1:
		return g.r.Int64N(1<<20) - 1<<19
	case 2:
		return []int64{math.MaxInt64, math.MinInt64, -1, 1 << 53, 1<<53 + 1}[g.r.IntN(5)]
	}
	return int64(g.r.Uint64())
}

var specialFloats = []float64{0, math.Copysign(0, -1), 1, -1, 0.1, 0.30000000000000004, 1e15, 1e16, 9999999999999998,
	1e-5, 1e-4, 1.5e-7, 123456789012345680000, 5e-324, math.MaxFloat64, math.Inf(1), math.Inf(-1), math.NaN(), 0.5, 2.5, 1e21, 1e22}

func (g *gen) float() []byte {
	var f float64
	switch g.r.IntN(4) {
	case 0:
		f = specialFloats[g.r.IntN(len(specialFloats))]
	case 1:
		f = math.Float64frombits(g.r.Uint64())
	case 2:
		f = float64(g.r.IntN(2000)-1000) / float64([]int{1, 10, 100, 1000}[g.r.IntN(4)])
	default:
		f = g.r.NormFloat64() * math.Pow(10, float64(g.r.IntN(44)-22))
	}
	return fmt.Appendf(nil, `{"$f64":"%016x"}`, math.Float64bits(f))
}

var offsets = []string{"utc", "utc", "fixed:+00:00", "fixed:+05:30", "fixed:-03:30", "fixed:+01:02:05", "fixed:-01:02:05",
	"fixed:-00:00:30", "fixed:+00:00:59", "fixed:+23:59", "fixed:-12:00", "zone:Europe/Berlin", "zone:America/St_Johns", ""}

func (g *gen) datetime() []byte {
	y := 1970 + g.r.IntN(130)
	if g.r.IntN(10) == 0 {
		y = 1 + g.r.IntN(9999)
	}
	us := 0
	if g.r.IntN(2) == 0 {
		us = g.r.IntN(1000000)
		if g.r.IntN(4) == 0 {
			us = []int{1, 10, 120000, 999999}[g.r.IntN(4)]
		}
	}
	tz := offsets[g.r.IntN(len(offsets))]
	if (y == 1 || y == 9999) && tz != "utc" {
		tz = "utc"
	}
	if g.shapes == nil {
		g.shapes = map[string]int{}
	}
	shape := "Z"
	switch {
	case tz == "":
		shape = "naive"
	case tz != "utc" && tz != "fixed:+00:00":
		shape = "offset"
	}
	if us != 0 {
		shape += "+us"
	}
	g.shapes[shape]++
	tzJSON := "null"
	if tz != "" {
		tzJSON = jq(tz)
	}
	return fmt.Appendf(nil, `{"$datetime":{"y":%d,"mo":%d,"d":%d,"h":%d,"mi":%d,"s":%d,"us":%d,"tz":%s}}`,
		y, 1+g.r.IntN(12), 1+g.r.IntN(28), g.r.IntN(24), g.r.IntN(60), g.r.IntN(60), us, tzJSON)
}

// TestOracleBankConfigDeprecatedKey: the reference's model validator against
// AddDeprecatedPageTriggerKey on configs with and without the renamed key.
func TestOracleBankConfigDeprecatedKey(t *testing.T) {
	pool := oracletest.Pool(t, oracle.Options{})
	r := oracletest.Rand(t)
	keys := []string{"page_default_trigger", "knowledge_page_default_trigger", "retain_chunk_size", "a", "z"}
	vals := []string{`null`, `1`, `"x"`, `{"mode":"full","n":[1,"b"]}`, `true`}
	dict := func() string {
		var parts []string
		for _, i := range r.Perm(len(keys))[:r.IntN(len(keys)+1)] {
			parts = append(parts, jq(keys[i])+":"+vals[r.IntN(len(vals))])
		}
		return "{" + strings.Join(parts, ",") + "}"
	}
	var inputs []string
	var calls []oracle.BatchCall
	for range max(oracletest.N()/10, 50) {
		in := `{"bank_id":"b","config":` + dict() + `,"overrides":` + dict() + `}`
		inputs = append(inputs, in)
		calls = append(calls, oracle.BatchCall{Fn: "apiresp.dump", Args: json.RawMessage(`{"schema":"BankConfigResponse","value":` + in + `}`)})
	}
	res, err := pool.CallMany(context.Background(), calls, 100)
	if err != nil {
		t.Fatal(err)
	}
	bad := 0
	for i, in := range inputs {
		var py string
		if res[i].Err != nil || json.Unmarshal(res[i].Raw, &py) != nil {
			t.Fatalf("%s: %v", in, res[i].Err)
		}
		var v BankConfigResponse
		if err := json.Unmarshal([]byte(in), &v); err != nil {
			t.Fatal(err)
		}
		v.AddDeprecatedPageTriggerKey()
		if out, _ := Marshal(v); string(out) != py {
			if bad++; bad <= 10 {
				t.Errorf("input  %s\n  python %s\n  go     %s", in, py, out)
			}
		}
	}
	t.Logf("%d cases, %d mismatches", len(inputs), bad)
}
