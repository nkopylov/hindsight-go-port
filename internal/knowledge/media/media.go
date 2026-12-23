// Package media turns a document's file into passages (hindsight_api/knowledge/media.py and
// text_passages.py), without audio and video.
package media

import (
	"bytes"
	"fmt"
	"io"
	"os"
	"strings"

	"github.com/nkopylov/hindsight-go-port/internal/knowledge/kb"
)

// Kind is how a file is split.
type Kind string

const (
	KindPDF   Kind = "pdf"
	KindImage Kind = "image"
	KindAudio Kind = "audio"
	KindVideo Kind = "video"
	KindText  Kind = "text"
)

// Types are the kinds of document callers filter by.
var Types = []kb.MediaType{kb.MediaDocument, kb.MediaImage, kb.MediaAudio, kb.MediaVideo, kb.MediaText}

const (
	PDFPageImageTokens = 560
	PDFBandImageTokens = 280
	PDFTextUnitTokens  = 128
	// MaxMegapixels is the default limit of an image.
	MaxMegapixels = 178
)

// ErrAudioVideo is the answer for an audio or video file.
var ErrAudioVideo error = &kb.MediaError{Msg: "audio and video files are not supported by this port of Hindsight"}

var extensionKind = map[string]Kind{
	".pdf": KindPDF,
	".png": KindImage, ".jpg": KindImage, ".jpeg": KindImage, ".webp": KindImage, ".gif": KindImage,
	".bmp": KindImage, ".tif": KindImage, ".tiff": KindImage, ".heic": KindImage,
	".mp3": KindAudio, ".wav": KindAudio, ".m4a": KindAudio, ".aac": KindAudio, ".flac": KindAudio,
	".ogg": KindAudio, ".opus": KindAudio, ".wma": KindAudio,
	".mp4": KindVideo, ".mov": KindVideo, ".mkv": KindVideo, ".webm": KindVideo, ".avi": KindVideo,
	".m4v": KindVideo, ".mpeg": KindVideo, ".mpg": KindVideo,
	".txt": KindText, ".md": KindText, ".markdown": KindText, ".json": KindText, ".jsonl": KindText,
	".csv": KindText, ".tsv": KindText, ".yaml": KindText, ".yml": KindText, ".xml": KindText, ".rst": KindText,
}

var officeExtensions = map[string]bool{".docx": true, ".pptx": true, ".xlsx": true, ".xls": true, ".html": true,
	".htm": true, ".epub": true}

var textTypes = map[string]bool{"application/json": true, "application/xml": true, "application/x-yaml": true,
	"application/yaml": true, "application/x-ndjson": true}

// Source is a file to split: its bytes, or the path of a local copy when Path is set.
type Source struct {
	Data []byte
	Path string
}

func (s Source) bytes() ([]byte, error) {
	if s.Path != "" {
		return os.ReadFile(s.Path)
	}
	return s.Data, nil
}

type readSeekerAt interface {
	io.ReadSeeker
	io.ReaderAt
}

type file struct {
	readSeekerAt
	size  int64
	close func() error
}

func (s Source) open() (*file, error) {
	if s.Path == "" {
		return &file{bytes.NewReader(s.Data), int64(len(s.Data)), func() error { return nil }}, nil
	}
	f, err := os.Open(s.Path)
	if err != nil {
		return nil, err
	}
	i, err := f.Stat()
	if err != nil {
		_ = f.Close()
		return nil, err
	}
	return &file{f, i.Size(), f.Close}, nil
}

func errorf(format string, args ...any) error {
	return &kb.MediaError{Msg: fmt.Sprintf(format, args...)}
}

// extension is pathlib's suffix of a file name, in lower case.
func extension(filename string) string {
	var name string
	for part := range strings.SplitSeq(filename, "/") {
		if part != "" && part != "." {
			name = part
		}
	}
	if i := strings.LastIndexByte(name, '.'); i > 0 && i < len(name)-1 {
		return pyLower(name[i:])
	}
	return ""
}

// Classify is the kind of a file by its extension first, then by its type; "" when it is none.
func Classify(contentType, filename string) Kind {
	ext := extension(filename)
	if k := extensionKind[ext]; k != "" {
		return k
	}
	if officeExtensions[ext] {
		return KindText
	}
	ct, _, _ := strings.Cut(contentType, ";")
	ct = pyLower(strip(ct))
	switch {
	case ct == "application/pdf":
		return KindPDF
	case strings.HasPrefix(ct, "image/"):
		return KindImage
	case strings.HasPrefix(ct, "audio/"):
		return KindAudio
	case strings.HasPrefix(ct, "video/"):
		return KindVideo
	case strings.HasPrefix(ct, "text/") || textTypes[ct]:
		return KindText
	}
	return ""
}

// MediaTypeOf is the media type of a document of a kind.
func MediaTypeOf(kind Kind, filename string) kb.MediaType {
	if kind == KindPDF || officeExtensions[extension(filename)] {
		return kb.MediaDocument
	}
	return kb.MediaType(kind)
}

// SniffImageMIME tells an image's type from its first bytes.
func SniffImageMIME(data []byte) string {
	switch s := string(data[:min(len(data), 12)]); {
	case strings.HasPrefix(s, "\xff\xd8\xff"):
		return "image/jpeg"
	case len(s) == 12 && s[:4] == "RIFF" && s[8:] == "WEBP":
		return "image/webp"
	}
	return "image/png"
}

// Extension is the file extension a draft's data is stored with.
func Extension(d kb.Draft) string {
	switch d.MIME {
	case "":
		return "octet-stream"
	case "image/jpeg":
		return "jpg"
	case "audio/mp4":
		return "m4a"
	}
	return d.MIME[strings.LastIndexByte(d.MIME, '/')+1:]
}

// Clean removes what Postgres text cannot hold from a draft.
func Clean(d kb.Draft) kb.Draft {
	for _, p := range []**string{&d.Text, &d.EmbedText, &d.WindowText, &d.ViewOf} {
		if *p != nil && strings.Contains(**p, "\x00") {
			s := strings.ReplaceAll(**p, "\x00", "")
			*p = &s
		}
	}
	if d.ViewOf != nil && *d.ViewOf == "" {
		d.ViewOf = nil
	}
	return d
}
