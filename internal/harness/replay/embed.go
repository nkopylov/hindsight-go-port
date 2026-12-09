package replay

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"net/http"
	"os"
	"path/filepath"
	"strings"

	"github.com/nkopylov/hindsight-go-port/internal/harness/jcs"
)

// EmbRecord is emb/<key>.json: the upstream answer for one text (14 §7.4, §7.8).
type EmbRecord struct {
	Key        string          `json:"key"`
	Params     json.RawMessage `json:"params"` // JCS of the request body without input
	TextSHA256 string          `json:"text_sha256"`
	Text       *string         `json:"text,omitempty"` // omitted for private corpora
	Model      string          `json:"model"`          // model named in the upstream answer
	Embedding  json.RawMessage `json:"embedding"`      // base64 float32 string as sent, or the decimal array verbatim
	Decimal    bool            `json:"decimal,omitempty"`
	Usage      json.RawMessage `json:"usage,omitempty"`
}

func embPath(dir, key string) string { return filepath.Join(dir, "emb", key+".json") }

// LoadEmb reads emb/<key>.json; a missing file yields (nil, nil).
func LoadEmb(dir, key string) (*EmbRecord, error) {
	data, err := os.ReadFile(embPath(dir, key))
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var rec EmbRecord
	if err := json.Unmarshal(data, &rec); err != nil {
		return nil, fmt.Errorf("%s: %w", embPath(dir, key), err)
	}
	if rec.Key != key {
		return nil, fmt.Errorf("%s: key field %q does not match file name", embPath(dir, key), rec.Key)
	}
	if rec.Params, err = jcs.Canonicalize(rec.Params); err != nil {
		return nil, fmt.Errorf("%s: params: %w", embPath(dir, key), err)
	}
	return &rec, nil
}

// SaveEmb writes emb/<key>.json atomically.
func SaveEmb(dir string, rec *EmbRecord) error {
	var b bytes.Buffer
	enc := json.NewEncoder(&b)
	enc.SetEscapeHTML(false)
	enc.SetIndent("", "  ")
	if err := enc.Encode(rec); err != nil {
		return err
	}
	return writeFileAtomic(embPath(dir, rec.Key), b.Bytes())
}

// embRequest is a /v1/embeddings body split into per-text keys.
type embRequest struct {
	params    map[string]any // body without input
	paramsJCS []byte
	texts     []string
	keys      []string
}

func parseEmbRequest(body []byte) (*embRequest, error) {
	v, err := jcs.Decode(body)
	if err != nil {
		return nil, fmt.Errorf("embeddings body: %w", err)
	}
	obj, ok := v.(map[string]any)
	if !ok {
		return nil, errors.New("embeddings body: not a JSON object")
	}
	for _, f := range []string{"endpoint", "text"} {
		if _, ok := obj[f]; ok {
			return nil, fmt.Errorf("embeddings body: field %q collides with the key object", f)
		}
	}
	req := &embRequest{params: obj}
	switch in := obj["input"].(type) {
	case string:
		req.texts = []string{in}
	case []any:
		for _, e := range in {
			s, ok := e.(string)
			if !ok {
				return nil, errors.New("embeddings body: only string inputs are supported")
			}
			req.texts = append(req.texts, s)
		}
	default:
		return nil, errors.New("embeddings body: input must be a string or a list of strings")
	}
	if len(req.texts) == 0 {
		return nil, errors.New("embeddings body: empty input")
	}
	delete(obj, "input")
	if req.paramsJCS, err = jcs.Marshal(obj); err != nil {
		return nil, err
	}
	for _, t := range req.texts {
		m := maps.Clone(obj)
		m["endpoint"], m["text"] = "embeddings", t
		k, err := jcs.Marshal(m)
		if err != nil {
			return nil, err
		}
		sum := sha256.Sum256(k)
		req.keys = append(req.keys, hex.EncodeToString(sum[:]))
	}
	return req, nil
}

// upstreamBody asks the upstream for one text only, so each text has its own vector and usage.
func (r *embRequest) upstreamBody(text string) ([]byte, error) {
	m := maps.Clone(r.params)
	m["input"] = []any{text}
	return jcs.Marshal(m)
}

var errClientAbort = errors.New("client closed the connection before the answer")

// upstreamStatusError is a non-200 upstream answer; it is passed through, never stored.
type upstreamStatusError struct{ resp *UpstreamResponse }

func (e *upstreamStatusError) Error() string {
	return fmt.Sprintf("upstream status %d: %.400s", e.resp.Status, e.resp.Body)
}

func (p *Proxy) fetchEmb(ctx context.Context, req *embRequest, i int) (*EmbRecord, error) {
	body, err := req.upstreamBody(req.texts[i])
	if err != nil {
		return nil, err
	}
	up, err := p.opts.Upstream.Do(ctx, "/embeddings", body)
	if ctx.Err() != nil {
		return nil, errClientAbort
	}
	if err != nil {
		return nil, err
	}
	if up.Status != 200 {
		return nil, &upstreamStatusError{up}
	}
	var r struct {
		Data []struct {
			Embedding json.RawMessage `json:"embedding"`
		} `json:"data"`
		Model string          `json:"model"`
		Usage json.RawMessage `json:"usage"`
	}
	if err := json.Unmarshal(up.Body, &r); err != nil {
		return nil, fmt.Errorf("upstream embeddings answer: %w", err)
	}
	if len(r.Data) != 1 {
		return nil, fmt.Errorf("upstream embeddings answer: %d vectors for one text", len(r.Data))
	}
	emb := bytes.TrimSpace(r.Data[0].Embedding)
	rec := &EmbRecord{Key: req.keys[i], Params: req.paramsJCS, Model: r.Model, Embedding: emb, Usage: r.Usage}
	switch {
	case len(emb) > 0 && emb[0] == '"':
		var s string
		if err := json.Unmarshal(emb, &s); err != nil {
			return nil, err
		}
		raw, err := base64.StdEncoding.DecodeString(s)
		if err != nil || len(raw)%4 != 0 {
			return nil, fmt.Errorf("upstream embedding is not base64 float32 (%d bytes, %v)", len(raw), err)
		}
	case len(emb) > 0 && emb[0] == '[':
		rec.Decimal = true
	default:
		return nil, fmt.Errorf("upstream embedding has unexpected JSON %.40s", emb)
	}
	sum := sha256.Sum256([]byte(req.texts[i]))
	rec.TextSHA256 = hex.EncodeToString(sum[:])
	if !p.opts.Store.Private() {
		t := req.texts[i]
		rec.Text = &t
	}
	return rec, nil
}

type embCall struct {
	done chan struct{}
	rec  *EmbRecord
	err  error
}

// fetchShared records text i once per scope even when concurrent requests ask for it,
// so every request of a recording sees the same vector.
func (p *Proxy) fetchShared(ctx context.Context, sc *scope, req *embRequest, i int) (*EmbRecord, error) {
	key := req.keys[i]
	p.mu.Lock()
	if rec := sc.emb[key]; rec != nil {
		p.mu.Unlock()
		return rec, nil
	}
	if c := sc.embPending[key]; c != nil {
		p.mu.Unlock()
		select {
		case <-c.done:
			return c.rec, c.err
		case <-ctx.Done():
			return nil, errClientAbort
		}
	}
	c := &embCall{done: make(chan struct{})}
	sc.embPending[key] = c
	p.mu.Unlock()

	c.rec, c.err = p.fetchEmb(ctx, req, i)
	p.mu.Lock()
	delete(sc.embPending, key)
	if c.err == nil {
		if err := SaveEmb(sc.dir, c.rec); err != nil {
			c.rec, c.err = nil, err
		} else {
			sc.emb[key] = c.rec
			if sc.mode == ModeReplayOrRecord {
				sc.rerecorded = true
			}
		}
	}
	p.mu.Unlock()
	close(c.done)
	return c.rec, c.err
}

type embItem struct {
	Object    string          `json:"object"`
	Index     int             `json:"index"`
	Embedding json.RawMessage `json:"embedding"`
}

type embUsage struct {
	PromptTokens int64 `json:"prompt_tokens"`
	TotalTokens  int64 `json:"total_tokens"`
}

// assembleEmb builds the answer from per-text records; record and replay serve the same bytes.
func assembleEmb(recs []*EmbRecord) []byte {
	out := struct {
		Object string    `json:"object"`
		Data   []embItem `json:"data"`
		Model  string    `json:"model"`
		Usage  embUsage  `json:"usage"`
	}{Object: "list", Model: recs[0].Model}
	for i, r := range recs {
		out.Data = append(out.Data, embItem{Object: "embedding", Index: i, Embedding: r.Embedding})
		if u := parseUsage(r.Usage); u != nil {
			out.Usage.PromptTokens += u.PromptTokens
			out.Usage.TotalTokens += u.TotalTokens
		}
	}
	b, _ := json.Marshal(out)
	return b
}

func (p *Proxy) handleEmbeddings(w http.ResponseWriter, r *http.Request) {
	c := p.begin(w, r, nil)
	defer p.end()
	body, err := io.ReadAll(r.Body)
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	req, err := parseEmbRequest(body)
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}

	n := len(req.texts)
	entries := make([]*LogEntry, n)
	recs := make([]*EmbRecord, n)
	var missing []int
	var misses []*Miss
	var loadErr error
	p.mu.Lock()
	sc, step, session := p.route(len(req.texts) == 1 && req.texts[0] == "test") // the startup probe of embeddings.py
	f := p.matchFault(sc, step, "embeddings", body)
	p.mu.Unlock()
	var held string
	if f != nil {
		var done bool
		if held, done = p.applyFault(c, f, session, step, "embeddings", req.keys); done {
			return
		}
	}
	p.mu.Lock()
	if inj, injMiss, injErr := p.injection(sc, step, "embeddings", req.keys); inj != nil || injMiss != nil || injErr != nil {
		for i, k := range req.keys {
			p.seq++
			entries[i] = &LogEntry{Seq: p.seq, Session: session, Step: step, Endpoint: "embeddings", Key: k,
				TStart: c.tStart, Source: "injected", Held: held}
		}
		var rep reply
		switch {
		case injErr != nil:
			rep = failReply(entries, http.StatusInternalServerError, injErr)
		case injMiss != nil:
			injMiss.Seq = entries[0].Seq
			for _, e := range entries {
				e.Source, e.Miss = "miss", injMiss.Type
			}
			p.addMiss(injMiss)
			rep = missReply(injMiss)
		default:
			rep = injectedReply(inj)
		}
		p.mu.Unlock()
		p.respond(c, rep, entries...)
		return
	}
	for i, k := range req.keys {
		p.seq++
		sc.occ[k]++
		entries[i] = &LogEntry{Seq: p.seq, Session: session, Step: step, Endpoint: "embeddings", Key: k,
			Occurrence: sc.occ[k], TStart: c.tStart, Source: "replay", Held: held}
		if loadErr == nil {
			recs[i], loadErr = sc.loadEmb(k)
		}
		if recs[i] == nil {
			missing = append(missing, i)
		}
	}
	if loadErr == nil && len(missing) > 0 && sc.mode == ModeReplay {
		for _, i := range missing {
			e := entries[i]
			e.Source, e.Miss = "miss", MissReplay
			m := &Miss{Seq: e.Seq, Session: session, Step: step, Endpoint: "embeddings", Key: e.Key, Occurrence: e.Occurrence, Type: MissReplay}
			p.nearestEmb(sc, req, i, m)
			p.addMiss(m)
			misses = append(misses, m)
		}
	}
	p.mu.Unlock()

	switch {
	case loadErr != nil:
		p.respond(c, failReply(entries, http.StatusInternalServerError, loadErr), entries...)
		return
	case len(misses) > 0:
		p.respond(c, missReply(misses[0]), entries...)
		return
	}
	for _, i := range missing {
		rec, err := p.fetchShared(r.Context(), sc, req, i)
		if err != nil {
			p.respond(c, p.upstreamFailure(sc, entries, entries[i], err), entries...)
			return
		}
		recs[i] = rec
		entries[i].Source = "upstream"
	}
	for i, rec := range recs {
		entries[i].Usage = parseUsage(rec.Usage)
		entries[i].Decimal = rec.Decimal
	}
	p.respond(c, reply{status: http.StatusOK, header: map[string]string{"content-type": "application/json"}, body: assembleEmb(recs)}, entries...)
}

func (s *scope) loadEmb(key string) (*EmbRecord, error) {
	if rec, ok := s.emb[key]; ok {
		return rec, nil
	}
	rec, err := LoadEmb(s.dir, key)
	if err != nil {
		return nil, err
	}
	s.emb[key] = rec
	return rec, nil
}

// scanEmb loads every emb/ record of the scope (nearest-record search).
func (s *scope) scanEmb() error {
	if s.embScanned {
		return nil
	}
	keys, err := fixtureKeys(filepath.Join(s.dir, "emb"))
	if err != nil {
		return err
	}
	for _, k := range keys {
		if _, err := s.loadEmb(k); err != nil {
			return err
		}
	}
	s.embScanned = true
	return nil
}

// nearestEmb fills m with the closest recorded text of the same parameters (word diff).
func (p *Proxy) nearestEmb(sc *scope, req *embRequest, i int, m *Miss) {
	if p.opts.Store.Private() {
		return
	}
	if err := sc.scanEmb(); err != nil {
		m.Diff = "nearest-record search failed: " + err.Error()
		return
	}
	var keys []string
	var cands [][]string
	for _, k := range sortedKeys(sc.emb) {
		rec := sc.emb[k]
		if rec == nil || rec.Text == nil || !bytes.Equal(rec.Params, req.paramsJCS) {
			continue
		}
		keys = append(keys, k)
		cands = append(cands, strings.Fields(*rec.Text))
	}
	words := strings.Fields(req.texts[i])
	best, dist := nearestOf(words, cands)
	if best < 0 {
		return
	}
	m.Nearest, m.Distance = keys[best], dist
	m.Diff = unifiedDiff(cands[best], words, "recorded "+keys[best], "request "+m.Key)
}
