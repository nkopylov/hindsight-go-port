// Package attachments is the images and files retained inline with a document's text: the text form
// with its placeholders, the prompt parts they become, and their rows and stored bytes.
package attachments

import (
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"fmt"
	"regexp"
	"strings"

	"github.com/nkopylov/hindsight-go-port/internal/engine"
	"github.com/nkopylov/hindsight-go-port/internal/llm"
	"github.com/nkopylov/hindsight-go-port/internal/pyfmt"
)

const shortIDLength = 12

var (
	placeholder     = regexp.MustCompile("⟦hs-att:([0-9a-f]{12})⟧")
	placeholderLike = regexp.MustCompile("⟦hs-att:[^⟧]*⟧")
	placeholderWell = regexp.MustCompile("^⟦hs-att:([0-9a-f]{12})⟧$")
)

// Attachment is one decoded attachment of a retained content.
type Attachment struct {
	Hash      string
	MediaType string
	Data      []byte
	Kind      string // "image" or "file"
	Filename  *string
}

// ShortID is the attachment's id inside a placeholder.
func (a Attachment) ShortID() string { return a.Hash[:shortIDLength] }

// Occurrence is one appearance of an attachment: the content block it came from.
type Occurrence struct {
	Block     int
	Kind      string
	MediaType string
}

// Content is a retained content as the pipeline stores it: one text with a placeholder for each
// attachment, each distinct attachment once, and every appearance in order.
type Content struct {
	Text        string
	Attachments []Attachment
	Occurrences []Occurrence
}

// Block is a content block as sent: text, or an attachment with its base64 data.
type Block struct {
	Kind      string // "text", "image" or "file"
	Text      string
	MediaType string
	Data      string
	Filename  *string
}

// Limits bound the attachments of one content.
type Limits struct {
	Count  int
	SizeMB int
}

// PlaceholderIDs are the short ids of the text's placeholders in order, repeats kept.
func PlaceholderIDs(text string) []string {
	var out []string
	for _, m := range placeholder.FindAllStringSubmatch(text, -1) {
		out = append(out, m[1])
	}
	return out
}

// DescribePlaceholders replaces every placeholder with "[attachment]".
func DescribePlaceholders(text string) string {
	return placeholder.ReplaceAllLiteralString(text, "[attachment]")
}

// HasPlaceholderLike reports whether the text holds anything shaped like a placeholder.
func HasPlaceholderLike(text string) bool { return placeholderLike.MatchString(text) }

// Neutralize drops placeholder-shaped text, keeping well-formed placeholders of the allowed ids.
func Neutralize(text string, allowed map[string]bool) string {
	return placeholderLike.ReplaceAllStringFunc(text, func(tok string) string {
		if m := placeholderWell.FindStringSubmatch(tok); m != nil && allowed[m[1]] {
			return tok
		}
		return ""
	})
}

func padToBlankLine(body string) string {
	if body == "" {
		return body
	}
	return strings.TrimRight(body, "\n") + "\n\n"
}

// Canonicalize turns blocks into the stored text and its attachments. path names the content in
// errors, limitPath the item that carries too many.
func Canonicalize(blocks []Block, limits Limits, allowed map[string]bool, path, limitPath string) (Content, error) {
	var out Content
	seen := map[string]bool{}
	count := 0
	after := false
	for i, b := range blocks {
		if b.Kind == "text" {
			if after {
				out.Text = padToBlankLine(out.Text)
			}
			out.Text += Neutralize(b.Text, allowed)
			after = false
			continue
		}
		if count++; count > limits.Count {
			return Content{}, valueError("%s carries more than %d attachments. Split the content across several items.", limitPath, limits.Count)
		}
		data, err := decodeBase64(b.Data)
		switch {
		case err != nil:
			return Content{}, valueError("%s[%d]: attachment source data is not valid base64: %s", path, i, err)
		case len(data) == 0:
			return Content{}, valueError("%s[%d]: attachment source data is empty", path, i)
		case len(data) > limits.SizeMB<<20:
			return Content{}, valueError("%s[%d]: attachment is %.1fMB, exceeding the %dMB limit for a single attachment.",
				path, i, float64(len(data))/(1<<20), limits.SizeMB)
		}
		sum := sha256.Sum256(data)
		a := Attachment{Hash: hex.EncodeToString(sum[:]), MediaType: b.MediaType, Data: data, Kind: b.Kind, Filename: b.Filename}
		out.Text = padToBlankLine(out.Text) + "⟦hs-att:" + a.ShortID() + "⟧"
		after = true
		out.Occurrences = append(out.Occurrences, Occurrence{Block: i, Kind: a.Kind, MediaType: a.MediaType})
		if !seen[a.Hash] {
			seen[a.Hash] = true
			out.Attachments = append(out.Attachments, a)
		}
	}
	return out, nil
}

func valueError(format string, args ...any) error {
	return &engine.ErrValue{Msg: fmt.Sprintf(format, args...)}
}

// decodeBase64 is b64decode(validate=True), its error texts included.
func decodeBase64(s string) ([]byte, error) {
	if !strings.ContainsAny(s, "\r\n") {
		if out, err := base64.StdEncoding.DecodeString(s); err == nil {
			return out, nil
		}
	}
	return nil, base64Error(s)
}

func base64Error(s string) error {
	for i := range len(s) {
		if s[i] >= 0x80 {
			return fmt.Errorf("string argument should contain only ASCII characters")
		}
	}
	if strings.HasPrefix(s, "=") {
		return fmt.Errorf("Leading padding not allowed") //nolint:staticcheck // Python's text
	}
	quad, pads, chars := 0, 0, 0
	padded := false
	for i := range len(s) {
		c := s[i]
		if c == '=' {
			padded = true
			if quad == 0 {
				return fmt.Errorf("Excess padding not allowed") //nolint:staticcheck // Python's text
			}
			if quad >= 2 {
				if pads++; quad+pads >= 4 {
					return fmt.Errorf("Excess data after padding") //nolint:staticcheck // Python's text
				}
			}
			continue
		}
		if (c < 'A' || c > 'Z') && (c < 'a' || c > 'z') && (c < '0' || c > '9') && c != '+' && c != '/' {
			return fmt.Errorf("Only base64 data is allowed") //nolint:staticcheck // Python's text
		}
		if padded {
			return fmt.Errorf("Discontinuous padding not allowed") //nolint:staticcheck // Python's text
		}
		chars++
		quad = (quad + 1) % 4
	}
	if quad == 1 {
		return fmt.Errorf("Invalid base64-encoded string: number of data characters (%d) cannot be 1 more than a multiple of 4", chars) //nolint:staticcheck // Python's text
	}
	return fmt.Errorf("Incorrect padding") //nolint:staticcheck // Python's text
}

// Loaded is an attachment read back for a model or a client.
type Loaded struct {
	MediaType string
	Data      []byte
	Kind      string
	Filename  string
}

func (l Loaded) promptPart() any {
	uri := "data:" + l.MediaType + ";base64," + base64.StdEncoding.EncodeToString(l.Data)
	if l.Kind == "image" {
		return llm.Object("type", "image_url", "image_url", llm.Object("url", uri))
	}
	file := llm.Object("file_data", uri)
	if l.Filename != "" {
		file.Set("filename", l.Filename)
	}
	return llm.Object("type", "file", "file", file)
}

// PromptParts is text as message parts, each placeholder replaced by its attachment; nil when the
// text has no placeholders. One that was not loaded reads "[attachment unavailable]".
func PromptParts(text string, loaded map[string]Loaded) []any {
	matches := placeholder.FindAllStringSubmatchIndex(text, -1)
	if matches == nil {
		return nil
	}
	parts := []any{}
	pending, cursor := "", 0
	flush := func() {
		if pyfmt.Strip(pending) != "" {
			parts = append(parts, llm.Object("type", "text", "text", pending))
		}
		pending = ""
	}
	for _, m := range matches {
		pending += text[cursor:m[0]]
		if a, ok := loaded[text[m[2]:m[3]]]; ok {
			flush()
			parts = append(parts, a.promptPart())
		} else {
			pending += "[attachment unavailable]"
		}
		cursor = m[1]
	}
	pending += text[cursor:]
	flush()
	return parts
}

// SplitOccurrences are each chunk's own appearances, by the placeholders it holds.
func SplitOccurrences(chunks []string, all []Occurrence) [][]Occurrence {
	out := make([][]Occurrence, len(chunks))
	for i, text := range chunks {
		n := min(len(PlaceholderIDs(text)), len(all))
		out[i], all = all[:n], all[n:]
	}
	return out
}

// DescribeOccurrences is a chunk's text with each placeholder naming the content block it stands for.
func DescribeOccurrences(chunk string, own []Occurrence) string {
	return placeholder.ReplaceAllStringFunc(chunk, func(tok string) string {
		if len(own) == 0 {
			return tok
		}
		o := own[0]
		own = own[1:]
		return fmt.Sprintf("[Block #%d: %s (%s)]", o.Block, o.Kind, o.MediaType)
	})
}

// SelectOccurrences are the appearances a fact's 1-based attachment numbers name, each block once.
func SelectOccurrences(numbers []any, own []Occurrence) []Occurrence {
	var out []Occurrence
	seen := map[int]bool{}
	for _, v := range numbers {
		n, ok := v.(int64)
		if !ok || n < 1 || n > int64(len(own)) {
			continue
		}
		if o := own[n-1]; !seen[o.Block] {
			seen[o.Block] = true
			out = append(out, o)
		}
	}
	return out
}
