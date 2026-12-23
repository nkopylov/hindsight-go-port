package binding

import (
	"bytes"
	"fmt"
	"net/http"
	"strings"
	"unicode/utf8"

	"github.com/nkopylov/hindsight-go-port/internal/httpapi/errmap"
)

// Form body limits.
const (
	maxFormFiles  = 1000
	maxFormFields = 1000
	maxPartSize   = 1024 * 1024
)

func formError(msg string) error { return errmap.New(http.StatusBadRequest, msg) }

func toLatin1Bytes(s string) []byte {
	out := make([]byte, 0, len(s))
	for _, r := range s {
		out = append(out, byte(r))
	}
	return out
}

// parseOptionsHeader parses a latin-1 header value with parameters: the
// lowered media type and the parameters, quotes removed, RFC 2231 keys dropped.
func parseOptionsHeader(v string) (string, map[string]string) {
	if v == "" {
		return "", map[string]string{}
	}
	if !strings.Contains(v, ";") {
		return strings.Trim(strings.ToLower(v), " \t"), map[string]string{}
	}
	parts := parseParam(v)
	opts := map[string]string{}
	for _, seg := range parts[1:] {
		key, val, _ := strings.Cut(seg, "=")
		if strings.Contains(key, "*") {
			continue
		}
		if len(val) >= 2 && val[0] == '"' && val[len(val)-1] == '"' {
			val = strings.ReplaceAll(strings.ReplaceAll(val[1:len(val)-1], `\\`, `\`), `\"`, `"`)
		}
		if key == "filename" && (strings.HasPrefix(val, `\\`) || (len(val) >= 3 && val[1:3] == `:\`)) {
			val = val[strings.LastIndex(val, `\`)+1:]
		}
		opts[key] = val
	}
	return strings.ToLower(parts[0]), opts
}

// parseParam splits on ';' outside double quotes and lowers parameter keys.
func parseParam(v string) []string {
	s := ";" + v
	var out []string
	start := 0
	for strings.HasPrefix(s[start:], ";") {
		start++
		end := indexFrom(s, ";", start)
		ind, diff := start, 0
		for end > 0 {
			diff += pyCount(s, `"`, ind, end) - pyCount(s, `\"`, ind, end)
			if diff%2 == 0 {
				break
			}
			end, ind = ind, indexFrom(s, ";", end+1)
		}
		if end < 0 {
			end = len(s)
		}
		var f string
		if i := indexFrom(s[:end], "=", start); i == -1 {
			f = s[start:end]
		} else {
			f = strings.ToLower(strings.TrimRight(s[start:i], " \t")) + "=" + strings.TrimLeft(s[i+1:end], " \t")
		}
		out = append(out, strings.Trim(f, " \t"))
		start = end
	}
	return out
}

// pyCount counts sub in s[start:end], with negative indexes from the end and out-of-range ones
// clamped.
func pyCount(s, sub string, start, end int) int {
	norm := func(i int) int {
		if i < 0 {
			i += len(s)
		}
		return max(0, min(i, len(s)))
	}
	start, end = norm(start), norm(end)
	if start >= end {
		return 0
	}
	return strings.Count(s[start:end], sub)
}

func indexFrom(s, sub string, from int) int {
	if from > len(s) {
		return -1
	}
	i := strings.Index(s[from:], sub)
	if i < 0 {
		return -1
	}
	return i + from
}

// codec names the decoder for a charset: UTF-8 and ASCII by their aliases, anything else latin-1.
func codec(charset string) string {
	switch strings.ReplaceAll(strings.ReplaceAll(strings.ToLower(strings.TrimSpace(charset)), "-", "_"), " ", "_") {
	case "utf_8", "utf8", "u8", "utf", "cp65001":
		return "utf-8"
	case "ascii", "us_ascii", "646":
		return "ascii"
	}
	return "latin-1"
}

// userSafeDecode decodes with the codec, falling back to latin-1.
func userSafeDecode(b []byte, codec string) string {
	switch codec {
	case "utf-8":
		if utf8.Valid(b) {
			return string(b)
		}
	case "ascii":
		if !bytes.ContainsFunc(b, func(r rune) bool { return r >= 0x80 }) {
			return string(b)
		}
	}
	return latin1(string(b))
}

// urlencodedForm parses an urlencoded body under the field size and count limits.
func urlencodedForm(body []byte) (form, error) {
	fields, n := 0, 0
	for _, seg := range bytes.Split(body, []byte("&")) {
		if len(seg) == 0 {
			continue
		}
		n = len(seg)
		if bytes.IndexByte(seg, '=') >= 0 {
			n--
		}
		if n > maxPartSize {
			return form{}, formError(fmt.Sprintf("Field exceeded maximum size of %dKB.", maxPartSize/1024))
		}
		if fields++; fields > maxFormFields {
			return form{}, formError(fmt.Sprintf("Too many fields. Maximum number of fields is %d.", maxFormFields))
		}
	}
	return form{parseQSL(string(body))}, nil
}

type mpPart struct {
	disposition string
	headers     [][2]string
	name        string
	file        *Upload
	data        []byte
}

var errInvalidMultipart = formError("Invalid multipart data.")

func isToken(c byte) bool {
	return c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || strings.IndexByte("!#$%&'*+-.^_`|~", c) >= 0
}

// multipartForm parses a multipart body as one chunk (DV-28). A part still open at the end of the
// body is dropped.
func multipartForm(body []byte, ctOpts map[string]string) (form, error) {
	cs := "utf-8"
	if v, ok := ctOpts["charset"]; ok {
		cs = v
	}
	cs = codec(cs)
	bnd, ok := ctOpts["boundary"]
	if !ok {
		return form{}, formError("Missing boundary in multipart.")
	}
	if len(toLatin1Bytes(bnd)) > 256 {
		return form{}, errInvalidMultipart
	}
	boundary := append([]byte("\r\n--"), toLatin1Bytes(bnd)...)
	bl := len(boundary)

	var items multiDict
	var cur *mpPart
	var hField, hValue []byte
	files, fields := 0, 0
	headersFinished := func() error {
		_, opts := parseOptionsHeader(latin1(cur.disposition))
		name, ok := opts["name"]
		if !ok {
			return formError(`The Content-Disposition header field "name" must be provided.`)
		}
		cur.name = userSafeDecode(toLatin1Bytes(name), cs)
		if fn, ok := opts["filename"]; ok {
			if files++; files > maxFormFiles {
				return formError(fmt.Sprintf("Too many files. Maximum number of files is %d.", maxFormFiles))
			}
			ct := ""
			for _, h := range cur.headers {
				if h[0] == "content-type" {
					ct = latin1(h[1])
					break
				}
			}
			cur.file = &Upload{Filename: userSafeDecode(toLatin1Bytes(fn), cs), ContentType: ct}
			return nil
		}
		if fields++; fields > maxFormFields {
			return formError(fmt.Sprintf("Too many fields. Maximum number of fields is %d.", maxFormFields))
		}
		return nil
	}
	partData := func(b []byte) error {
		if cur.file == nil {
			if len(cur.data)+len(b) > maxPartSize {
				return formError(fmt.Sprintf("Part exceeded maximum size of %dKB.", maxPartSize/1024))
			}
			cur.data = append(cur.data, b...)
			return nil
		}
		if cur.file.Data == nil {
			cur.file.Data = b[:len(b):len(b)]
			return nil
		}
		cur.file.Data = append(cur.file.Data, b...)
		return nil
	}
	partEnd := func() {
		if cur.file == nil {
			items = append(items, pair{key: cur.name, val: userSafeDecode(cur.data, cs)})
		} else {
			items = append(items, pair{key: cur.name, val: cur.file})
		}
	}
	headerEnd := func() {
		f := strings.ToLower(string(hField))
		if f == "content-disposition" {
			cur.disposition = string(hValue)
		}
		cur.headers = append(cur.headers, [2]string{f, string(hValue)})
		hField, hValue = nil, nil
	}

	const (
		sStart = iota
		sStartBoundary
		sHeaderFieldStart
		sHeaderField
		sHeaderValueStart
		sHeaderValue
		sHeaderValueAlmostDone
		sHeadersAlmostDone
		sPartData
		sBoundaryPadding
		sEndBoundary
		sEnd
	)
	const (
		flagPart = 1 << iota
		flagLast
	)
	state, index, flags := sStart, 0, 0
	headerCount, headerSize := 0, 0
	fieldMark, valueMark, dataMark := -1, -1, -1
	n := len(body)
	advance := func(k int) error {
		if headerSize += k; headerSize > 4096+128 {
			return errInvalidMultipart
		}
		return nil
	}
	emit := func(end int) error {
		if dataMark < 0 {
			return nil
		}
		var err error
		if end > dataMark {
			err = partData(body[dataMark:end])
		}
		dataMark = -1
		return err
	}
	for i := 0; i < n; i++ {
		c := body[i]
		switch state {
		case sStart:
			if c == '\r' || c == '\n' {
				j := bytes.IndexByte(body[i:], '-')
				if j < 0 {
					i = n
					continue
				}
				i += j - 1
				continue
			}
			index = 0
			state = sStartBoundary
			i--
		case sStartBoundary:
			if index == 0 && bytes.HasPrefix(body[i:], boundary[2:]) {
				index = bl - 2
				i += index - 1
				continue
			}
			switch index {
			case bl - 2:
				if c == '-' {
					state = sEndBoundary
				} else if c != '\r' {
					return form{}, errInvalidMultipart
				}
				index++
			case bl - 1:
				if c != '\n' {
					return form{}, errInvalidMultipart
				}
				index = 0
				cur = &mpPart{}
				headerCount, headerSize = 0, 0
				state = sHeaderFieldStart
			default:
				if c != boundary[index+2] {
					return form{}, errInvalidMultipart
				}
				index++
			}
		case sHeaderFieldStart:
			if bytes.HasPrefix(body[i:], []byte("\r\n")) {
				if err := headersFinished(); err != nil {
					return form{}, err
				}
				dataMark = i + 2
				index = 0
				state = sPartData
				i++
				continue
			}
			index = 0
			if c != '\r' {
				if headerCount++; headerCount > 8 {
					return form{}, errInvalidMultipart
				}
				headerSize = 0
			}
			fieldMark = i
			state = sHeaderField
			i--
		case sHeaderField:
			if c == '\r' && index == 0 {
				fieldMark = -1
				state = sHeadersAlmostDone
				continue
			}
			colon := bytes.IndexByte(body[i:], ':')
			end := n
			if colon >= 0 {
				end = i + colon
			}
			k := end - i
			if colon >= 0 {
				k++
			}
			if err := advance(k); err != nil {
				return form{}, err
			}
			for _, b := range body[i:end] {
				if !isToken(b) {
					return form{}, errInvalidMultipart
				}
			}
			index += end - i
			if colon < 0 {
				i = n
				continue
			}
			if index == 0 {
				return form{}, errInvalidMultipart
			}
			i = end
			hField = append(hField, body[fieldMark:i]...)
			fieldMark = -1
			state = sHeaderValueStart
		case sHeaderValueStart:
			if c == ' ' {
				if err := advance(1); err != nil {
					return form{}, err
				}
				continue
			}
			valueMark = i
			state = sHeaderValue
			i--
		case sHeaderValue:
			cr := bytes.IndexByte(body[i:], '\r')
			end := n
			if cr >= 0 {
				end = i + cr
			}
			if err := advance(end - i); err != nil {
				return form{}, err
			}
			if cr < 0 {
				i = n
				continue
			}
			i = end
			hValue = append(hValue, body[valueMark:i]...)
			valueMark = -1
			headerEnd()
			headerSize = 0
			if bytes.HasPrefix(body[i:], []byte("\r\n")) {
				i++
				state = sHeaderFieldStart
			} else {
				state = sHeaderValueAlmostDone
			}
		case sHeaderValueAlmostDone:
			if c != '\n' {
				return form{}, errInvalidMultipart
			}
			state = sHeaderFieldStart
		case sHeadersAlmostDone:
			if c != '\n' {
				return form{}, errInvalidMultipart
			}
			if err := headersFinished(); err != nil {
				return form{}, err
			}
			dataMark = i + 1
			state = sPartData
		case sPartData:
			prev := index
			if index == 0 {
				j := bytes.Index(body[i:], boundary)
				if j < 0 {
					i = n
					continue
				}
				i0 := i + j
				after := i0 + bl
				if bytes.HasPrefix(body[after:], []byte("\r\n")) {
					if err := emit(i0); err != nil {
						return form{}, err
					}
					partEnd()
					cur = &mpPart{}
					headerCount, headerSize = 0, 0
					state = sHeaderFieldStart
					i = after + 1
					continue
				}
				index = bl - 1
				i = i0 + bl - 1
				c = body[i]
			}
			switch {
			case index < bl:
				if boundary[index] == c {
					index++
				} else {
					index = 0
				}
			case index == bl:
				index++
				switch c {
				case '\r':
					flags |= flagPart
				case '-':
					flags |= flagLast
				case ' ', '\t':
					if err := emit(i - bl); err != nil {
						return form{}, err
					}
					index = 0
					state = sBoundaryPadding
				default:
					index = 0
				}
			case index == bl+1:
				if flags&flagPart != 0 {
					if c == '\n' {
						flags &^= flagPart
						if err := emit(i - index); err != nil {
							return form{}, err
						}
						partEnd()
						cur = &mpPart{}
						headerCount, headerSize = 0, 0
						index = 0
						state = sHeaderFieldStart
						continue
					}
					index = 0
					flags &^= flagPart
				} else if flags&flagLast != 0 {
					if c == '-' {
						if err := emit(i - index); err != nil {
							return form{}, err
						}
						partEnd()
						state = sEnd
					} else {
						index = 0
					}
				}
			}
			if index == 0 && prev > 0 {
				i--
			}
		case sBoundaryPadding:
			switch {
			case index == 0 && c == '\r':
				index = 1
			case index == 1 && c == '\n':
				partEnd()
				cur = &mpPart{}
				headerCount, headerSize = 0, 0
				index = 0
				state = sHeaderFieldStart
			case index == 1 || (c != ' ' && c != '\t'):
				return form{}, errInvalidMultipart
			}
		case sEndBoundary:
			if index == bl-1 {
				if c != '-' {
					return form{}, errInvalidMultipart
				}
				index++
				state = sEnd
			}
		case sEnd:
			i = n
		}
	}
	return form{items}, nil
}
