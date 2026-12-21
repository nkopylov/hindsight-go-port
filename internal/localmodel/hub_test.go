package localmodel

import (
	"context"
	"crypto/sha1" //nolint:gosec // the name git gives a file
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

const commit = "0123456789abcdef0123456789abcdef01234567"

// fakeHub answers like huggingface.co for one model, whose files are those of dir.
type fakeHub struct {
	dir string

	mu       sync.Mutex
	gets     []string // "file range"
	breakAt  int      // cut the first download of the weights after so many bytes
	damaged  bool
	failures int // answer 503 so many times
}

func etagOf(name string, b []byte) string {
	if name == weightsFile {
		s := sha256.Sum256(b)
		return hex.EncodeToString(s[:])
	}
	s := sha1.Sum(append([]byte(fmt.Sprintf("blob %d\x00", len(b))), b...)) //nolint:gosec // as above
	return hex.EncodeToString(s[:])
}

func (h *fakeHub) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.failures > 0 {
		h.failures--
		w.WriteHeader(http.StatusServiceUnavailable)
		return
	}
	if name, ok := strings.CutPrefix(r.URL.Path, "/storage/"); ok {
		b, _ := os.ReadFile(filepath.Join(h.dir, name))
		h.gets = append(h.gets, strings.TrimSpace(name+" "+r.Header.Get("Range")))
		if h.damaged {
			b[len(b)-1]++
		}
		if name == weightsFile && h.breakAt > 0 {
			w.Header().Set("Content-Length", fmt.Sprint(len(b)))
			_, _ = w.Write(b[:h.breakAt])
			h.breakAt = 0
			return
		}
		http.ServeContent(w, r, "", time.Time{}, strings.NewReader(string(b)))
		return
	}
	rest, ok := strings.CutPrefix(r.URL.Path, "/org/model/resolve/")
	rev, name, _ := strings.Cut(rest, "/")
	b, err := os.ReadFile(filepath.Join(h.dir, name))
	if !ok || err != nil || rev != "main" && rev != commit {
		http.NotFound(w, r)
		return
	}
	w.Header().Set("X-Repo-Commit", commit)
	w.Header().Set("X-Linked-Etag", `"`+etagOf(name, b)+`"`)
	http.Redirect(w, r, "/storage/"+name, http.StatusFound)
}

func startHub(t *testing.T, model string) (*fakeHub, string) {
	t.Helper()
	h := &fakeHub{dir: filepath.Join(testdata, model)}
	srv := httptest.NewServer(h)
	t.Cleanup(srv.Close)
	home := t.TempDir()
	for _, k := range []string{"SENTENCE_TRANSFORMERS_HOME", "HF_HUB_CACHE", "HUGGINGFACE_HUB_CACHE", "HF_HUB_OFFLINE", "TRANSFORMERS_OFFLINE", "HF_TOKEN"} {
		t.Setenv(k, "")
	}
	t.Setenv("HF_ENDPOINT", srv.URL)
	t.Setenv("HF_HOME", home)
	return h, filepath.Join(home, "hub", "models--org--model")
}

func locateReranker(ctx context.Context) (string, error) {
	return locate(ctx, "org/model", crossEncoderFiles, func(raw []byte) error { _, err := parseModernConfig(raw); return err })
}

func TestDownload(t *testing.T) {
	h, repo := startHub(t, "tiny-modernbert")
	dir, err := locateReranker(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if want := filepath.Join(repo, "snapshots", commit); dir != want {
		t.Errorf("directory %s, want %s", dir, want)
	}
	for _, f := range crossEncoderFiles {
		want, _ := os.ReadFile(filepath.Join(h.dir, f))
		got, err := os.ReadFile(filepath.Join(dir, f))
		if err != nil || string(got) != string(want) {
			t.Errorf("%s: %d bytes, want %d, %v", f, len(got), len(want), err)
		}
		if link, err := os.Readlink(filepath.Join(dir, f)); err != nil || link != "../../blobs/"+etagOf(f, want) {
			t.Errorf("%s links to %q, %v", f, link, err)
		}
	}
	if ref, err := os.ReadFile(filepath.Join(repo, "refs", "main")); err != nil || string(ref) != commit {
		t.Errorf("refs/main %q, %v", ref, err)
	}
	if left, _ := filepath.Glob(filepath.Join(repo, "blobs", "*.part")); len(left) > 0 {
		t.Errorf("left over: %v", left)
	}

	n := len(h.gets)
	t.Setenv("HF_HUB_OFFLINE", "1")
	if again, err := locateReranker(t.Context()); err != nil || again != dir || len(h.gets) != n {
		t.Errorf("second start: %s, %v, %d downloads", again, err, len(h.gets)-n)
	}
}

func TestDownloadGoesOn(t *testing.T) {
	h, _ := startHub(t, "tiny-modernbert")
	h.breakAt, h.failures = 1000, 1
	dir, err := locateReranker(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if last := h.gets[len(h.gets)-1]; last != weightsFile+" bytes=1000-" {
		t.Errorf("last request: %s", last)
	}
	if _, err := LoadCrossEncoder(t.Context(), dir); err != nil {
		t.Error(err)
	}
}

func TestDownloadChecksTheSum(t *testing.T) {
	h, repo := startHub(t, "tiny-modernbert")
	h.damaged = true
	hb := &hub{repo: "org/model", dir: repo, revision: "main"}
	if err := hb.fetchOnce(t.Context(), weightsFile); err == nil || !strings.Contains(err.Error(), "SHA-256") {
		t.Errorf("damaged weights: %v", err)
	}
	h.damaged = false
	hb.pin.sums = map[string]string{"config.json": strings.Repeat("0", 64)}
	if err := hb.fetchOnce(t.Context(), "config.json"); err == nil || !strings.Contains(err.Error(), "SHA-256") {
		t.Errorf("another file than the pinned one: %v", err)
	}
	if err := hb.fetchOnce(t.Context(), weightsFile); err != nil {
		t.Errorf("after the damage: %v", err)
	}
}

func TestDownloadTogether(t *testing.T) {
	h, _ := startHub(t, "tiny-modernbert")
	var wg sync.WaitGroup
	for range 4 {
		wg.Go(func() {
			if _, err := locateReranker(t.Context()); err != nil {
				t.Error(err)
			}
		})
	}
	wg.Wait()
	if len(h.gets) != len(crossEncoderFiles) {
		t.Errorf("downloads: %v", h.gets)
	}
}

func TestUnsupportedModelIsNotDownloaded(t *testing.T) {
	h, _ := startHub(t, "tiny-bert")
	if _, err := locateReranker(t.Context()); !errors.As(err, new(*UnsupportedError)) || len(h.gets) != 1 {
		t.Errorf("error %v, downloads %v", err, h.gets)
	}
}

func TestOffline(t *testing.T) {
	h, _ := startHub(t, "tiny-modernbert")
	for _, k := range []string{"HF_HUB_OFFLINE", "TRANSFORMERS_OFFLINE"} {
		t.Run(k, func(t *testing.T) {
			t.Setenv(k, "true")
			if _, err := locateReranker(t.Context()); err == nil || !strings.Contains(err.Error(), "HF_HUB_OFFLINE") || len(h.gets) > 0 {
				t.Errorf("error %v, downloads %v", err, h.gets)
			}
		})
	}
	t.Run("no network", func(t *testing.T) {
		t.Setenv("HF_ENDPOINT", "http://127.0.0.1:1")
		ctx, cancel := context.WithTimeout(t.Context(), 200*time.Millisecond)
		defer cancel()
		if _, err := locateReranker(ctx); err == nil || !strings.Contains(err.Error(), "without internet access") {
			t.Errorf("error %v", err)
		}
	})
	if _, err := locate(t.Context(), "./missing/dir", nil, nil); err == nil || !strings.Contains(err.Error(), "neither a directory") {
		t.Errorf("a directory that is not there: %v", err)
	}
}

func TestCacheDir(t *testing.T) {
	for _, k := range []string{"SENTENCE_TRANSFORMERS_HOME", "HF_HUB_CACHE", "HUGGINGFACE_HUB_CACHE", "HF_HOME", "XDG_CACHE_HOME"} {
		t.Setenv(k, "")
	}
	t.Setenv("HOME", "/home/u")
	for _, c := range [][3]string{
		{"", "", "/home/u/.cache/huggingface/hub"},
		{"XDG_CACHE_HOME", "/xdg", "/xdg/huggingface/hub"},
		{"HF_HOME", "~/hf", "/home/u/hf/hub"},
		{"HF_HUB_CACHE", "$HOME/c", "/home/u/c"},
		{"SENTENCE_TRANSFORMERS_HOME", "/st", "/st"},
	} {
		if c[0] != "" {
			t.Setenv(c[0], c[1])
		}
		if got, err := cacheDir(); err != nil || got != c[2] {
			t.Errorf("%s=%s: %s, %v, want %s", c[0], c[1], got, err, c[2])
		}
	}
}
