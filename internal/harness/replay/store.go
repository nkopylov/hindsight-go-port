package replay

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
)

// StartupScenario holds the requests made before /_ctl/session and while a
// server restarts; it is shared by all scenarios of a corpus.
const StartupScenario = "_startup"

// Response is one recorded upstream answer.
type Response struct {
	Status          int               `json:"status"`
	Headers         map[string]string `json:"headers,omitempty"`
	Body            json.RawMessage   `json:"body,omitempty"`
	BodyText        *string           `json:"body_text,omitempty"` // set instead of Body when upstream body is not JSON
	HallucinatedIDs []string          `json:"hallucinated_ids,omitempty"`
}

func (r *Response) bodyBytes() []byte {
	if r.BodyText != nil {
		return []byte(*r.BodyText)
	}
	var b bytes.Buffer
	if err := json.Compact(&b, r.Body); err != nil {
		return r.Body
	}
	return b.Bytes()
}

func setBody(r *Response, body []byte) {
	if json.Valid(body) {
		r.Body = json.RawMessage(bytes.Clone(body))
		return
	}
	s := string(body)
	r.BodyText = &s
}

// ChatRecord is chat/<key>.json: the n-th occurrence of the key in a session gets Responses[n-1].
type ChatRecord struct {
	Key       string          `json:"key"`
	KeyObj    json.RawMessage `json:"key_obj"`
	Responses []*Response     `json:"responses"`
}

// compactKeyObj is KeyObj as CanonicalChat made it, without the file's indentation.
func (r *ChatRecord) compactKeyObj() []byte {
	var b bytes.Buffer
	if err := json.Compact(&b, r.KeyObj); err != nil {
		return r.KeyObj
	}
	return b.Bytes()
}

// Store is the fixture tree recordings/<corpus>/<scenario>/ (14 §7.8).
type Store struct {
	Root   string // e.g. "recordings"
	Corpus string // e.g. "synthetic" or "private/family"
}

// ScenarioDir validates the scenario name and returns its directory.
func (s Store) ScenarioDir(scenario string) (string, error) {
	if scenario == "" || !filepath.IsLocal(scenario) {
		return "", fmt.Errorf("invalid scenario name %q", scenario)
	}
	if !filepath.IsLocal(s.Corpus) {
		return "", fmt.Errorf("invalid corpus name %q", s.Corpus)
	}
	return filepath.Join(s.Root, s.Corpus, scenario), nil
}

// Private reports whether the corpus lives under private/ (texts are not written to emb/).
func (s Store) Private() bool {
	first, _, _ := strings.Cut(filepath.ToSlash(s.Corpus), "/")
	return first == "private"
}

// fixtureKeys lists the <key>.json files of a fixture directory, sorted; a missing directory is empty.
func fixtureKeys(dir string) ([]string, error) {
	entries, err := os.ReadDir(dir)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var keys []string
	for _, e := range entries {
		name := e.Name()
		if e.Type().IsRegular() && strings.HasSuffix(name, ".json") && !strings.HasPrefix(name, ".") {
			keys = append(keys, strings.TrimSuffix(name, ".json"))
		}
	}
	return keys, nil
}

func sortedKeys[V any](m map[string]V) []string {
	return slices.Sorted(maps.Keys(m))
}

func chatPath(dir, key string) string { return filepath.Join(dir, "chat", key+".json") }

// LoadChat reads chat/<key>.json; a missing file yields (nil, nil).
func LoadChat(dir, key string) (*ChatRecord, error) {
	data, err := os.ReadFile(chatPath(dir, key))
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var rec ChatRecord
	if err := json.Unmarshal(data, &rec); err != nil {
		return nil, fmt.Errorf("%s: %w", chatPath(dir, key), err)
	}
	if rec.Key != key {
		return nil, fmt.Errorf("%s: key field %q does not match file name", chatPath(dir, key), rec.Key)
	}
	return &rec, nil
}

// SaveChat writes chat/<key>.json atomically.
func SaveChat(dir string, rec *ChatRecord) error {
	var b bytes.Buffer
	enc := json.NewEncoder(&b)
	enc.SetEscapeHTML(false)
	enc.SetIndent("", "  ")
	if err := enc.Encode(rec); err != nil {
		return err
	}
	return writeFileAtomic(chatPath(dir, rec.Key), b.Bytes())
}

func writeFileAtomic(path string, data []byte) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(filepath.Dir(path), ".tmp-*")
	if err != nil {
		return err
	}
	if err := tmp.Chmod(0o644); err != nil {
		_ = tmp.Close()
		_ = os.Remove(tmp.Name())
		return err
	}
	if _, err := tmp.Write(data); err != nil {
		_ = tmp.Close()
		_ = os.Remove(tmp.Name())
		return err
	}
	if err := tmp.Close(); err != nil {
		_ = os.Remove(tmp.Name())
		return err
	}
	return os.Rename(tmp.Name(), path)
}
