package openaicompat

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"net/url"
	"strings"

	"github.com/nkopylov/hindsight-go-port/internal/llm"
	"github.com/nkopylov/hindsight-go-port/internal/pyfmt"
	"github.com/nkopylov/hindsight-go-port/internal/pyjson"
	"github.com/nkopylov/hindsight-go-port/internal/pyval"
)

type affinityMode string

const (
	affinityNone      affinityMode = "none"
	affinityXAI       affinityMode = "xai_conv_id"
	affinityOpenAIKey affinityMode = "openai_prompt_cache_key"
	affinityAuto      affinityMode = "auto"
)

func parseCacheAffinity(v *string) (affinityMode, error) {
	if v == nil || *v == "" {
		return affinityNone, nil
	}
	m := affinityMode(pyfmt.Lower(pyfmt.Strip(*v)))
	switch m {
	case affinityNone, affinityXAI, affinityOpenAIKey, affinityAuto:
		return m, nil
	}
	return "", pyval.ValueError("Invalid cache_affinity " + pyRepr(*v) + ". Must be one of: none, xai_conv_id, openai_prompt_cache_key, auto.")
}

func hostname(base string) string {
	if base == "" {
		return ""
	}
	u, err := url.Parse(base)
	if err != nil {
		return ""
	}
	return strings.ToLower(u.Hostname())
}

func hostMatches(host, domain string) bool {
	return host == domain || strings.HasSuffix(host, "."+domain)
}

// isOpencodeHost is true for a base URL on opencode.ai or on one of the configured gateway
// domains (exact or parent domain).
func isOpencodeHost(base string, domains []string) bool {
	host := hostname(base)
	if host == "" {
		return false
	}
	for _, d := range append([]string{"opencode.ai"}, domains...) {
		if hostMatches(host, d) {
			return true
		}
	}
	return false
}

func resolveCacheAffinity(m affinityMode, provider, base string) affinityMode {
	if m != affinityAuto {
		return m
	}
	host := hostname(base)
	if host != "" && (hostMatches(host, "x.ai") || hostMatches(host, "grok.com")) {
		return affinityXAI
	}
	if p := pyfmt.Lower(provider); (p == "openai" || p == responsesProvider || p == chatgptProvider) && (host == "" || hostMatches(host, "openai.com")) {
		return affinityOpenAIKey
	}
	return affinityNone
}

func hash32(s string) string {
	sum := sha256.Sum256([]byte(s))
	return hex.EncodeToString(sum[:])[:32]
}

// affinityID is the hashed trace id of the bound operation run, else the hash of the first
// message as json.dumps(sort_keys=True, ensure_ascii=False).
func affinityID(ctx context.Context, messages []any) (string, bool) {
	if tc := llm.TraceContextFrom(ctx); tc != nil && tc.TraceID != "" {
		return hash32(tc.TraceID), true
	}
	if len(messages) == 0 {
		return "", false
	}
	first, ok := messages[0].(*pyjson.OrderedMap)
	if !ok {
		return "", false
	}
	m := map[string]any{}
	for k, v := range first.All() {
		m[k] = v
	}
	s, err := pyjson.Dumps(m, pyjson.Options{SortKeys: true})
	if err != nil {
		return "", false
	}
	return hash32(s), true
}

// pyRepr is repr() of a str.
func pyRepr(s string) string {
	r, err := pyfmt.Repr(s)
	if err != nil {
		return "'" + s + "'"
	}
	return r
}
