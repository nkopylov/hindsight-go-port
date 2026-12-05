//go:build oracle

package pyiso

import (
	"context"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"math/rand/v2"
	"sort"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/nkopylov/hindsight-go-port/internal/harness/oracle"
	"github.com/nkopylov/hindsight-go-port/internal/harness/oracle/oracletest"
)

// dtOut is the oracle's _dt_out shape.
type dtOut struct {
	Y         int      `json:"y"`
	Mo        int      `json:"mo"`
	D         int      `json:"d"`
	H         int      `json:"h"`
	Mi        int      `json:"mi"`
	S         int      `json:"s"`
	US        int      `json:"us"`
	UTCOffset *float64 `json:"utcoffset_s"`
	TZName    *string  `json:"tzname"`
	ISO       string   `json:"iso"`
}

func toOut(d DateTime) dtOut {
	o := dtOut{Y: d.Year, Mo: d.Month, D: d.Day, H: d.Hour, Mi: d.Minute, S: d.Second, US: d.Microsecond,
		ISO: d.Isoformat()}
	if d.Aware {
		off, name := float64(d.OffsetUS)/1e6, d.TZName()
		o.UTCOffset, o.TZName = &off, &name
	}
	return o
}

// answer is a local result in the oracle's terms: an exception class and message, or a value.
type answer struct {
	class, msg string
	null       bool
	str        *string
	dt         *dtOut
}

func fromErr(err error) answer {
	switch e := err.(type) {
	case *Error:
		return answer{class: "ValueError", msg: e.Msg}
	case *HTTPError:
		return answer{class: "HTTPException", msg: fmt.Sprintf("%d: %s", e.Status, e.Detail)}
	}
	return answer{class: "go-error", msg: err.Error()}
}

func fromDT(d DateTime, err error) answer {
	if err != nil {
		return fromErr(err)
	}
	o := toOut(d)
	return answer{dt: &o}
}

func fromDTPtr(d *DateTime, err error) answer {
	if err == nil && d == nil {
		return answer{null: true}
	}
	if err != nil {
		return fromErr(err)
	}
	return fromDT(*d, nil)
}

type target struct {
	fn    string
	arg   string
	local func(s string) answer
}

var targets = map[string]target{
	"FromISOFormat": {"pyiso.fromisoformat", "text", func(s string) answer { return fromDT(FromISOFormat(s)) }},
	"ParseISODatetime": {"pyiso.parse_iso_datetime", "value", func(s string) answer {
		return fromDT(ParseISODatetime(s, "start_date"))
	}},
	"QueryTimestamp": {"pyiso.query_timestamp", "value", func(s string) answer {
		return fromDTPtr(ParseQueryTimestamp(s))
	}},
	"RetainTimestamp": {"pyiso.retain_timestamp", "value", func(s string) answer {
		d, unset, err := ValidateRetainTimestamp(s)
		if err == nil && unset {
			u := "unset"
			return answer{str: &u}
		}
		return fromDTPtr(d, err)
	}},
	"IsPlaceholderDate": {"pyiso.is_placeholder_date", "text", func(s string) answer {
		d, err := FromISOFormat(s)
		if err != nil {
			return fromErr(err)
		}
		b := "false"
		if IsPlaceholderDate(d) {
			b = "true"
		}
		return answer{str: &b}
	}},
}

func TestOracle(t *testing.T) {
	pool := oracletest.Pool(t, oracle.Options{})
	names := make([]string, 0, len(targets))
	for name := range targets {
		names = append(names, name)
	}
	sort.Strings(names)
	for _, name := range names {
		tg := targets[name]
		t.Run(name, func(t *testing.T) {
			r, n := oracletest.Rand(t), oracletest.N()
			inputs := make([]string, n)
			modes := make([]string, n)
			calls := make([]oracle.BatchCall, n)
			hexed := make([]bool, n)
			for i := range n {
				inputs[i], modes[i] = genInput(r)
				args := map[string]any{tg.arg: inputs[i]}
				if !utf8.ValidString(inputs[i]) {
					hexed[i] = true
					args = map[string]any{tg.arg + "_hex": hex.EncodeToString([]byte(inputs[i]))}
				}
				calls[i] = oracle.BatchCall{Fn: tg.fn, Args: args}
			}
			res, err := pool.CallMany(context.Background(), calls, 500)
			if err != nil {
				t.Fatalf("oracle: %v", err)
			}
			mismatches := 0
			modeCount, outcomes := map[string]int{}, map[string]int{}
			for i, want := range res {
				modeCount[modes[i]]++
				if hexed[i] {
					modeCount["surrogate"]++
				}
				if want.Err != nil {
					outcomes[outcome(want.Err, hexed[i])]++
				} else {
					outcomes["ok"]++
				}
				if msg := compare(want, tg.local(inputs[i]), hexed[i]); msg != "" {
					mismatches++
					if mismatches <= 20 {
						t.Errorf("case %d mode %s input %+q: %s", i, modes[i], inputs[i], msg)
					}
				}
			}
			t.Logf("target %s: %d cases, %d mismatches; python outcomes %s", name, n, mismatches, summary(outcomes))
			t.Logf("target %s modes: %s", name, summary(modeCount))
		})
	}
}

func compare(want oracle.Result, got answer, hexed bool) string {
	if want.Err != nil {
		if got.class == "" {
			return fmt.Sprintf("python raised %s: %q; go returned %+v", want.Err.Class, want.Err.Msg, got)
		}
		if hexed {
			got.msg = hex.EncodeToString([]byte(got.msg))
		}
		if got.class != want.Err.Class || got.msg != want.Err.Msg {
			return fmt.Sprintf("\npython %s: %q\n    go %s: %q", want.Err.Class, want.Err.Msg, got.class, got.msg)
		}
		return ""
	}
	if got.class != "" {
		return fmt.Sprintf("python returned %s; go raised %s: %q", want.Raw, got.class, got.msg)
	}
	switch {
	case got.null:
		if string(want.Raw) != "null" {
			return fmt.Sprintf("python %s; go null", want.Raw)
		}
	case got.str != nil:
		var w any
		_ = json.Unmarshal(want.Raw, &w)
		if fmt.Sprint(w) != *got.str {
			return fmt.Sprintf("python %s; go %q", want.Raw, *got.str)
		}
	default:
		var w dtOut
		if err := json.Unmarshal(want.Raw, &w); err != nil {
			return fmt.Sprintf("python %s: %v", want.Raw, err)
		}
		a, _ := json.Marshal(w)
		b, _ := json.Marshal(got.dt)
		if string(a) != string(b) {
			return fmt.Sprintf("\npython %s\n    go %s", a, b)
		}
	}
	return ""
}

// outcome buckets a Python error by class and the first words of its message.
func outcome(e *oracle.Error, hexed bool) string {
	msg := e.Msg
	if hexed {
		b, _ := hex.DecodeString(msg)
		msg = string(b)
	}
	msg = strings.TrimPrefix(msg, "400: ")
	msg = strings.TrimPrefix(msg, "Invalid query_timestamp format. Expected ISO format (e.g., '2023-05-30T23:40:00'): ")
	words := strings.Fields(msg)
	return e.Class + "(" + strings.Join(words[:min(2, len(words))], " ") + ")"
}

func summary(m map[string]int) string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	parts := make([]string, len(keys))
	for i, k := range keys {
		parts[i] = fmt.Sprintf("%s=%d", k, m[k])
	}
	return strings.Join(parts, " ")
}

// ---- input generator ------------------------------------------------------------------------

// noise holds the characters mutations insert; "\xed\xa0\x80" is the lone surrogate U+D800.
var noise = []string{
	"0", "1", "2", "5", "9", "-", ":", "T", "t", " ", "W", "Z", "z", "+", ".", ",", "_", "/", "\x00",
	"\t", "\n", "é", "日", "😀", " ", " ", "\xed\xa0\x80", "\xed\xbf\xbf", "\ufffd", "'", "\"", "\\", "\x7f",
}

func digits(r *rand.Rand, n int) string {
	b := make([]byte, n)
	for i := range b {
		b[i] = byte('0' + r.IntN(10))
	}
	return string(b)
}

func pick[T any](r *rand.Rand, xs ...T) T { return xs[r.IntN(len(xs))] }

func num2(r *rand.Rand, lo, hi int) string {
	switch r.IntN(16) {
	case 0:
		return digits(r, 2)
	case 1:
		return fmt.Sprintf("%02d", hi+r.IntN(3))
	default:
		return fmt.Sprintf("%02d", lo+r.IntN(hi-lo+1))
	}
}

func genYear(r *rand.Rand) string {
	switch r.IntN(8) {
	case 0:
		return pick(r, "0000", "0001", "9999", "0004", "2000", "1900", "2100", "9998", "0400")
	case 1:
		return digits(r, 4)
	default:
		return fmt.Sprintf("%04d", 1970+r.IntN(80))
	}
}

func genDate(r *rand.Rand) (string, string) {
	y := genYear(r)
	switch r.IntN(10) {
	case 0:
		return y + num2(r, 1, 12) + num2(r, 1, 28), "basic"
	case 1:
		return y + "-W" + num2(r, 1, 52), "week"
	case 2:
		return y + "W" + num2(r, 1, 52), "week-basic"
	case 3:
		return y + "-W" + num2(r, 1, 53) + "-" + fmt.Sprint(r.IntN(10)), "weekday"
	case 4:
		return y + "W" + num2(r, 1, 53) + fmt.Sprint(r.IntN(10)), "weekday-basic"
	case 5:
		return y + "-" + fmt.Sprintf("%03d", r.IntN(400)), "ordinal"
	default:
		return y + "-" + num2(r, 1, 12) + "-" + num2(r, 1, 31), "extended"
	}
}

func genFrac(r *rand.Rand) string {
	return pick(r, ".", ",") + digits(r, 1+r.IntN(9))
}

func genTime(r *rand.Rand) string {
	h, m, s := num2(r, 0, 23), num2(r, 0, 59), num2(r, 0, 59)
	switch r.IntN(12) {
	case 0:
		return h
	case 1:
		return h + ":" + m
	case 2:
		return h + m
	case 3:
		return h + m + s
	case 4:
		return h + m + s + genFrac(r)
	case 5:
		return h + ":" + m + ":" + s + ":" + digits(r, 1+r.IntN(4))
	case 6:
		return h + genFrac(r)
	case 7:
		return h + ":" + m + genFrac(r)
	case 8:
		return h + m + s + digits(r, 1+r.IntN(4))
	default:
		t := h + ":" + m + ":" + s
		if r.IntN(2) == 0 {
			t += genFrac(r)
		}
		return t
	}
}

func genTZ(r *rand.Rand) string {
	if r.IntN(4) == 0 {
		return pick(r, "Z", "z", "+00:00", "-00:00", "+00:00:00.5", "-00:00:00.000001", "+24:00", "-24:00",
			"+23:59:59.999999", "-23:59:59.999999", "+99:99:99.999999", "UTC", "+5", "+05:3")
	}
	sign := pick(r, "+", "-")
	h, m, s := num2(r, 0, 14), num2(r, 0, 59), num2(r, 0, 59)
	switch r.IntN(7) {
	case 0:
		return sign + h
	case 1:
		return sign + h + m
	case 2:
		return sign + h + ":" + m + ":" + s
	case 3:
		return sign + h + ":" + m + ":" + s + genFrac(r)
	case 4:
		return sign + h + m + s
	default:
		return sign + h + ":" + m
	}
}

func genValid(r *rand.Rand) (string, string) {
	d, mode := genDate(r)
	if r.IntN(5) == 0 {
		return d, mode + "/date"
	}
	sep := "T"
	switch r.IntN(10) {
	case 0:
		sep = " "
	case 1:
		sep = pick(r, noise...)
		mode += "/sep"
	case 2:
		sep = pick(r, "t", "x", "_", "0", "9", "-")
		mode += "/sep"
	}
	s := d + sep + genTime(r)
	if r.IntN(40) == 0 {
		s += "\x00" + pick(r, "", "junk", "+05:00", "Z")
	}
	if r.IntN(3) > 0 {
		s += genTZ(r)
	}
	return s, mode
}

func mutate(r *rand.Rand, s string) string {
	rs := splitChars(s)
	for k := 1 + r.IntN(3); k > 0; k-- {
		p := 0
		if len(rs) > 0 {
			p = r.IntN(len(rs) + 1)
		}
		c := pick(r, noise...)
		switch r.IntN(4) {
		case 0:
			if p < len(rs) {
				rs = append(rs[:p], rs[p+1:]...)
			}
		case 1:
			rs = append(rs[:p], append([]string{c}, rs[p:]...)...)
		case 2:
			if p < len(rs) {
				rs[p] = c
			}
		case 3:
			rs = rs[:p]
		}
	}
	return strings.Join(rs, "")
}

// splitChars splits s into code points, keeping a surrogatepass sequence whole.
func splitChars(s string) []string {
	var out []string
	for i := 0; i < len(s); {
		_, n := decodeChar(s[i:])
		out = append(out, s[i:i+n])
		i += n
	}
	return out
}

func genInput(r *rand.Rand) (string, string) {
	switch k := r.IntN(20); {
	case k == 0:
		var b strings.Builder
		for range r.IntN(14) {
			b.WriteString(pick(r, noise...))
		}
		return b.String(), "noise"
	case k == 1:
		return pick(r, "", "unset", "UNSET", "Unset", "unſet", "unKet", "Z", "ZZZZZZZ", "2024-01-01",
			"2024-01-01T00:00:00", "0001-01-01T00:00:00Z", "9999-12-31T23:59:59.999999Z", "0000-W01-1",
			"9999-W52-7", "2004-W53-7", "2005-W53-1", "2020-W53"), "fixed"
	case k < 7:
		s, mode := genValid(r)
		return mutate(r, s), mode + "/mutated"
	case k < 9:
		s, mode := genValid(r)
		return strings.ReplaceAll(s, "+00:00", "Z") + pick(r, "", "Z", "z"), mode + "/zulu"
	default:
		return genValid(r)
	}
}
