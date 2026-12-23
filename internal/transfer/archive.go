package transfer

import (
	"archive/zip"
	"errors"
	"fmt"
	"io"
	"iter"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/nkopylov/hindsight-go-port/internal/engine"
	"github.com/nkopylov/hindsight-go-port/internal/pyjson"
	"github.com/nkopylov/hindsight-go-port/internal/pyval"
)

const (
	maxManifestBytes = 1 << 20
	jsonReadBytes    = 1 << 20
)

const (
	documentEndpoint = "the document export endpoint"
	bankEndpoint     = "the bank export endpoint"
)

func invalidArchive(format string, args ...any) error {
	return &engine.ErrValue{Msg: "Invalid transfer archive: " + fmt.Sprintf(format, args...)}
}

// archive is an open transfer archive, read entry by entry.
type archive struct {
	entries map[string]*zip.File
}

// openArchive opens the archive in r; producedBy names in the error where a valid one comes from.
func openArchive(r io.ReaderAt, size int64, producedBy string) (*archive, error) {
	z, err := zip.NewReader(r, size)
	if errors.Is(err, zip.ErrFormat) || errors.Is(err, io.ErrUnexpectedEOF) || errors.Is(err, io.EOF) {
		return nil, invalidArchive("the uploaded file is not a readable .zip (File is not a zip file)")
	}
	if err != nil {
		return nil, err
	}
	a := &archive{entries: make(map[string]*zip.File, len(z.File))}
	for _, f := range z.File {
		a.entries[f.Name] = f
	}
	if a.entries["manifest.json"] == nil {
		return nil, invalidArchive("manifest.json is missing. This endpoint only accepts a .zip produced "+
			"by %s — it is not a way to upload a zip of ordinary files (PDF, text, Markdown). "+
			"Use the file upload / retain endpoint for those.", producedBy)
	}
	return a, nil
}

// badEntryError is a member zipfile refuses to read.
type badEntryError struct{ msg string }

func (e *badEntryError) Error() string   { return e.msg }
func (e *badEntryError) PyClass() string { return "BadZipFile" }

type entryReader struct {
	rc   io.ReadCloser
	name string
	left int64
}

// Read fails on an entry longer than it declares, so a small archive cannot expand without bound.
func (e *entryReader) Read(p []byte) (int, error) {
	n, err := e.rc.Read(p)
	e.left -= int64(n)
	if e.left < 0 || errors.Is(err, zip.ErrChecksum) || errors.Is(err, zip.ErrFormat) {
		return 0, &badEntryError{"Bad CRC-32 for file " + pyval.Repr(e.name)}
	}
	return n, err
}

func (e *entryReader) Close() error { return e.rc.Close() }

func (a *archive) open(name string) (io.ReadCloser, error) {
	f := a.entries[name]
	if f == nil {
		return nil, fmt.Errorf("There is no item named %s in the archive", pyval.Repr(name)) //nolint:staticcheck // zipfile's text
	}
	rc, err := f.Open()
	if err != nil {
		return nil, fmt.Errorf("archive entry %s: %w", name, err)
	}
	return &entryReader{rc: rc, name: name, left: int64(f.UncompressedSize64)}, nil
}

func (a *archive) read(name string) ([]byte, error) {
	rc, err := a.open(name)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rc.Close() }()
	return io.ReadAll(rc)
}

func (a *archive) manifest() (*manifest, error) {
	if a.entries["manifest.json"].UncompressedSize64 > maxManifestBytes {
		return nil, invalidArchive("manifest.json is larger than %d bytes", maxManifestBytes)
	}
	data, err := a.read("manifest.json")
	if err != nil {
		return nil, err
	}
	return decodeManifest(data)
}

func (a *archive) bankManifest() (*manifest, error) {
	m, err := a.manifest()
	if err != nil {
		return nil, err
	}
	if m.ArchiveType != "bank" {
		return nil, &engine.ErrValue{Msg: "Not a whole-bank archive (archive_type=" + pyval.Repr(m.ArchiveType) + "); use import_documents instead"}
	}
	return m, nil
}

// documents are the archive's documents in entry order, one parsed at a time.
func (a *archive) documents() iter.Seq2[*document, error] {
	var names []string
	for n := range a.entries {
		if strings.HasPrefix(n, "documents/") && strings.HasSuffix(n, ".json") {
			names = append(names, n)
		}
	}
	slices.Sort(names)
	return func(yield func(*document, error) bool) {
		for _, n := range names {
			data, err := a.read(n)
			var d *document
			if err == nil {
				d, err = decodeDocument(data)
			}
			if !yield(d, err) || err != nil {
				return
			}
		}
	}
}

// list is a small JSON array entry read whole, nil when absent.
func (a *archive) list(name string) ([]any, error) {
	if a.entries[name] == nil {
		return nil, nil
	}
	data, err := a.read(name)
	if err != nil {
		return nil, err
	}
	v, err := pyjson.Loads(data)
	if err != nil {
		return nil, err
	}
	l, ok := v.([]any)
	if !ok {
		return nil, invalidArchive("%s is not a JSON array", name)
	}
	return l, nil
}

func (a *archive) rowList(name string) ([]*pyjson.OrderedMap, error) {
	l, err := a.list(name)
	if err != nil {
		return nil, err
	}
	out := make([]*pyjson.OrderedMap, len(l))
	for i, v := range l {
		if out[i], err = asRow(name, v); err != nil {
			return nil, err
		}
	}
	return out, nil
}

func asRow(name string, v any) (*pyjson.OrderedMap, error) {
	m, ok := v.(*pyjson.OrderedMap)
	if !ok {
		return nil, invalidArchive("%s holds a row that is not an object", name)
	}
	return m, nil
}

// decodeList decodes each item of a small JSON array entry.
func decodeList[T any](a *archive, name string, decode func(any) (*T, error)) ([]*T, error) {
	l, err := a.list(name)
	if err != nil {
		return nil, err
	}
	out := make([]*T, len(l))
	for i, v := range l {
		if out[i], err = decode(v); err != nil {
			return nil, err
		}
	}
	return out, nil
}

// rowSeq is a stream of table rows; it ends at the first error.
type rowSeq = iter.Seq2[*pyjson.OrderedMap, error]

func (a *archive) rows(name string) rowSeq {
	return func(yield func(*pyjson.OrderedMap, error) bool) {
		for v, err := range a.items(name) {
			var row *pyjson.OrderedMap
			if err == nil {
				row, err = asRow(name, v)
			}
			if !yield(row, err) || err != nil {
				return
			}
		}
	}
}

// items are the items of a top-level JSON array entry, decoded one at a time; none when the
// entry is missing.
func (a *archive) items(name string) iter.Seq2[any, error] {
	return func(yield func(any, error) bool) {
		if a.entries[name] == nil {
			return
		}
		rc, err := a.open(name)
		if err != nil {
			yield(nil, err)
			return
		}
		defer func() { _ = rc.Close() }()
		s := arrayScanner{r: rc, name: name}
		for {
			v, ok, err := s.next()
			if err != nil {
				yield(nil, err)
				return
			}
			if !ok || !yield(v, nil) {
				return
			}
		}
	}
}

type arrayScanner struct {
	r      io.Reader
	name   string
	buf    []byte
	eof    bool
	opened bool
}

func (s *arrayScanner) next() (any, bool, error) {
	for {
		for len(s.buf) > 0 {
			r, n := utf8.DecodeRune(s.buf)
			if !unicode.IsSpace(r) && (!s.opened || r != ',') {
				break
			}
			s.buf = s.buf[n:]
		}
		if len(s.buf) > 0 && !s.opened {
			if s.buf[0] != '[' {
				return nil, false, invalidArchive("%s is not a JSON array", s.name)
			}
			s.opened = true
			s.buf = s.buf[1:]
			continue
		}
		if len(s.buf) > 0 && s.buf[0] == ']' {
			return nil, false, nil
		}
		if n := itemEnd(s.buf, s.eof); n > 0 {
			v, err := pyjson.LoadsString(string(s.buf[:n]))
			if err != nil {
				return nil, false, invalidArchive("%s is not a complete JSON array", s.name)
			}
			s.buf = s.buf[n:]
			return v, true, nil
		}
		if s.eof {
			return nil, false, invalidArchive("%s is not a complete JSON array", s.name)
		}
		if err := s.fill(); err != nil {
			return nil, false, err
		}
	}
}

// fill reads at least as much as is buffered, so a large item is scanned only a few times.
func (s *arrayScanner) fill() error {
	n := max(jsonReadBytes, len(s.buf))
	buf := make([]byte, len(s.buf), len(s.buf)+n)
	copy(buf, s.buf)
	k, err := io.ReadFull(s.r, buf[len(buf):cap(buf)])
	s.buf = buf[:len(buf)+k]
	if errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) {
		s.eof = true
		return nil
	}
	return err
}

// itemEnd is the length of the JSON value that starts b, 0 when b does not hold all of it.
func itemEnd(b []byte, eof bool) int {
	depth, inString := 0, false
	for i := 0; i < len(b); i++ {
		c := b[i]
		switch {
		case inString && c == '\\':
			i++
		case c == '"':
			inString = !inString
			if !inString && depth == 0 {
				return i + 1
			}
		case inString:
		case c == '{' || c == '[':
			if depth == 0 && i > 0 {
				return i
			}
			depth++
		case c == '}' || c == ']':
			if depth == 0 {
				return i
			}
			if depth--; depth == 0 {
				return i + 1
			}
		case depth == 0 && (c == ',' || c == ' ' || c == '\n' || c == '\r' || c == '\t'):
			return i
		}
	}
	if eof && depth == 0 && !inString {
		return len(b)
	}
	return 0
}
