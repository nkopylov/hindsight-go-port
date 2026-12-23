package markitdown

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"math"
	"regexp"
	"slices"
	"strings"
	"sync"
	"unicode/utf8"

	"github.com/klippa-app/go-pdfium"
	"github.com/klippa-app/go-pdfium/enums"
	pdferrors "github.com/klippa-app/go-pdfium/errors"
	"github.com/klippa-app/go-pdfium/references"
	"github.com/klippa-app/go-pdfium/requests"
	"github.com/klippa-app/go-pdfium/webassembly"
	"github.com/tetratelabs/wazero"
	"github.com/tetratelabs/wazero/api"
	"github.com/tetratelabs/wazero/experimental"
)

const (
	pdfInput       = 128 << 20
	pdfPageChars   = 100_000
	pdfTotalChars  = 2_000_000
	pdfOutputChars = 10_000_000
	// pdfMemoryPages is 512 MiB in pages of 64 KiB, for one file.
	pdfMemoryPages = 8_192
	pdfAtOnce      = 2
)

// pdfPool compiles PDFium at the first PDF. The module gets no file system.
var pdfPool = sync.OnceValues(func() (pdfium.Pool, error) {
	return webassembly.Init(webassembly.Config{
		MaxTotal: pdfAtOnce,
		FSConfig: wazero.NewFSConfig(),
		RuntimeConfig: wazero.NewRuntimeConfig().
			WithCoreFeatures(api.CoreFeaturesV2 | experimental.CoreFeaturesExceptionHandling).
			WithCloseOnContextDone(true).
			WithMemoryLimitPages(pdfMemoryPages),
		Stdout: io.Discard,
		Stderr: io.Discard,
	})
})

func isPDF(_ *job, f file) bool {
	return (f.ext == ".pdf" || strings.HasPrefix(f.mime, "application/pdf") || strings.HasPrefix(f.mime, "application/x-pdf")) &&
		!slices.ContainsFunc([]string{"PK\x03\x04", "PK\x05\x06", "PK\x07\x08"}, func(z string) bool { return bytes.HasPrefix(f.data, []byte(z)) })
}

func convertPDF(j *job, f file) (string, error) {
	if len(f.data) > pdfInput {
		return "", limitf("PDF input byte limit exceeded")
	}
	pool, err := pdfPool()
	if err != nil {
		return "", err
	}
	in, err := pool.GetInstanceWithContext(j.ctx)
	if err != nil {
		return "", err
	}
	killed := make(chan struct{})
	stop := context.AfterFunc(j.ctx, func() {
		defer close(killed)
		_ = in.Kill()
	})
	defer func() {
		if stop() {
			_ = in.Close()
		} else {
			<-killed
		}
	}()

	opened, err := in.OpenDocument(&requests.OpenDocument{File: &f.data})
	if errors.Is(err, pdferrors.ErrPassword) {
		return "", errors.New("the PDF is protected by a password")
	}
	if err != nil {
		return "", fmt.Errorf("the PDF cannot be read: %w", err)
	}
	count, err := in.FPDF_GetPageCount(&requests.FPDF_GetPageCount{Document: opened.Document})
	if err != nil {
		return "", err
	}

	// A document without any form keeps the layout's text; one form page makes all of it plain text.
	var parts []string
	var prose strings.Builder
	forms, chars, size := 0, 0, 0
	for i := range count.PageCount {
		p, err := readPDFPage(in, opened.Document, i)
		if err != nil {
			// PDFium out of memory reports the stack of the module.
			reason, _, _ := strings.Cut(err.Error(), "\n")
			if strings.Contains(reason, "wasm error") {
				reason = "it is damaged or needs too much memory"
			}
			var limit *LimitError
			if errors.As(err, &limit) {
				return "", err
			}
			return "", fmt.Errorf("page %d of the PDF cannot be read: %s", i+1, reason)
		}
		if chars += len(p.glyphs); chars > pdfTotalChars {
			return "", limitf("PDF total character limit exceeded")
		}
		text, form, err := p.form()
		if err != nil {
			return "", err
		}
		if form {
			forms++
		} else {
			text = strip(p.plain())
		}
		if strip(text) != "" {
			parts = append(parts, text)
			if size += len(text); size > 4*pdfOutputChars {
				return "", limitf("PDF output character limit exceeded")
			}
		}
		if forms == 0 {
			prose.WriteString(p.layout())
		}
	}
	text := prose.String()
	if forms > 0 {
		text = strip(strings.Join(parts, "\n\n"))
	}
	text = mergeNumbering(text)
	if utf8.RuneCountInString(text) > pdfOutputChars {
		return "", limitf("PDF output character limit exceeded")
	}
	return text, nil
}

type box struct{ x0, y0, x1, y1 float64 }

func (b box) width() float64  { return b.x1 - b.x0 }
func (b box) height() float64 { return b.y1 - b.y0 }

func (b box) union(o box) box {
	return box{min(b.x0, o.x0), min(b.y0, o.y0), max(b.x1, o.x1), max(b.y1, o.y1)}
}

// glyph is a character with the box from its origin to its advance and one font size high.
type glyph struct {
	box
	text    string
	upright bool
}

// size is the font size.
func (g glyph) size() float64 {
	if g.upright {
		return g.height()
	}
	return g.width()
}

type pdfPage struct {
	width, height float64
	glyphs        []glyph
}

func readPDFPage(in pdfium.Pdfium, doc references.FPDF_DOCUMENT, index int) (*pdfPage, error) {
	ref := requests.Page{ByIndex: &requests.PageByIndex{Document: doc, Index: index}}
	rotation, err := in.FPDFPage_GetRotation(&requests.FPDFPage_GetRotation{Page: ref})
	if err != nil {
		return nil, err
	}
	turn := rotation.PageRotation
	sideways := turn == enums.FPDF_PAGE_ROTATION_90_CW || turn == enums.FPDF_PAGE_ROTATION_270_CW
	var media box
	if m, err := in.FPDFPage_GetMediaBox(&requests.FPDFPage_GetMediaBox{Page: ref}); err == nil {
		media = box{float64(m.Left), float64(m.Bottom), float64(m.Right), float64(m.Top)}
	} else {
		size, err := in.FPDF_GetPageSizeByIndex(&requests.FPDF_GetPageSizeByIndex{Document: doc, Index: index})
		if err != nil {
			return nil, err
		}
		media = box{0, 0, size.Width, size.Height}
		if sideways {
			media.x1, media.y1 = size.Height, size.Width
		}
	}
	p := &pdfPage{width: media.width(), height: media.height()}
	place := matrix{1, 0, 0, 1, -media.x0, -media.y0}
	switch turn {
	case enums.FPDF_PAGE_ROTATION_90_CW:
		place = matrix{0, -1, 1, 0, -media.y0, media.x1}
	case enums.FPDF_PAGE_ROTATION_180_CW:
		place = matrix{-1, 0, 0, -1, media.x1, media.y1}
	case enums.FPDF_PAGE_ROTATION_270_CW:
		place = matrix{0, 1, -1, 0, media.y1, -media.x0}
	}
	if sideways {
		p.width, p.height = p.height, p.width
	}

	loaded, err := in.FPDFText_LoadPage(&requests.FPDFText_LoadPage{Page: ref})
	if err != nil {
		return nil, err
	}
	text := loaded.TextPage
	defer func() { _, _ = in.FPDFText_ClosePage(&requests.FPDFText_ClosePage{TextPage: text}) }()
	count, err := in.FPDFText_CountChars(&requests.FPDFText_CountChars{TextPage: text})
	if err != nil {
		return nil, err
	}
	font := pdfFont{in: in, text: text}
	var at struct{ x, y float64 }
	for i := range count.Count {
		generated, err := in.FPDFText_IsGenerated(&requests.FPDFText_IsGenerated{TextPage: text, Index: i})
		if err != nil {
			return nil, err
		}
		u, err := in.FPDFText_GetUnicode(&requests.FPDFText_GetUnicode{TextPage: text, Index: i})
		if err != nil {
			return nil, err
		}
		r := rune(u.Unicode) //nolint:gosec // a code point
		if generated.IsGenerated || r == 0 {
			continue
		}
		// PDFium marks a hyphen at a line end with one of these.
		if r == 2 || r == 0xFFFE {
			r = '-'
		}
		origin, err := in.FPDFText_GetCharOrigin(&requests.FPDFText_GetCharOrigin{TextPage: text, Index: i})
		if err != nil {
			continue
		}
		if err := font.load(i); err != nil {
			return nil, err
		}
		if len(p.glyphs) >= pdfPageChars {
			return nil, limitf("PDF per-page character limit exceeded")
		}
		m := font.matrix.then(place)
		if math.IsNaN(origin.X+origin.Y+m.a+m.b+m.c+m.d+font.size) || math.IsInf(origin.X+origin.Y+m.a+m.b+m.c+m.d+font.size, 0) {
			continue
		}
		m.e, m.f = place.apply(origin.X, origin.Y)
		if n := len(p.glyphs); n > 0 && at.x == origin.X && at.y == origin.Y {
			// PDFium spells a ligature out at one place.
			p.glyphs[n-1].text += string(r)
			p.glyphs[n-1].box = m.box(font.looseWidth(i, origin.X, origin.Y), font.descent, font.size)
			continue
		}
		at.x, at.y = origin.X, origin.Y
		p.glyphs = append(p.glyphs, glyph{
			box:     m.box(font.width(i, r, origin.X, origin.Y), font.descent, font.size),
			text:    string(r),
			upright: m.a*m.d > 0 && m.b*m.c <= 0,
		})
	}
	return p, nil
}

type matrix struct{ a, b, c, d, e, f float64 }

func (m matrix) then(n matrix) matrix {
	e, f := n.apply(m.e, m.f)
	return matrix{m.a*n.a + m.b*n.c, m.a*n.b + m.b*n.d, m.c*n.a + m.d*n.c, m.c*n.b + m.d*n.d, e, f}
}

func (m matrix) apply(x, y float64) (float64, float64) {
	return m.a*x + m.c*y + m.e, m.b*x + m.d*y + m.f
}

func (m matrix) box(width, descent, size float64) box {
	x0, y0 := m.apply(0, descent)
	x1, y1 := m.apply(width, descent+size)
	return box{min(x0, x1), min(y0, y1), max(x0, x1), max(y0, y1)}
}

// pdfFont is the font of the text object the last glyph came from.
type pdfFont struct {
	in     pdfium.Pdfium
	text   references.FPDF_TEXTPAGE
	ref    references.FPDF_FONT
	matrix matrix
	size   float64
	// descent and the widths are for the size.
	descent float64
	widths  map[rune]float64
}

// load reads the font of a glyph, unless it has the matrix and size of the glyph before: then
// both belong to one text object.
func (f *pdfFont) load(index int) error {
	got, err := f.in.FPDFText_GetMatrix(&requests.FPDFText_GetMatrix{TextPage: f.text, Index: index})
	if err != nil {
		return err
	}
	size, err := f.in.FPDFText_GetFontSize(&requests.FPDFText_GetFontSize{TextPage: f.text, Index: index})
	if err != nil {
		return err
	}
	g := got.Matrix
	m := matrix{float64(g.A), float64(g.B), float64(g.C), float64(g.D), float64(g.E), float64(g.F)}
	if f.widths != nil && m == f.matrix && size.FontSize == f.size {
		return nil
	}
	f.matrix, f.size, f.descent, f.widths, f.ref = m, size.FontSize, 0, map[rune]float64{}, ""
	object, err := f.in.FPDFText_GetTextObject(&requests.FPDFText_GetTextObject{TextPage: f.text, Index: index})
	if err != nil {
		return nil //nolint:nilerr // the loose box still gives a width
	}
	font, err := f.in.FPDFTextObj_GetFont(&requests.FPDFTextObj_GetFont{PageObject: object.TextObject})
	if err != nil {
		return nil //nolint:nilerr // as above
	}
	f.ref = font.Font
	if d, err := f.in.FPDFFont_GetDescent(&requests.FPDFFont_GetDescent{Font: f.ref, FontSize: float32(f.size)}); err == nil {
		f.descent = float64(d.Descent)
	}
	return nil
}

// looseWidth reaches from the origin to the end of the glyph's box, which also covers ink beyond
// the advance.
func (f *pdfFont) looseWidth(index int, x, y float64) float64 {
	l, err := f.in.FPDFText_GetLooseCharBox(&requests.FPDFText_GetLooseCharBox{TextPage: f.text, Index: index})
	if err != nil {
		return 0
	}
	switch m := f.matrix; {
	case math.Abs(m.a) >= math.Abs(m.b) && m.a > 0:
		return (float64(l.Rect.Right) - x) / m.a
	case math.Abs(m.a) >= math.Abs(m.b) && m.a < 0:
		return (float64(l.Rect.Left) - x) / m.a
	case m.b > 0:
		return (float64(l.Rect.Top) - y) / m.b
	case m.b < 0:
		return (float64(l.Rect.Bottom) - y) / m.b
	}
	return 0
}

func (f *pdfFont) width(index int, r rune, x, y float64) float64 {
	if w, ok := f.widths[r]; ok {
		return w
	}
	if f.ref != "" {
		got, err := f.in.FPDFFont_GetGlyphWidth(&requests.FPDFFont_GetGlyphWidth{Font: f.ref, Glyph: uint32(r), FontSize: float32(f.size)}) //nolint:gosec // a code point
		if err == nil && got.GlyphWidth > 0 {
			f.widths[r] = float64(got.GlyphWidth)
			return f.widths[r]
		}
	}
	return f.looseWidth(index, x, y)
}

var partialNumber = regexp.MustCompile(`^\.\p{Nd}+$`)

// mergeNumbering joins a line that is only a number such as ".1" with the next line of text.
func mergeNumbering(text string) string {
	lines := strings.Split(text, "\n")
	var out []string
	for i := 0; i < len(lines); i++ {
		number := strip(lines[i])
		if partialNumber.MatchString(number) {
			next := i + 1
			for next < len(lines) && strip(lines[next]) == "" {
				next++
			}
			if next < len(lines) {
				out = append(out, number+" "+strip(lines[next]))
				i = next
				continue
			}
		}
		out = append(out, lines[i])
	}
	return strings.Join(out, "\n")
}
