// Package markitdown converts files to Markdown the way markitdown 0.1.10 does: a port of its
// converters and of the libraries they read files with.
package markitdown

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"path"
	"regexp"
	"runtime/debug"
	"slices"
	"strings"
	"time"
)

// Options are what a conversion needs from outside.
type Options struct {
	// Caption reads an image with a model; nil when no model is configured.
	Caption func(ctx context.Context, mime string, image []byte) (string, error)
}

// convertTime bounds the work of one file, the calls of the image model aside.
const convertTime = 10 * time.Minute

// LimitError is a file refused for its size or its shape.
type LimitError struct{ Msg string }

func (e *LimitError) Error() string { return e.Msg }

func limitf(format string, args ...any) error { return &LimitError{fmt.Sprintf(format, args...)} }

// file is the content to convert with what is known of its type.
type file struct {
	data      []byte
	name      string
	ext, mime string
	// text is set when the content itself showed to be text.
	text bool
}

// job is one conversion, with the budgets its nested files share.
type job struct {
	ctx, outer context.Context
	Options
	archives archiveBudget
}

type converter struct {
	name    string
	accepts func(j *job, f file) bool
	convert func(j *job, f file) (string, error)
}

func byType(exts, mimes []string) func(f file) bool {
	return func(f file) bool {
		return slices.Contains(exts, f.ext) ||
			slices.ContainsFunc(mimes, func(m string) bool { return strings.HasPrefix(f.mime, m) })
	}
}

func converters() []converter {
	of := func(exts, mimes []string) func(*job, file) bool {
		is := byType(exts, mimes)
		return func(_ *job, f file) bool { return is(f) }
	}
	return []converter{
		{"CsvConverter", of([]string{".csv"}, []string{"text/csv", "application/csv"}), convertCSV},
		{"EpubConverter", of([]string{".epub"}, []string{"application/epub", "application/x-epub+zip"}), convertEpub},
		{"PdfConverter", isPDF, convertPDF},
		{"IpynbConverter", isNotebook, convertNotebook},
		{"ImageConverter", of([]string{".jpg", ".jpeg", ".png"}, []string{"image/jpeg", "image/png"}), convertImageFile},
		{"PptxConverter", of([]string{".pptx"}, []string{"application/vnd.openxmlformats-officedocument.presentationml"}), convertPPTX},
		{"XlsConverter", of([]string{".xls"}, []string{"application/vnd.ms-excel", "application/excel"}), convertXLS},
		{"XlsxConverter", of([]string{".xlsx"}, []string{"application/vnd.openxmlformats-officedocument.spreadsheetml.sheet"}), convertXLSX},
		{"DocxConverter", of([]string{".docx"}, []string{"application/vnd.openxmlformats-officedocument.wordprocessingml.document"}), convertDOCX},
		{"RssConverter", isFeed, convertFeed},
		{"HtmlConverter", of([]string{".html", ".htm"}, []string{"text/html", "application/xhtml"}), convertHTML},
		{"ZipConverter", of([]string{".zip"}, []string{"application/zip"}), convertZip},
		{"PlainTextConverter", isPlain, convertPlain},
	}
}

func isNotebook(_ *job, f file) bool {
	return f.ext == ".ipynb" || strings.HasPrefix(f.mime, "application/json") &&
		bytes.Contains(f.data, []byte("nbformat")) && bytes.Contains(f.data, []byte("nbformat_minor"))
}

func isPlain(_ *job, f file) bool {
	return slices.Contains([]string{".txt", ".text", ".md", ".markdown", ".json", ".jsonl"}, f.ext) || f.text ||
		slices.ContainsFunc([]string{"text/", "application/json", "application/markdown"}, func(m string) bool { return strings.HasPrefix(f.mime, m) })
}

// Convert is the Markdown of a file. The name gives its type; the content does when the name is
// missing or wrong.
func Convert(ctx context.Context, data []byte, filename string, o Options) (string, error) {
	inner, cancel := context.WithTimeout(ctx, convertTime)
	defer cancel()
	j := &job{ctx: inner, outer: ctx, Options: o}
	return j.convert(data, filename)
}

func (j *job) convert(data []byte, filename string) (string, error) {
	ext := strings.ToLower(Suffix(filename))
	guesses := []file{{data: data, name: filename, ext: ext, mime: GuessType("placeholder" + ext)}}
	g := sniff(data)
	if g.ext == ".rtf" || g.ext == ".ps" {
		return "", &unsupported{typeName([]file{g})}
	}
	if g.ext != ext {
		g.data, g.name = data, filename
		guesses = append(guesses, g)
	}
	var failed []string
	for _, f := range guesses {
		for _, c := range converters() {
			if !c.accepts(j, f) {
				continue
			}
			s, err := j.try(c, f)
			var limit *LimitError
			switch {
			case err == nil:
				return tidy(s), nil
			case j.outer.Err() != nil:
				return "", j.outer.Err()
			case j.ctx.Err() != nil:
				return "", limitf("the conversion took longer than %s", convertTime)
			case errors.As(err, &limit):
				return "", err
			}
			failed = append(failed, fmt.Sprintf(" - %s threw an error with message: %v", c.name, err))
		}
	}
	if len(failed) > 0 {
		return "", fmt.Errorf("File conversion failed after %d attempts:\n%s", len(failed), strings.Join(failed, "\n")) //nolint:staticcheck // the reference's text
	}
	return "", &unsupported{typeName(guesses)}
}

// try runs a converter and turns its panic on a broken file into an error.
func (j *job) try(c converter, f file) (s string, err error) {
	defer func() {
		if r := recover(); r != nil {
			err = fmt.Errorf("the file is damaged (%v at %s)", r, panicPlace())
		}
	}()
	return c.convert(j, f)
}

// panicPlace is the line of this package a panic came from.
func panicPlace() string {
	for _, l := range strings.Split(string(debug.Stack()), "\n") {
		if strings.Contains(l, "/internal/markitdown/") && !strings.Contains(l, "/markitdown.go:") {
			at, _, _ := strings.Cut(strings.TrimSpace(l), " ")
			return path.Base(at)
		}
	}
	return "an unknown place"
}

type unsupported struct{ kind string }

func (e *unsupported) Error() string {
	return "Could not convert stream to Markdown. No converter attempted a conversion, suggesting that the filetype " +
		"is simply not supported (" + e.kind + ")."
}

func typeName(guesses []file) string {
	var names []string
	for _, f := range guesses {
		for _, s := range []string{f.ext, f.mime} {
			if s != "" && !slices.Contains(names, s) {
				names = append(names, s)
			}
		}
	}
	if len(names) == 0 {
		return "unknown binary data"
	}
	return strings.Join(names, ", ")
}

var blankLines = regexp.MustCompile(`\n{3,}`)

// tidy drops the spaces at line ends and all but one blank line of a run.
func tidy(s string) string {
	lines := strings.Split(strings.ReplaceAll(s, "\r\n", "\n"), "\n")
	for i, l := range lines {
		lines[i] = rstrip(l)
	}
	return blankLines.ReplaceAllString(strings.Join(lines, "\n"), "\n\n")
}

// sniff tells a type from the content.
func sniff(data []byte) file {
	head := data[:min(len(data), 1024)]
	switch {
	case len(data) == 0:
		return file{}
	case bytes.Contains(head, []byte("%PDF-")):
		return file{ext: ".pdf", mime: "application/pdf"}
	case bytes.HasPrefix(head, []byte("PK\x03\x04")):
		return sniffZip(data)
	case bytes.HasPrefix(head, []byte("\x89PNG\r\n\x1a\n")):
		return file{ext: ".png", mime: "image/png"}
	case bytes.HasPrefix(head, []byte("\xff\xd8\xff")):
		return file{ext: ".jpg", mime: "image/jpeg"}
	case bytes.HasPrefix(head, []byte("\xd0\xcf\x11\xe0\xa1\xb1\x1a\xe1")):
		return sniffOLE(data)
	}
	s, ok := decodeText(data)
	if !ok {
		return file{}
	}
	s = strings.ToLower(lstrip(s[:min(len(s), 1024)]))
	switch {
	case strings.HasPrefix(s, `{\rtf`):
		return file{ext: ".rtf", mime: "text/rtf"}
	case strings.HasPrefix(s, "%!ps"):
		return file{ext: ".ps", mime: "application/postscript"}
	case strings.HasPrefix(s, "<!doctype html"), strings.HasPrefix(s, "<html"), strings.HasPrefix(s, "<?xml") && strings.Contains(s, "<html"):
		return file{ext: ".html", mime: "text/html", text: true}
	case strings.HasPrefix(s, "<?xml"):
		return file{ext: ".xml", mime: "text/xml", text: true}
	}
	return file{ext: ".txt", mime: "text/plain", text: true}
}

// Suffix is the extension of a file name with its dot, as os.path.splitext gives it.
func Suffix(name string) string {
	name = name[strings.LastIndexByte(name, '/')+1:]
	i := strings.LastIndexByte(name, '.')
	if i < 0 || strings.Trim(name[:i], ".") == "" {
		return ""
	}
	return name[i:]
}

// GuessType is Python's mimetypes.guess_type of a file name, "" when it knows none.
func GuessType(name string) string {
	ext := Suffix(name)
	for suffixAliases[ext] != "" {
		name = strings.TrimSuffix(name, ext) + suffixAliases[ext]
		ext = Suffix(name)
	}
	if encodings[ext] != "" {
		ext = Suffix(strings.TrimSuffix(name, ext))
	}
	ext = strings.ToLower(ext)
	if t := mimeTypes[ext]; t != "" {
		return t
	}
	return commonTypes[ext]
}
