package markitdown

import (
	"bytes"
	"errors"
	"path"
	"strings"
	"unicode/utf16"
)

func convertZip(j *job, f file) (string, error) {
	a, err := j.openArchive(f.data)
	if err != nil {
		return "", err
	}
	defer a.close()
	var b strings.Builder
	b.WriteString("Content from the zip file `" + f.name + "`:\n\n")
	for _, m := range a.files {
		data, err := a.readFile(m)
		if errors.Is(err, errCompression) {
			continue
		}
		if err != nil {
			return "", err
		}
		s, err := j.convert(data, path.Base(m.Name))
		var limit *LimitError
		if errors.As(err, &limit) || j.ctx.Err() != nil {
			return "", err
		}
		if err == nil {
			b.WriteString("## File: " + m.Name + "\n\n" + s + "\n\n")
		}
	}
	return strip(b.String()), nil
}

// sniffZip tells the formats that are ZIP files by the members they must have.
func sniffZip(data []byte) file {
	switch {
	case bytes.Contains(data, []byte("word/document")):
		return file{ext: ".docx", mime: "application/vnd.openxmlformats-officedocument.wordprocessingml.document"}
	case bytes.Contains(data, []byte("ppt/presentation")):
		return file{ext: ".pptx", mime: "application/vnd.openxmlformats-officedocument.presentationml.presentation"}
	case bytes.Contains(data, []byte("xl/workbook")):
		return file{ext: ".xlsx", mime: "application/vnd.openxmlformats-officedocument.spreadsheetml.sheet"}
	case bytes.Contains(data[:min(len(data), 100)], []byte("application/epub+zip")):
		return file{ext: ".epub", mime: "application/epub+zip"}
	}
	return file{ext: ".zip", mime: "application/zip"}
}

// sniffOLE tells an old Excel workbook by the name of its stream.
func sniffOLE(data []byte) file {
	for _, name := range []string{"Workbook", "Book"} {
		var b []byte
		for _, c := range utf16.Encode([]rune(name)) {
			b = append(b, byte(c), byte(c>>8))
		}
		if bytes.Contains(data, append(b, 0, 0)) {
			return file{ext: ".xls", mime: "application/vnd.ms-excel"}
		}
	}
	return file{mime: "application/x-ole-storage"}
}
