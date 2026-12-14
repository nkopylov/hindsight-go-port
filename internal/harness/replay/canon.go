// Package replay implements the hsreplay record/replay proxy (research note 14 §7).
package replay

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"regexp"
	"strconv"
	"strings"

	"github.com/nkopylov/hindsight-go-port/internal/harness/jcs"
)

// droppedChatFields never take part in the chat key (14 §7.3, 08 §14.2).
var droppedChatFields = []string{"prompt_cache_key", "stream_options", "metadata"}

var (
	idPattern    = regexp.MustCompile(`[0-9a-fA-F]{8}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{12}|\b(?:mm|kp|kf)-[0-9a-f]{32}\b`)
	labelPattern = regexp.MustCompile(`⟨(?:U[0-9]+|(?:mm|kp|kf)-[0-9]+)⟩`)
)

// Labels maps live ids of one request to ordinal labels assigned by first appearance.
type Labels struct {
	byValue map[string]string // lower-cased live id -> label
	live    map[string]string // label -> live id as first seen
	counts  map[string]int    // class (U, mm, kp, kf) -> labels issued
}

func newLabels() *Labels {
	return &Labels{byValue: map[string]string{}, live: map[string]string{}, counts: map[string]int{}}
}

// Len is the number of distinct ids labelled.
func (l *Labels) Len() int { return len(l.live) }

func (l *Labels) label(id string) string {
	low := strings.ToLower(id)
	if lb, ok := l.byValue[low]; ok {
		return lb
	}
	class := "U"
	if len(id) == 35 { // (mm|kp|kf)-<hex32>; a UUID is 36
		class = id[:2]
	}
	l.counts[class]++
	var lb string
	if class == "U" {
		lb = "⟨U" + strconv.Itoa(l.counts[class]) + "⟩"
	} else {
		lb = "⟨" + class + "-" + strconv.Itoa(l.counts[class]) + "⟩"
	}
	l.byValue[low] = lb
	l.live[lb] = id
	return lb
}

func (l *Labels) apply(s string) string {
	return idPattern.ReplaceAllStringFunc(s, l.label)
}

// ChatKey is the canonical identity of a chat request.
type ChatKey struct {
	Key    string  // hex sha256 of KeyObj
	KeyObj []byte  // JCS of {"endpoint":"chat"|"messages"|"models/<model>:generateContent","body":<labelled body>}
	Labels *Labels // live ids of this request
}

// CanonicalChat computes the replay key of a /v1/chat/completions body (14 §7.3).
func CanonicalChat(body []byte) (*ChatKey, error) { return canonicalRequest("chat", body) }

// CanonicalMessages computes the replay key of an Anthropic /v1/messages body.
func CanonicalMessages(body []byte) (*ChatKey, error) { return canonicalRequest("messages", body) }

// CanonicalGenerate computes the replay key of a Gemini generateContent body; call is the URL's
// "<model>:generateContent", which the body does not name.
func CanonicalGenerate(call string, body []byte) (*ChatKey, error) {
	return canonicalRequest("models/"+call, body)
}

func canonicalRequest(endpoint string, body []byte) (*ChatKey, error) {
	v, err := jcs.Decode(body)
	if err != nil {
		return nil, fmt.Errorf("chat body: %w", err)
	}
	obj, ok := v.(map[string]any)
	if !ok {
		return nil, fmt.Errorf("chat body: not a JSON object")
	}
	for _, f := range droppedChatFields {
		delete(obj, f)
	}
	labels := newLabels()
	walked := walk(obj, labels)
	keyObj, err := jcs.Marshal(map[string]any{"endpoint": endpoint, "body": walked})
	if err != nil {
		return nil, err
	}
	sum := sha256.Sum256(keyObj)
	return &ChatKey{Key: hex.EncodeToString(sum[:]), KeyObj: keyObj, Labels: labels}, nil
}

// walk relabels every string value, visiting object members in JCS order so
// label numbering depends only on the canonical document.
func walk(v any, l *Labels) any {
	switch x := v.(type) {
	case string:
		return l.apply(x)
	case []any:
		out := make([]any, len(x))
		for i, e := range x {
			out[i] = walk(e, l)
		}
		return out
	case map[string]any:
		out := make(map[string]any, len(x))
		for _, k := range jcs.SortedKeys(x) {
			out[k] = walk(x[k], l)
		}
		return out
	default:
		return v
	}
}

// LabelResponse replaces live ids known to the request with their labels.
// Ids absent from the request stay verbatim and are returned as hallucinated (distinct, in order).
func LabelResponse(body []byte, l *Labels) ([]byte, []string) {
	var hallucinated []string
	seen := map[string]bool{}
	out := idPattern.ReplaceAllFunc(body, func(m []byte) []byte {
		low := strings.ToLower(string(m))
		if lb, ok := l.byValue[low]; ok {
			return []byte(lb)
		}
		if !seen[low] {
			seen[low] = true
			hallucinated = append(hallucinated, string(m))
		}
		return m
	})
	return out, hallucinated
}

// UnlabelResponse maps labels back to the current request's live ids.
// Labels the request does not define are left as is and returned.
func UnlabelResponse(body []byte, l *Labels) ([]byte, []string) {
	var unknown []string
	out := labelPattern.ReplaceAllFunc(body, func(m []byte) []byte {
		if id, ok := l.live[string(m)]; ok {
			return []byte(id)
		}
		unknown = append(unknown, string(m))
		return m
	})
	return out, unknown
}
