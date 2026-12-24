package gemini

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/nkopylov/hindsight-go-port/internal/clock"
	"github.com/nkopylov/hindsight-go-port/internal/llm"
	"github.com/nkopylov/hindsight-go-port/internal/pyjson"
)

const (
	cacheTTL           = "3300s"
	cacheFreshFor      = 50 * time.Minute
	cacheCreateTimeout = 30 * time.Second
	// A prompt too short or a model without this cache (400, 404) stays so; other failures may pass.
	cacheRetryAfter = time.Minute
)

// cacheWait is how long calls wait for a creation before they go without the cache.
var cacheWait = 2 * time.Second

// promptCache holds the names of the system prompts the API has cached.
type promptCache struct {
	mu      sync.Mutex
	entries map[string]*cachedPrompt
}

// cachedPrompt is one creation: name is "" when it failed. Both are set once done is closed.
type cachedPrompt struct {
	started time.Time
	done    chan struct{}
	name    string
	until   time.Time
}

// cachedSystem is the name of the cached content that holds p's system prompt, "" when the call goes without.
func (l *LLM) cachedSystem(ctx context.Context, p llm.CallParams) string {
	system := systemText(p.Messages)
	if !p.CacheSystem || !l.opts.PromptCache || system == "" {
		return ""
	}
	c := &l.cache
	c.mu.Lock()
	e := c.entries[system]
	if e == nil || e.over() {
		for k, old := range c.entries {
			if old.over() {
				delete(c.entries, k)
			}
		}
		if c.entries == nil {
			c.entries = map[string]*cachedPrompt{}
		}
		e = &cachedPrompt{started: clock.MonoNow(), done: make(chan struct{})}
		c.entries[system] = e
		go l.fillCache(context.WithoutCancel(ctx), e, system)
	}
	c.mu.Unlock()
	t := time.NewTimer(cacheWait - clock.Since(e.started))
	defer t.Stop()
	select {
	case <-e.done:
	case <-t.C:
	case <-ctx.Done():
	}
	select {
	case <-e.done:
		return e.name
	default:
		return ""
	}
}

func (e *cachedPrompt) over() bool {
	select {
	case <-e.done:
		return !clock.MonoNow().Before(e.until)
	default:
		return false
	}
}

// forgetCached drops a name the API no longer accepts.
func (l *LLM) forgetCached(name string) {
	l.cache.mu.Lock()
	defer l.cache.mu.Unlock()
	for k, e := range l.cache.entries {
		select {
		case <-e.done:
			if e.name == name {
				delete(l.cache.entries, k)
			}
		default:
		}
	}
}

func (l *LLM) fillCache(ctx context.Context, e *cachedPrompt, system string) {
	defer close(e.done)
	ctx, cancel := context.WithTimeout(ctx, cacheCreateTimeout)
	defer cancel()
	name, err := l.createCache(ctx, system)
	e.name, e.until = name, e.started.Add(cacheFreshFor)
	if err == nil {
		return
	}
	text := strings.ToLower(err.Error())
	if strings.Contains(text, "minimum") || strings.Contains(text, "too small") || strings.Contains(text, "too short") {
		slog.DebugContext(ctx, fmt.Sprintf("Gemini does not cache this prompt (model=%s, reason=%v)", l.opts.Model, err))
		return
	}
	var refused *llm.StatusError
	if !errors.As(err, &refused) || refused.Status != http.StatusBadRequest && refused.Status != http.StatusNotFound {
		e.until = clock.MonoNow().Add(cacheRetryAfter)
	}
	slog.WarnContext(ctx, fmt.Sprintf("Gemini prompt cache could not be created (model=%s), calls go without it: %v", l.opts.Model, err))
}

func (l *LLM) createCache(ctx context.Context, system string) (string, error) {
	payload, err := pyjson.Dumps(llm.Object("model", l.modelPath, "ttl", cacheTTL, "systemInstruction", textContent("user", system)),
		pyjson.Options{EnsureASCII: true})
	if err != nil {
		return "", err
	}
	header, err := l.header(ctx)
	if err != nil {
		return "", err
	}
	parent := ""
	if l.opts.Vertex != nil {
		parent = l.opts.Vertex.parent() + "/"
	}
	resp, err := l.sendTo(ctx, http.MethodPost, l.root+"/"+l.version+"/"+parent+"cachedContents", header, []byte(payload))
	if err != nil {
		return "", err
	}
	data, err := io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	if err != nil {
		return "", err
	}
	if resp.StatusCode != http.StatusOK {
		return "", apiError(resp, data)
	}
	v, err := pyjson.Loads(data)
	if err != nil {
		return "", err
	}
	name, _ := get(v, "name").(string)
	if name == "" {
		return "", errors.New("the answer has no name")
	}
	if parent != "" && !strings.HasPrefix(name, "projects/") {
		name = parent + name
	}
	return name, nil
}

func systemText(messages []llm.Message) string {
	system := ""
	for _, m := range messages {
		switch {
		case m.Role == "system" && system != "":
			system += "\n\n" + m.Content
		case m.Role == "system":
			system = m.Content
		}
	}
	return system
}
