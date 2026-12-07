package httpdiff

import (
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
)

// Headers are the response headers compared exactly (G1.6), plus content-encoding for the gzip rule
// and www-authenticate for G1.8.
var Headers = []string{"content-type", "retry-after", "x-ignored-params", "content-disposition", "allow",
	"location", "content-encoding", "www-authenticate"}

// Side is one server under comparison. Labels and saved values persist across the whole run.
type Side struct {
	Name    string // "A" or "B"
	Kind    string // python | go
	BaseURL string

	labels map[string]string
	vars   map[string]string
}

func (s *Side) label(id string) string {
	key := strings.ToLower(id)
	if s.labels == nil {
		s.labels = map[string]string{}
	}
	if lb, ok := s.labels[key]; ok {
		return lb
	}
	lb := "U" + strconv.Itoa(len(s.labels)+1)
	s.labels[key] = lb
	return lb
}

// Config is one httpdiff run.
type Config struct {
	A, B     *Side
	Entries  []*Entry
	Rules    []Rule
	BasePath string    // prefix of every request path (BASE_PATH)
	T0       time.Time // exact mode: times as T0+<s>
	Rank     bool      // production mode: times as R<rank> within each body
	Ignore   []string  // key globs ignored in every body
	Client   *http.Client
}

// Observation is what one side answered to one entry; specdiff reads these.
type Observation struct {
	ID         string            `json:"id"`
	Side       string            `json:"side"`
	Kind       string            `json:"kind"`
	Method     string            `json:"method"`
	Path       string            `json:"path"` // without BASE_PATH and query
	BasePath   string            `json:"base_path,omitempty"`
	Query      []string          `json:"query,omitempty"` // parameter names in request order
	Status     int               `json:"status"`
	Headers    map[string]string `json:"headers,omitempty"`
	Body       json.RawMessage   `json:"body,omitempty"` // when the body is JSON
	BodySHA256 string            `json:"body_sha256"`
	Error      string            `json:"error,omitempty"`
}

// EntryDiff is one entry whose answers differ.
type EntryDiff struct {
	ID     string   `json:"id"`
	Source string   `json:"source"`
	Method string   `json:"method"`
	Path   string   `json:"path"`
	Diffs  []string `json:"diffs"`
}

// Report is the result of a run.
type Report struct {
	Requests     int            `json:"requests"`
	Differing    int            `json:"differing"`
	Diffs        []EntryDiff    `json:"diffs"`
	Msg422       int            `json:"msg_422_items"`
	Msg422Equal  int            `json:"msg_422_equal"`
	Observations []*Observation `json:"-"`
}

type answer struct {
	obs    *Observation
	status int
	header http.Header
	body   []byte
	err    error
}

var varRe = regexp.MustCompile(`\$\{([A-Za-z_][A-Za-z0-9_]*)\}`)

func (s *Side) expand(text string) (string, error) {
	var missing []string
	out := varRe.ReplaceAllStringFunc(text, func(m string) string {
		v, ok := s.vars[m[2:len(m)-1]]
		if !ok {
			missing = append(missing, m)
		}
		return v
	})
	if len(missing) > 0 {
		return "", fmt.Errorf("side %s: unset %s", s.Name, strings.Join(missing, ", "))
	}
	return out, nil
}

func (cfg *Config) send(ctx context.Context, s *Side, e *Entry) *answer {
	rawPath, rawQuery, _ := strings.Cut(e.Path, "?")
	obs := &Observation{ID: e.ID, Side: s.Name, Kind: s.Kind, Method: e.Method, BasePath: cfg.BasePath}
	a := &answer{obs: obs}
	fail := func(err error) *answer {
		a.err = err
		obs.Error = err.Error()
		return a
	}
	p, err := s.expand(rawPath)
	if err != nil {
		return fail(err)
	}
	obs.Path = p
	q, err := s.expand(rawQuery)
	if err != nil {
		return fail(err)
	}
	for kv := range strings.SplitSeq(q, "&") {
		if kv == "" {
			continue
		}
		k, _, _ := strings.Cut(kv, "=")
		if uk, err := url.QueryUnescape(k); err == nil {
			k = uk
		}
		obs.Query = append(obs.Query, k)
	}
	target := s.BaseURL + cfg.BasePath + p
	if q != "" {
		target += "?" + q
	}
	var body io.Reader
	var ctype string
	switch {
	case e.JSON != nil:
		t, err := s.expand(string(e.JSON))
		if err != nil {
			return fail(err)
		}
		body, ctype = strings.NewReader(t), "application/json"
	case e.Body != nil:
		t, err := s.expand(*e.Body)
		if err != nil {
			return fail(err)
		}
		body = strings.NewReader(t)
	}
	req, err := http.NewRequestWithContext(ctx, e.Method, target, body)
	if err != nil {
		return fail(err)
	}
	if ctype != "" {
		req.Header.Set("Content-Type", ctype)
	}
	for _, k := range slices.Sorted(func(yield func(string) bool) {
		for k := range e.Headers {
			if !yield(k) {
				return
			}
		}
	}) {
		v, err := s.expand(e.Headers[k])
		if err != nil {
			return fail(err)
		}
		req.Header.Set(k, v)
	}
	resp, err := cfg.Client.Do(req)
	if err != nil {
		return fail(err)
	}
	defer func() { _ = resp.Body.Close() }()
	raw, err := io.ReadAll(resp.Body)
	if err != nil {
		return fail(err)
	}
	if strings.EqualFold(resp.Header.Get("Content-Encoding"), "gzip") {
		zr, err := gzip.NewReader(bytes.NewReader(raw))
		if err != nil {
			return fail(fmt.Errorf("gzip body: %w", err))
		}
		if raw, err = io.ReadAll(zr); err != nil {
			return fail(fmt.Errorf("gzip body: %w", err))
		}
	}
	a.status, a.header, a.body = resp.StatusCode, resp.Header, raw
	obs.Status = resp.StatusCode
	obs.Headers = map[string]string{}
	for _, h := range Headers {
		if vs := resp.Header.Values(h); len(vs) > 0 {
			obs.Headers[h] = strings.ReplaceAll(strings.Join(vs, ", "), s.BaseURL, "{base}")
		}
	}
	sum := sha256.Sum256(raw)
	obs.BodySHA256 = hex.EncodeToString(sum[:])
	if isJSONType(resp.Header.Get("Content-Type")) && json.Valid(raw) {
		obs.Body = json.RawMessage(raw)
	}
	return a
}

func isJSONType(ct string) bool {
	mt, _, _ := strings.Cut(ct, ";")
	mt = strings.TrimSpace(strings.ToLower(mt))
	return mt == "application/json" || strings.HasSuffix(mt, "+json")
}

// Run replays every entry on A, then on B, and compares the two answers.
func Run(ctx context.Context, cfg *Config) (*Report, error) {
	if cfg.Client == nil {
		cfg.Client = NewClient()
	}
	rep := &Report{}
	for _, e := range cfg.Entries {
		if err := ctx.Err(); err != nil {
			return rep, err
		}
		a := cfg.send(ctx, cfg.A, e)
		b := cfg.send(ctx, cfg.B, e)
		rep.Requests++
		rep.Observations = append(rep.Observations, a.obs, b.obs)
		diffs := cfg.compare(e, a, b, rep)
		if len(diffs) > 0 {
			rep.Differing++
			rep.Diffs = append(rep.Diffs, EntryDiff{ID: e.ID, Source: e.Source, Method: e.Method, Path: e.Path, Diffs: diffs})
		}
	}
	return rep, nil
}

// NewClient does not follow redirects and does not ask for gzip on its own.
func NewClient() *http.Client {
	return &http.Client{
		Timeout:       2 * time.Minute,
		Transport:     &http.Transport{DisableCompression: true},
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
}

func (cfg *Config) compare(e *Entry, a, b *answer, rep *Report) []string {
	if a.err != nil || b.err != nil {
		var d []string
		if a.err != nil {
			d = append(d, "A: "+a.err.Error())
		}
		if b.err != nil {
			d = append(d, "B: "+b.err.Error())
		}
		return d
	}
	var diffs []string
	if a.status != b.status {
		diffs = append(diffs, fmt.Sprintf("status: A %d, B %d", a.status, b.status))
	}
	if a.status >= 500 && b.status >= 500 {
		return diffs
	}
	for _, h := range Headers {
		if av, bv := a.obs.Headers[h], b.obs.Headers[h]; av != bv {
			diffs = append(diffs, fmt.Sprintf("header %s: A %q, B %q", h, av, bv))
		}
	}
	if e.NoBody {
		return diffs
	}
	p, _, _ := strings.Cut(a.obs.Path, "?")
	byBytes := e.Bytes || strings.HasSuffix(p, "/openapi.json") || len(a.body) == 0 || len(b.body) == 0 ||
		!isJSONType(a.header.Get("Content-Type")) || !isJSONType(b.header.Get("Content-Type"))
	if byBytes {
		if !bytes.Equal(a.body, b.body) {
			diffs = append(diffs, fmt.Sprintf("body bytes: A %d bytes, B %d bytes, first difference at %d",
				len(a.body), len(b.body), firstDiff(a.body, b.body)))
		}
		return diffs
	}
	av, errA := decodeOrdered(a.body)
	bv, errB := decodeOrdered(b.body)
	if errA != nil || errB != nil {
		diffs = append(diffs, fmt.Sprintf("JSON body: A %v, B %v", errA, errB))
		return diffs
	}
	cfg.save(e, cfg.A, av)
	cfg.save(e, cfg.B, bv)
	if a.status == http.StatusUnprocessableEntity && b.status == http.StatusUnprocessableEntity {
		var ma, mb []string
		av, ma = reduce422(av)
		bv, mb = reduce422(bv)
		if len(ma) == len(mb) {
			rep.Msg422 += len(ma)
			for i := range ma {
				if ma[i] == mb[i] {
					rep.Msg422Equal++
				}
			}
		}
	}
	rules := rulesFor(cfg.Rules, e.Method, p)
	ignore := slices.Concat(cfg.Ignore, e.Ignore)
	na := &normalizer{side: cfg.A, t0: cfg.T0, rank: cfg.Rank, rules: rules, ignore: ignore}
	nb := &normalizer{side: cfg.B, t0: cfg.T0, rank: cfg.Rank, rules: rules, ignore: ignore}
	c := &comparer{}
	c.compare(na.normalize(na.prune(av, "")), nb.normalize(nb.prune(bv, "")), "")
	return append(diffs, c.diffs...)
}

func (cfg *Config) save(e *Entry, s *Side, v any) {
	if len(e.Save) == 0 {
		return
	}
	if s.vars == nil {
		s.vars = map[string]string{}
	}
	for name, p := range e.Save {
		if val, ok := lookup(v, p); ok {
			s.vars[name] = val
		}
	}
}

func firstDiff(a, b []byte) int {
	for i := range min(len(a), len(b)) {
		if a[i] != b[i] {
			return i
		}
	}
	return min(len(a), len(b))
}

// Write stores observations.jsonl, report.json and report.txt in dir.
func (r *Report) Write(dir string) error {
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	var obs bytes.Buffer
	for _, o := range r.Observations {
		b, err := json.Marshal(o)
		if err != nil {
			return err
		}
		obs.Write(b)
		obs.WriteByte('\n')
	}
	if err := os.WriteFile(filepath.Join(dir, "observations.jsonl"), obs.Bytes(), 0o644); err != nil {
		return err
	}
	b, err := json.MarshalIndent(r, "", "  ")
	if err != nil {
		return err
	}
	if err := os.WriteFile(filepath.Join(dir, "report.json"), append(b, '\n'), 0o644); err != nil {
		return err
	}
	return os.WriteFile(filepath.Join(dir, "report.txt"), []byte(r.Text()), 0o644)
}

// Text is the human-readable report.
func (r *Report) Text() string {
	var b strings.Builder
	for _, d := range r.Diffs {
		fmt.Fprintf(&b, "%s %s %s (%s)\n", d.ID, d.Method, d.Path, d.Source)
		for _, x := range d.Diffs {
			fmt.Fprintf(&b, "    %s\n", x)
		}
	}
	fmt.Fprintf(&b, "httpdiff: %d requests, %d differing", r.Requests, r.Differing)
	if r.Msg422 > 0 {
		fmt.Fprintf(&b, "; 422 msg equal %d/%d", r.Msg422Equal, r.Msg422)
	}
	b.WriteByte('\n')
	return b.String()
}
