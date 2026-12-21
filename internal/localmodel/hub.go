package localmodel

import (
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"syscall"
	"time"
)

// pin is the revision of a default model that is downloaded, and the SHA-256 of its files.
type pin struct {
	revision string
	sums     map[string]string
}

var pins = map[string]pin{
	DefaultEmbedder: {"5c38ec7c405ec4b44b94cc5a9bb96e735b38267a", map[string]string{
		"config.json":               "094f8e891b932f2000c92cfc663bac4c62069f5d8af5b5278c4306aef3084750",
		"modules.json":              "84e40c8e006c9b1d6c122e02cba9b02458120b5fb0c87b746c41e0207cf642cf",
		"1_Pooling/config.json":     "d1caf60c96f5fba2157c0c26b76d80818fad6cf0b8eb5e73ec372ff9818eba5c",
		"sentence_bert_config.json": "84e39fda68ccbff05bfa723ae9c0e70e23e2ec373b76e0f8c6e71af72a693cbf",
		"tokenizer.json":            "d241a60d5e8f04cc1b2b3e9ef7a4921b27bf526d9f6050ab90f9267a1f9e5c66",
		weightsFile:                 "3c9f31665447c8911517620762200d2245a2518d6e7208acc78cd9db317e21ad",
	}},
	DefaultCrossEncoder: {"6bc7caf42bfcd5873ed76309cd0785cb1f550f51", map[string]string{
		"config.json":               "e251098b9dd6498b2086bb1c21934a755cb41459001b80ffc19b9a6d9c030747",
		"sentence_bert_config.json": "23aa234ef6021d513cdf56947c07aaa6977000d85dcd1fd423f650b3382a39ca",
		"tokenizer.json":            "609d8f4c067cd3950f88594c5a802616cea245823836ef5848ee4fc40aab5b6f",
		weightsFile:                 "4a3b0d9a505dd9fe810bfa411e23a45c33d6c6d5801e1b680f390edea7db2782",
	}},
}

var (
	modelName = regexp.MustCompile(`^[\w.-]+/[\w.-]+$`)
	hexName   = regexp.MustCompile(`^[0-9a-f]{40,64}$`)
)

func envTrue(names ...string) bool {
	v := ""
	for _, n := range names {
		v = cmp.Or(v, os.Getenv(n))
	}
	return slices.Contains([]string{"1", "ON", "YES", "TRUE"}, strings.ToUpper(v))
}

// cacheDir is where Python's sentence-transformers and huggingface_hub keep downloaded models.
func cacheDir() (string, error) {
	if d := cmp.Or(os.Getenv("SENTENCE_TRANSFORMERS_HOME"), os.Getenv("HF_HUB_CACHE"), os.Getenv("HUGGINGFACE_HUB_CACHE")); d != "" {
		return expand(d)
	}
	if d := os.Getenv("HF_HOME"); d != "" {
		return expand(filepath.Join(d, "hub"))
	}
	return expand(filepath.Join(cmp.Or(os.Getenv("XDG_CACHE_HOME"), "~/.cache"), "huggingface", "hub"))
}

func expand(dir string) (string, error) {
	dir = os.ExpandEnv(dir)
	if rest, ok := strings.CutPrefix(dir, "~/"); ok {
		home, err := os.UserHomeDir()
		if err != nil {
			return "", err
		}
		dir = filepath.Join(home, rest)
	}
	return dir, nil
}

func complete(dir string, files []string) bool {
	return !slices.ContainsFunc(files, func(f string) bool {
		_, err := os.Stat(filepath.Join(dir, f))
		return err != nil
	})
}

// locate returns a directory with the model's files: model itself when it is a directory, else a
// snapshot in the Hugging Face cache, downloaded if needed. check sees config.json before the
// larger files are downloaded.
func locate(ctx context.Context, model string, files []string, check func(config []byte) error) (string, error) {
	if st, err := os.Stat(model); err == nil && st.IsDir() {
		return model, nil
	}
	repo := model
	if !strings.Contains(repo, "/") {
		repo = "sentence-transformers/" + repo
	}
	if !modelName.MatchString(repo) {
		return "", fmt.Errorf("%q is neither a directory nor the name of a Hugging Face model", model)
	}
	cache, err := cacheDir()
	if err != nil {
		return "", err
	}
	h := hub{repo: repo, dir: filepath.Join(cache, "models--"+strings.ReplaceAll(repo, "/", "--")), pin: pins[repo]}
	h.revision = cmp.Or(h.pin.revision, "main")
	main, _ := os.ReadFile(filepath.Join(h.dir, "refs", "main"))
	for _, rev := range []string{h.pin.revision, strings.TrimSpace(string(main))} {
		if dir := h.snapshot(rev); rev != "" && complete(dir, files) {
			return dir, nil
		}
	}
	const without = "without internet access, copy the cache of a computer that has the model, or name a directory with its files as the model"
	if envTrue("HF_HUB_OFFLINE", "TRANSFORMERS_OFFLINE") {
		return "", fmt.Errorf("the model is not in the cache %s, and HF_HUB_OFFLINE or TRANSFORMERS_OFFLINE forbids downloading it; %s", cache, without)
	}
	for _, f := range files {
		if err := h.fetch(ctx, f); err != nil {
			if errors.As(err, new(*UnsupportedError)) {
				return "", err
			}
			return "", fmt.Errorf("download %s of %s to %s: %w; %s", f, repo, cache, err, without)
		}
		if f == "config.json" {
			raw, err := os.ReadFile(filepath.Join(h.snapshot(h.revision), f))
			if err != nil {
				return "", err
			}
			if err := check(raw); err != nil {
				return "", err
			}
		}
	}
	return h.snapshot(h.revision), nil
}

// hub is one model in the cache, laid out as huggingface_hub does: blobs/<etag>,
// snapshots/<revision>/<file> linking to them, refs/main.
type hub struct {
	repo, dir string
	revision  string // "main" until the first answer names the commit
	pin       pin
}

func (h *hub) snapshot(rev string) string { return filepath.Join(h.dir, "snapshots", rev) }

type statusError struct {
	code   int
	status string
}

func (e *statusError) Error() string { return "the server answered " + e.status }

func (h *hub) request(ctx context.Context, client *http.Client, method, file string, offset int64) (*http.Response, error) {
	url := strings.TrimRight(cmp.Or(os.Getenv("HF_ENDPOINT"), "https://huggingface.co"), "/")
	req, err := http.NewRequestWithContext(ctx, method, url+"/"+h.repo+"/resolve/"+h.revision+"/"+file, nil)
	if err != nil {
		return nil, err
	}
	if t := os.Getenv("HF_TOKEN"); t != "" {
		req.Header.Set("Authorization", "Bearer "+t)
	}
	if offset > 0 {
		req.Header.Set("Range", fmt.Sprintf("bytes=%d-", offset))
	}
	resp, err := client.Do(req)
	if err != nil {
		return nil, err
	}
	if resp.StatusCode >= 400 {
		_ = resp.Body.Close()
		return nil, &statusError{resp.StatusCode, resp.Status}
	}
	return resp, nil
}

// headClient stops at the answer that describes the file, before the redirect to its storage.
var headClient = &http.Client{CheckRedirect: func(req *http.Request, via []*http.Request) error {
	if req.Response.Header.Get("X-Linked-Etag") != "" || len(via) >= 10 {
		return http.ErrUseLastResponse
	}
	return nil
}}

func (h *hub) fetch(ctx context.Context, file string) error {
	for wait := time.Second; ; wait *= 2 {
		err := h.fetchOnce(ctx, file)
		var se *statusError
		if err == nil || wait > 4*time.Second || errors.As(err, new(*UnsupportedError)) || errors.As(err, new(*fs.PathError)) ||
			errors.As(err, &se) && se.code < 500 && se.code != http.StatusTooManyRequests {
			return err
		}
		select {
		case <-time.After(wait):
		case <-ctx.Done():
			return err
		}
	}
}

func (h *hub) fetchOnce(ctx context.Context, file string) error {
	resp, err := h.request(ctx, headClient, http.MethodHead, file, 0)
	var se *statusError
	if errors.As(err, &se) && se.code == http.StatusNotFound && file != "config.json" {
		return unsupported("a model without %s", file)
	}
	if err != nil {
		return err
	}
	_ = resp.Body.Close()
	commit := resp.Header.Get("X-Repo-Commit")
	etag := strings.Trim(strings.TrimPrefix(cmp.Or(resp.Header.Get("X-Linked-Etag"), resp.Header.Get("Etag")), "W/"), `"`)
	if !hexName.MatchString(commit) || !hexName.MatchString(etag) {
		return errors.New("the answer is not one of a Hugging Face server")
	}
	h.revision = commit
	want := h.pin.sums[file]
	if want == "" && len(etag) == 2*sha256.Size {
		want = etag
	}
	blob := filepath.Join(h.dir, "blobs", etag)
	if err := h.blob(ctx, file, blob, want); err != nil {
		return err
	}
	link := filepath.Join(h.snapshot(commit), file)
	target, err := filepath.Rel(filepath.Dir(link), blob)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(link), 0o755); err != nil {
		return err
	}
	if err := os.Symlink(target, link); err != nil && !errors.Is(err, fs.ErrExist) {
		return err
	}
	ref := filepath.Join(h.dir, "refs", "main")
	if _, err := os.Stat(ref); err == nil {
		return nil
	}
	if err := os.MkdirAll(filepath.Dir(ref), 0o755); err != nil {
		return err
	}
	return os.WriteFile(ref, []byte(commit), 0o644)
}

// blob downloads file to path. An interrupted download goes on where it stopped, and a second
// process waits for the first.
func (h *hub) blob(ctx context.Context, file, path, sum string) error {
	if _, err := os.Stat(path); err == nil {
		return nil
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	part, err := os.OpenFile(path+".part", os.O_RDWR|os.O_CREATE, 0o644)
	if err != nil {
		return err
	}
	defer func() { _ = part.Close() }()
	for errors.Is(syscall.Flock(int(part.Fd()), syscall.LOCK_EX|syscall.LOCK_NB), syscall.EWOULDBLOCK) {
		select {
		case <-time.After(time.Second):
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	if _, err := os.Stat(path); err == nil {
		return nil
	}
	digest := sha256.New()
	have, err := io.Copy(digest, part)
	if err != nil {
		return err
	}
	resp, err := h.request(ctx, http.DefaultClient, http.MethodGet, file, have)
	if se := (*statusError)(nil); errors.As(err, &se) && se.code == http.StatusRequestedRangeNotSatisfiable {
		return errors.Join(errors.New("the partial download cannot go on"), part.Truncate(0))
	}
	if err != nil {
		return err
	}
	defer func() { _ = resp.Body.Close() }()
	if have > 0 && resp.StatusCode != http.StatusPartialContent {
		digest.Reset()
		if err := part.Truncate(0); err != nil {
			return err
		}
		if _, err := part.Seek(0, io.SeekStart); err != nil {
			return err
		}
	}
	if resp.ContentLength > 1<<20 {
		slog.Info(fmt.Sprintf("Downloading %s of %s (%d MB) to %s", file, h.repo, resp.ContentLength/1e6, h.dir))
	}
	if _, err := io.Copy(io.MultiWriter(part, digest), resp.Body); err != nil {
		return err
	}
	if got := hex.EncodeToString(digest.Sum(nil)); sum != "" && got != sum {
		return errors.Join(fmt.Errorf("the file has SHA-256 %s, expected %s", got, sum), part.Truncate(0))
	}
	if err := part.Sync(); err != nil {
		return err
	}
	return os.Rename(part.Name(), path)
}
