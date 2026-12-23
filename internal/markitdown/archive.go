package markitdown

import (
	"archive/zip"
	"bytes"
	"errors"
	"io"
)

const (
	maxMember  = 32 << 20
	maxTotal   = 128 << 20
	maxEntries = 10_000
	maxNesting = 16
	maxRatio   = 100
	ratioGrace = 1 << 20
)

// archiveBudget is what the archives of one conversion have used up, nested ones included.
type archiveBudget struct{ bytes, entries, depth int }

var errCompression = errors.New("unsupported ZIP compression method")

// archive reads the members of a ZIP file within the limits of its job.
type archive struct {
	j      *job
	files  []*zip.File
	byName map[string]*zip.File
}

// openArchive opens a ZIP file; close must be called when its work is done.
func (j *job) openArchive(data []byte) (*archive, error) {
	b := &j.archives
	if b.depth >= maxNesting {
		return nil, limitf("Archive nesting depth limit exceeded")
	}
	r, err := zip.NewReader(bytes.NewReader(data), int64(len(data)))
	if err != nil && !errors.Is(err, zip.ErrInsecurePath) {
		return nil, errors.New("File is not a zip file") //nolint:staticcheck // the reference's text
	}
	if b.entries += len(r.File); b.entries > maxEntries {
		return nil, limitf("Archive entry count limit exceeded")
	}
	b.depth++
	a := &archive{j: j, files: r.File, byName: make(map[string]*zip.File, len(r.File))}
	for _, f := range r.File {
		a.byName[f.Name] = f
	}
	return a, nil
}

func (a *archive) close() { a.j.archives.depth-- }

func (a *archive) has(name string) bool { return a.byName[name] != nil }

func (a *archive) read(name string) ([]byte, error) {
	f := a.byName[name]
	if f == nil {
		return nil, errors.New("There is no item named '" + name + "' in the archive") //nolint:staticcheck // the reference's text
	}
	return a.readFile(f)
}

func (a *archive) readFile(f *zip.File) ([]byte, error) {
	b := &a.j.archives
	if err := a.j.ctx.Err(); err != nil {
		return nil, err
	}
	if f.Method != zip.Store && f.Method != zip.Deflate {
		return nil, errCompression
	}
	size, packed := f.UncompressedSize64, f.CompressedSize64
	switch {
	case packed == 0 && size != 0:
		return nil, limitf("Invalid ZIP member with zero compressed size: '%s'", f.Name)
	case size > maxMember:
		return nil, limitf("Archive member size limit exceeded: '%s'", f.Name)
	case size > max(ratioGrace, packed*maxRatio):
		return nil, limitf("Archive compression ratio limit exceeded: '%s'", f.Name)
	case size > uint64(maxTotal-b.bytes): //nolint:gosec // never negative
		return nil, limitf("Archive total expansion limit exceeded")
	}
	r, err := f.Open()
	if err != nil {
		return nil, err
	}
	defer func() { _ = r.Close() }()
	out := bytes.NewBuffer(make([]byte, 0, size))
	n, err := io.Copy(out, io.LimitReader(r, int64(size)+1)) //nolint:gosec // at most maxMember
	b.bytes += int(n)
	if err != nil {
		return nil, err
	}
	if uint64(n) != size { //nolint:gosec // never negative
		return nil, limitf("ZIP member expanded size does not match metadata: '%s'", f.Name)
	}
	return out.Bytes(), nil
}
