package openaicompat

import (
	"fmt"
	"math"
	"net/http"
	"net/mail"
	"strconv"
	"strings"
	"time"
	"unicode"

	"github.com/nkopylov/hindsight-go-port/internal/llm"
	"github.com/nkopylov/hindsight-go-port/internal/pyfmt"
	"github.com/nkopylov/hindsight-go-port/internal/pyjson"
	"github.com/nkopylov/hindsight-go-port/internal/pyre"
)

// apiStatus is a non-2xx answer as the SDK sees it: Body is the decoded JSON body (its "error"
// member when it has one) or the stripped text.
type apiStatus struct {
	code    int
	headers http.Header
	body    any
	text    string
}

// StatusClass is the openai exception class of an HTTP status.
func StatusClass(code int) string {
	switch {
	case code == 400:
		return "BadRequestError"
	case code == 401:
		return "AuthenticationError"
	case code == 403:
		return "PermissionDeniedError"
	case code == 404:
		return "NotFoundError"
	case code == 409:
		return "ConflictError"
	case code == 422:
		return "UnprocessableEntityError"
	case code == 429:
		return "RateLimitError"
	case code >= 500:
		return "InternalServerError"
	}
	return "APIStatusError"
}

func newAPIStatus(code int, headers http.Header, raw []byte) (*apiStatus, *llm.StatusError) {
	text := pyfmt.Strip(string(raw))
	s := &apiStatus{code: code, headers: headers, text: text, body: text}
	msg := fmt.Sprintf("Error code: %d", code)
	if v, err := pyjson.LoadsString(text); err == nil {
		s.body = v
		if m, ok := v.(*pyjson.OrderedMap); ok {
			if e, ok := m.Get("error"); ok {
				s.body = e
			}
			if m, ok := s.body.(*pyjson.OrderedMap); ok {
				if message, ok := get(m, "message").(string); ok && message != "" {
					msg += " - " + message
				}
			}
		}
	}
	return s, &llm.StatusError{Status: code, Class: StatusClass(code), Msg: msg}
}

// bodyText is the body as the rate-limit parser reads it: JSON containers dumped, anything else
// as str(), stripped.
func (s *apiStatus) bodyText() string {
	switch s.body.(type) {
	case *pyjson.OrderedMap, []any:
		out, err := pyjson.Dumps(s.body, pyjson.Options{DefaultStr: true})
		if err == nil {
			return out
		}
	case nil:
		return s.text
	}
	if !truthy(s.body) {
		return ""
	}
	return pyfmt.Strip(pyStr(s.body))
}

func (s *apiStatus) summary() string {
	b := s.bodyText()
	if pyfmt.Len(b) > 400 {
		b = pyfmt.Slice(b, 0, 400) + "...TRUNCATED"
	}
	if b == "" {
		b = "<no body>"
	}
	return fmt.Sprintf("HTTP %d: %s", s.code, b)
}

var (
	resetAtRe = pyre.MustCompile(`(?i)\breset at\s+` +
		`(?P<reset_at>\d{4}-\d{2}-\d{2}[ T]\d{2}:\d{2}:\d{2}(?:\s*(?:Z|[+-]\d{2}:?\d{2}))?)`)
	windowRe = pyre.MustCompile(`(?i)\b(?:for|in|wait)\s+(?P<amount>\d+)\s*(?P<unit>second|minute|hour|day)s?\b`)
	goDurRe  = pyre.MustCompile(`(?P<amount>\d+(?:\.\d+)?)(?P<unit>ms|s|m|h|d)`)
	goUnits  = map[string]float64{"ms": 0.001, "s": 1, "m": 60, "h": 3600, "d": 86400}
)

// maxTime is datetime.max in UTC; later instants overflow.
var maxTime = time.Date(9999, 12, 31, 23, 59, 59, 999999000, time.UTC)

// overflowError is the OverflowError a reset beyond datetime.max raises.
type overflowError struct{}

func (overflowError) Error() string   { return "date value out of range" }
func (overflowError) PyClass() string { return "OverflowError" }

func addSeconds(now time.Time, secs float64) (time.Time, error) {
	if math.IsInf(secs, 0) || math.IsNaN(secs) || secs > maxTime.Sub(now).Seconds()+1 {
		return time.Time{}, overflowError{}
	}
	t := now.Add(time.Duration(math.Round(secs*1e6)) * time.Microsecond)
	if t.After(maxTime) {
		return time.Time{}, overflowError{}
	}
	return t, nil
}

// pyFloat is float(s) for the forms upstreams send.
func pyFloat(s string) (float64, bool) {
	s = pyfmt.Strip(s)
	if s == "" || strings.ContainsAny(s, "xXpP") {
		return 0, false
	}
	f, err := strconv.ParseFloat(strings.ReplaceAll(s, "_", ""), 64)
	if err != nil && !strings.Contains(err.Error(), "value out of range") {
		return 0, false
	}
	return f, true
}

// pyInt is int() of a run of Unicode decimal digits.
func pyInt(s string) float64 {
	var n float64
	for _, r := range s {
		n = n*10 + float64(digitValue(r))
	}
	return n
}

func digitValue(r rune) int {
	if r >= '0' && r <= '9' {
		return int(r - '0')
	}
	for _, rg := range unicode.Nd.R16 {
		if r >= rune(rg.Lo) && r <= rune(rg.Hi) {
			return int(r-rune(rg.Lo)) % 10
		}
	}
	for _, rg := range unicode.Nd.R32 {
		if r >= rune(rg.Lo) && r <= rune(rg.Hi) {
			return int(r-rune(rg.Lo)) % 10
		}
	}
	return 0
}

func parseGoDuration(text string) (float64, bool) {
	total, pos := 0.0, 0
	text = pyfmt.Strip(text)
	for _, m := range goDurRe.FindIter(text, 0, -1) {
		if m.Start != pos {
			break
		}
		amount, _ := m.Group(1)
		unit, _ := m.Group(2)
		f, ok := pyFloat(asciiDigits(amount))
		if !ok {
			break
		}
		total += f * goUnits[unit]
		pos = m.End
	}
	return total, pos != 0
}

func asciiDigits(s string) string {
	var b strings.Builder
	for _, r := range s {
		if pyre.IsDigit(r) {
			b.WriteByte(byte('0' + digitValue(r)))
		} else {
			b.WriteRune(r)
		}
	}
	return b.String()
}

func parseRetryAfter(value string, now time.Time) (*time.Time, error) {
	raw := pyfmt.Strip(value)
	if raw == "" {
		return nil, nil
	}
	if secs, ok := pyFloat(raw); ok && secs >= 0 {
		t, err := addSeconds(now, secs)
		if err != nil {
			return nil, err
		}
		return &t, nil
	}
	t, err := mail.ParseDate(raw)
	if err != nil {
		return nil, nil
	}
	t = t.UTC()
	return &t, nil
}

// parseResetAt reads the matched reset time as an ISO date-time with spaces turned into "T".
// One single-byte character may sit between the seconds and the offset; a naive time is local.
func parseResetAt(value string) *time.Time {
	raw := strings.ReplaceAll(pyfmt.Strip(value), " ", "T")
	if strings.HasSuffix(raw, "Z") {
		raw = raw[:len(raw)-1] + "+00:00"
	} else if n := len(raw); n >= 5 && (raw[n-5] == '+' || raw[n-5] == '-') && allASCIIDigits(raw[n-4:]) {
		raw = raw[:n-2] + ":" + raw[n-2:]
	}
	if len(raw) < 19 || !allASCIIDigits(raw[0:4]+raw[5:7]+raw[8:10]+raw[11:13]+raw[14:16]+raw[17:19]) ||
		raw[4] != '-' || raw[7] != '-' || raw[10] != 'T' || raw[13] != ':' || raw[16] != ':' {
		return nil
	}
	loc := time.Local
	zone := raw[19:]
	if len(zone) >= 2 && zone[0] != '+' && zone[0] != '-' && zone[0] < 0x80 && (zone[1] == '+' || zone[1] == '-') {
		zone = zone[1:]
	}
	switch {
	case zone == "":
	case len(zone) == 6 && (zone[0] == '+' || zone[0] == '-') && zone[3] == ':' && allASCIIDigits(zone[1:3]+zone[4:6]):
		h, _ := strconv.Atoi(zone[1:3])
		m, _ := strconv.Atoi(zone[4:6])
		if h > 23 || m > 59 {
			return nil
		}
		off := h*3600 + m*60
		if zone[0] == '-' {
			off = -off
		}
		loc = time.FixedZone("", off)
	default:
		return nil
	}
	t, err := time.ParseInLocation("2006-01-02T15:04:05", raw[:19], loc)
	if err != nil {
		return nil
	}
	t = t.UTC()
	return &t
}

func allASCIIDigits(s string) bool {
	for i := 0; i < len(s); i++ {
		if s[i] < '0' || s[i] > '9' {
			return false
		}
	}
	return s != ""
}

func retryAfterInBody(body any) (float64, bool) {
	if s, ok := body.(string); ok {
		v, err := pyjson.LoadsString(s)
		if err != nil {
			return 0, false
		}
		body = v
	}
	return walkRetryAfter(body, 0)
}

func walkRetryAfter(node any, depth int) (float64, bool) {
	if depth > 4 {
		return 0, false
	}
	switch x := node.(type) {
	case *pyjson.OrderedMap:
		for k, v := range x.All() {
			if lk := pyfmt.Lower(k); lk != "retry_after" && lk != "retryafter" {
				continue
			}
			var secs float64
			switch n := v.(type) {
			case string:
				f, ok := pyFloat(n)
				if !ok {
					continue
				}
				secs = f
			case int64, float64, bool:
				secs = float64(intOrFloat(n))
			default:
				continue
			}
			if secs > 0 {
				return secs, true
			}
		}
		for _, v := range x.All() {
			if s, ok := walkRetryAfter(v, depth+1); ok {
				return s, true
			}
		}
	case []any:
		for _, v := range x {
			if s, ok := walkRetryAfter(v, depth+1); ok {
				return s, true
			}
		}
	}
	return 0, false
}

func intOrFloat(v any) float64 {
	switch n := v.(type) {
	case int64:
		return float64(n)
	case float64:
		return n
	case bool:
		if n {
			return 1
		}
	}
	return 0
}

// retryAt is the latest reset the answer announces: Retry-After, the x-ratelimit-reset-*
// durations, and, when Retry-After is absent, a hint in the body (a reset time, a numeric
// retry_after field, or "try again in N units").
func retryAt(s *apiStatus, now time.Time) (*time.Time, error) {
	var candidates []time.Time
	futureRetryAfter := false
	ra := s.headers.Get("Retry-After")
	if t, err := parseRetryAfter(ra, now); err != nil {
		return nil, err
	} else if t != nil && t.After(now) {
		candidates = append(candidates, *t)
		futureRetryAfter = true
	}
	var resets []float64
	for _, key := range []string{"x-ratelimit-reset-requests", "x-ratelimit-reset-tokens"} {
		if vs := s.headers.Values(key); len(vs) > 0 {
			if secs, ok := parseGoDuration(strings.Join(vs, ", ")); ok && secs > 0 {
				resets = append(resets, secs)
			}
		}
	}
	if len(resets) > 0 {
		m := resets[0]
		for _, r := range resets[1:] {
			m = max(m, r)
		}
		t, err := addSeconds(now, m)
		if err != nil {
			return nil, err
		}
		candidates = append(candidates, t)
	}

	text := s.bodyText()
	var bodyAt *time.Time
	if m := resetAtRe.Search(text, 0); m != nil {
		v, _ := m.Group(1)
		if t := parseResetAt(v); t != nil && t.After(now) {
			bodyAt = t
		}
	}
	if bodyAt == nil {
		if secs, ok := retryAfterInBody(s.body); ok {
			t, err := addSeconds(now, secs)
			if err != nil {
				return nil, err
			}
			bodyAt = &t
		}
	}
	if bodyAt == nil {
		if m := windowRe.Search(text, 0); m != nil {
			amount, _ := m.Group(1)
			unit, _ := m.Group(2)
			secs := pyInt(amount) * map[string]float64{"second": 1, "minute": 60, "hour": 3600, "day": 86400}[pyfmt.Lower(unit)]
			t, err := addSeconds(now, secs)
			if err != nil {
				return nil, err
			}
			if t.After(now) {
				bodyAt = &t
			}
		}
	}
	if bodyAt != nil && !futureRetryAfter {
		candidates = append(candidates, *bodyAt)
	}
	if len(candidates) == 0 {
		return nil, nil
	}
	best := candidates[0]
	for _, c := range candidates[1:] {
		if c.After(best) {
			best = c
		}
	}
	return &best, nil
}

// quotaDefer turns a 429 whose reset lies beyond maxBackoff into a RateLimitResetError.
func (l *LLM) quotaDefer(s *apiStatus, scope string, maxBackoff float64) error {
	if s.code != 429 {
		return nil
	}
	at, err := retryAt(s, l.now().UTC())
	if err != nil || at == nil {
		return err
	}
	if at.Sub(l.now().UTC()).Seconds() <= maxBackoff {
		return nil
	}
	return &llm.RateLimitResetError{RetryAt: *at, Msg: fmt.Sprintf("Provider quota exhausted (%s/%s, scope=%s); retry at %s: %s",
		l.opts.Provider, l.opts.Model, scope, pyfmt.Isoformat(*at), s.summary())}
}
