package chunking

import (
	"crypto/sha256"
	"encoding/hex"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/nkopylov/hindsight-go-port/internal/pyfmt"
	"github.com/nkopylov/hindsight-go-port/internal/pyjson"
)

const minSplitChunkChars = 500

// SplitChunkForOutputRetry halves a chunk whose extraction overflowed the output cap: a JSON
// list by items (or one turn by its content), plain text near the middle, preferring a sentence
// end. ok is false when the chunk is too small or cannot be split.
func SplitChunkForOutputRetry(chunk string) (first, second string, ok bool) {
	stripped := pyfmt.Strip(chunk)
	if runeLen(stripped) <= minSplitChunkChars {
		return "", "", false
	}
	if v, err := pyjson.LoadsString(stripped); err == nil {
		if list, isList := v.([]any); isList {
			return splitJSONList(list)
		}
	}
	runes := []rune(stripped)
	n := len(runes)
	mid := n / 2
	searchRange := int(float64(n) * 0.2)
	start, end := max(0, mid-searchRange), min(n, mid+searchRange)
	best := mid
	window := string(runes[start:end])
	for _, ending := range []string{". ", "! ", "? ", "\n\n"} {
		if i := strings.LastIndex(window, ending); i >= 0 {
			best = start + runeLen(window[:i]) + len(ending)
			break
		}
	}
	first = pyfmt.Strip(string(runes[:best]))
	second = pyfmt.Strip(string(runes[best:]))
	if first == "" || second == "" || first == stripped || second == stripped {
		return "", "", false
	}
	return first, second, true
}

func splitJSONList(list []any) (string, string, bool) {
	if len(list) >= 2 {
		mid := len(list) / 2
		return dumps(list[:mid], true), dumps(list[mid:], true), true
	}
	if len(list) != 1 {
		return "", "", false
	}
	turn, isDict := list[0].(*pyjson.OrderedMap)
	if !isDict {
		return "", "", false
	}
	v, _ := turn.Get("content")
	content, isStr := v.(string)
	if !isStr {
		return "", "", false
	}
	cps := codePoints(content)
	if len(cps) <= 1 {
		return "", "", false
	}
	cut := len(cps) / 2
	withContent := func(c string) string {
		m := pyjson.NewOrderedMap()
		for k, item := range turn.All() {
			m.Set(k, item)
		}
		m.Set("content", c)
		return dumps([]any{m}, true)
	}
	return withContent(joinCodePoints(cps[:cut])), withContent(joinCodePoints(cps[cut:])), true
}

// codePoints splits a pyjson string into Python code points: a lone surrogate, stored in its
// three-byte generalized UTF-8 form, is one code point.
func codePoints(s string) []string {
	var out []string
	for i := 0; i < len(s); {
		_, n := utf8.DecodeRuneInString(s[i:])
		if n == 1 && i+2 < len(s) && s[i] == 0xed && s[i+1] >= 0xa0 && s[i+1] <= 0xbf && s[i+2]&0xc0 == 0x80 {
			n = 3
		}
		out = append(out, s[i:i+n])
		i += n
	}
	return out
}

func joinCodePoints(cps []string) string { return strings.Join(cps, "") }

// ComputeChunkHash is the hex SHA-256 of the chunk's UTF-8 bytes.
func ComputeChunkHash(chunkText string) string {
	sum := sha256.Sum256([]byte(chunkText))
	return hex.EncodeToString(sum[:])
}

var idEscaper = strings.NewReplacer("~", "~7E", "_", "~5F")

// BuildChunkID flattens (bank, document, index) into an injective chunk id: "~" and "_" inside
// each id are escaped before joining with "_".
func BuildChunkID(bankID, documentID string, chunkIndex int) string {
	return idEscaper.Replace(bankID) + "_" + idEscaper.Replace(documentID) + "_" + strconv.Itoa(chunkIndex)
}
