package dump

import (
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"math"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/nkopylov/hindsight-go-port/internal/harness/jcs"
)

var (
	// idPattern is the live-id pattern of hsreplay (14 §7.3); documents' retain_/file_ prefixes stay as text.
	idPattern        = regexp.MustCompile(`[0-9a-fA-F]{8}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{12}|\b(?:mm|kp|kf)-[0-9a-f]{32}\b`)
	hexIDPattern     = regexp.MustCompile(`[0-9a-f]{32}`)
	bankIndexPattern = regexp.MustCompile(`idx_mu_emb_(worl|expr|obsv)_([0-9a-f]{16})`)
	isoTimePattern   = regexp.MustCompile(`^(\d{4}-\d{2}-\d{2})[T ](\d{2}:\d{2}:\d{2}(?:\.\d{1,9})?)(Z|[+-]\d{2}(?::?\d{2})?)?$`)
	errorClassLine   = regexp.MustCompile(`^((?:[A-Za-z_][A-Za-z0-9_]*\.)*[A-Z][A-Za-z0-9_]*)(?::(?:\s|$)|$)`)
)

// FormatTime renders t relative to t0 as "T0+<seconds>.<6 digits>" (14 §8.3).
func FormatTime(t, t0 time.Time) string {
	d := t.UnixMicro() - t0.UnixMicro()
	sign := "+"
	if d < 0 {
		sign, d = "-", -d
	}
	return "T0" + sign + strconv.FormatInt(d/1e6, 10) + "." + leftPad(strconv.FormatInt(d%1e6, 10), 6)
}

func leftPad(s string, n int) string {
	if len(s) >= n {
		return s
	}
	return strings.Repeat("0", n-len(s)) + s
}

// ParseISOTime accepts a whole-string ISO-8601 timestamp as Python's isoformat and Postgres write it;
// a timestamp without an offset is read as UTC (the harness runs with TZ=UTC).
func ParseISOTime(s string) (time.Time, bool) {
	m := isoTimePattern.FindStringSubmatch(s)
	if m == nil {
		return time.Time{}, false
	}
	zone := m[3]
	switch {
	case zone == "":
		zone = "Z"
	case len(zone) == 3:
		zone += ":00"
	case len(zone) == 5:
		zone = zone[:3] + ":" + zone[3:]
	}
	t, err := time.Parse(time.RFC3339Nano, m[1]+"T"+m[2]+zone)
	return t, err == nil
}

// VectorDigest is "vec<n>:<sha256 of little-endian float32 bytes>" (14 §8.3).
func VectorDigest(v []float32) string {
	sum := sha256.Sum256(vectorBytes(v))
	return "vec" + strconv.Itoa(len(v)) + ":" + hex.EncodeToString(sum[:])
}

func vectorBytes(v []float32) []byte {
	b := make([]byte, 4*len(v))
	for i, f := range v {
		binary.LittleEndian.PutUint32(b[4*i:], math.Float32bits(f))
	}
	return b
}

// ErrorClass reduces an async_operations.error_message to its exception class (07 F9): the engine
// writes "<Class>: msg\n\nTraceback:\n…", the poller "<Class>: msg"; text that does not start with
// a class name is kept without its traceback.
func ErrorClass(s string) string {
	if i := strings.Index(s, "\n\nTraceback:\n"); i >= 0 {
		s = s[:i]
	}
	if i := strings.Index(s, "Traceback (most recent call last):"); i >= 0 {
		lines := strings.Split(strings.TrimRight(s[i:], "\n"), "\n")
		s = lines[len(lines)-1]
	}
	first, _, _ := strings.Cut(s, "\n")
	if m := errorClassLine.FindStringSubmatch(first); m != nil {
		return m[1]
	}
	return s
}

// renderer turns raw column values into their canonical JSON form. ids resolves a live id key
// (lower-cased UUID, (mm|kp|kf)-hex, or "bankuid:<hex16>") to its label.
type renderer struct {
	cfg *Config
	t0  time.Time
	ids func(key string) string
}

// str applies the id transforms to free text.
func (r *renderer) str(s string) string {
	s = bankIndexPattern.ReplaceAllStringFunc(s, func(m string) string {
		sub := bankIndexPattern.FindStringSubmatch(m)
		return "idx_mu_emb_" + sub[1] + "_" + r.ids(bankUIDKey(sub[2]))
	})
	s = idPattern.ReplaceAllStringFunc(s, func(m string) string { return r.ids(strings.ToLower(m)) })
	return r.hexIDs(s)
}

// hexIDs labels bare uuid.hex ids (32 hex digits outside a longer word or an "x-" prefix, e.g. a
// sync retain's operation_id in a webhook payload) under their dashed key.
func (r *renderer) hexIDs(s string) string {
	locs := hexIDPattern.FindAllStringIndex(s, -1)
	if locs == nil {
		return s
	}
	word := func(c byte) bool {
		return c == '_' || c == '-' || c >= '0' && c <= '9' || c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z'
	}
	var b strings.Builder
	last := 0
	for _, m := range locs {
		i, j := m[0], m[1]
		if i > 0 && word(s[i-1]) || j < len(s) && word(s[j]) {
			continue
		}
		h := s[i:j]
		b.WriteString(s[last:i])
		b.WriteString(r.ids(h[:8] + "-" + h[8:12] + "-" + h[12:16] + "-" + h[16:20] + "-" + h[20:]))
		last = j
	}
	b.WriteString(s[last:])
	return b.String()
}

func bankUIDKey(hex16 string) string { return "bankuid:" + hex16 }

// value renders one raw column value; tr is the column's configured transform.
func (r *renderer) value(tr string, v any) any {
	switch x := v.(type) {
	case nil:
		return nil
	case string:
		switch tr {
		case TransformWorker:
			return "W"
		case TransformErrorClass:
			x = ErrorClass(x)
		}
		return r.str(x)
	case time.Time:
		return FormatTime(x, r.t0)
	case infinity:
		return string(x)
	case int64:
		return json.Number(strconv.FormatInt(x, 10))
	case float64, bool:
		return x
	case jsonValue:
		if tr == TransformInputCount {
			obj, _ := x.v.(map[string]any)
			return r.json(obj["input_count"])
		}
		return r.json(x.v)
	case vectorValue:
		return string(x)
	case label:
		return string(x)
	case []*string:
		out := make([]any, len(x))
		for i, e := range x {
			if e != nil {
				out[i] = r.str(*e)
			}
		}
		return out
	default:
		panic("dump: unexpected raw value type")
	}
}

// json renders a decoded jsonb value: volatile keys dropped, error texts reduced, whole-string
// timestamps made relative to T0, ids labelled in keys and strings.
func (r *renderer) json(v any) any {
	switch x := v.(type) {
	case string:
		if t, ok := ParseISOTime(x); ok {
			return FormatTime(t, r.t0)
		}
		return r.str(x)
	case []any:
		out := make([]any, len(x))
		for i, e := range x {
			out[i] = r.json(e)
		}
		return out
	case map[string]any:
		out := make(map[string]any, len(x))
		for _, k := range jcs.SortedKeys(x) {
			if r.cfg.volatileKey(k) {
				continue
			}
			e := x[k]
			if s, ok := e.(string); ok && r.cfg.errorClassKey(k) {
				e = ErrorClass(s)
			}
			rendered := r.json(e)
			r.cfg.sortUnordered(k, rendered)
			out[r.str(k)] = rendered
		}
		maskFailedEnd(out)
		return out
	default:
		return x
	}
}

// maskFailedEnd hides whether a failed operation has an end time: Hindsight leaves it out in some cases (P2-FC-8).
func maskFailedEnd(o map[string]any) {
	if _, ok := o["completed_at"]; ok && o["status"] == "failed" {
		o["completed_at"] = "<failed>"
	}
}

// Raw value types besides nil, string, time.Time, int64, float64, bool and []*string.
type (
	jsonValue   struct{ v any }
	vectorValue string
	infinity    string
	label       string // an own id already replaced by its label (history tables)
)
