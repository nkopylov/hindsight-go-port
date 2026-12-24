package markitdown

import (
	"regexp"

	"golang.org/x/text/encoding/htmlindex"
	"unicode/utf8"
)

var declaredCharset = regexp.MustCompile(`(?i)<\s*meta[^>]+charset\s*=\s*["']?([^>]*?)[ /;'">]`)

func convertHTML(j *job, f file) (string, error) {
	data := f.data
	if !utf8.Valid(data) {
		if m := declaredCharset.FindSubmatch(data[:min(len(data), max(2048, len(data)/20))]); m != nil {
			if e, err := htmlindex.Get(string(m[1])); err == nil {
				if s, ok := decodeWith(e, data); ok {
					return j.html(s)
				}
			}
		}
	}
	s, ok := decodeText(data)
	if !ok {
		return "", errBinary
	}
	return j.html(s)
}

func (j *job) html(s string) (string, error) {
	root, err := parseHTML(j.ctx, s)
	if err != nil {
		return "", err
	}
	return htmlText(root), nil
}
