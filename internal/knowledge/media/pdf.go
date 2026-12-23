package media

import (
	"context"
	"errors"
	"image"
	"iter"
	"math"
	"strings"
	"sync"
	"time"

	"github.com/klippa-app/go-pdfium"
	"github.com/klippa-app/go-pdfium/enums"
	pdferrors "github.com/klippa-app/go-pdfium/errors"
	"github.com/klippa-app/go-pdfium/references"
	"github.com/klippa-app/go-pdfium/requests"

	"github.com/nkopylov/hindsight-go-port/internal/knowledge/kb"
	"github.com/nkopylov/hindsight-go-port/internal/pdfpool"
)

const (
	pdfBandPixels = 2048
	// pdfChunk is how many pages are rendered, and held, at a time.
	pdfChunk = 8
	// pdfPackers is how many drawn pages may wait for their PNG.
	pdfPackers = 2
	// pdfMaxText bounds the text layer of one file, which is held whole.
	pdfMaxText = 64 << 20
)

// pdfCallTime bounds one call: the text of a PDF or one group of its pages.
var pdfCallTime = 180 * time.Second

var pdfBands = [][2]float64{{0, 0.5}, {0.25, 0.75}, {0.5, 1}}

// PDFOptions are the settings of a bank a PDF is split with.
type PDFOptions struct {
	PagePixels int
	MaxPages   int
	Bands      bool
}

type pdfFile struct {
	pdfium.Pdfium
	doc references.FPDF_DOCUMENT
}

type renderedPage struct {
	number int
	png    []byte
	bands  [][]byte
}

// SplitPDF gives a picture per page, with its text layer. Pages are rendered as they are asked for; a
// page that cannot be loaded is left out.
func SplitPDF(ctx context.Context, src Source, o PDFOptions) iter.Seq2[kb.Draft, error] {
	return func(yield func(kb.Draft, error) bool) {
		var texts []*string
		err := withPDF(ctx, src, func(f pdfFile) (err error) {
			texts, err = f.texts(o.MaxPages)
			return err
		})
		if err != nil {
			yield(kb.Draft{}, err)
			return
		}
		embed := StripRepeatedLines(texts)
		rendered := false
		for start := 0; start < len(texts); start += pdfChunk {
			var pages []renderedPage
			err := withPDF(ctx, src, func(f pdfFile) error {
				var err error
				pages, err = f.render(start, min(start+pdfChunk, len(texts)), o)
				return err
			})
			if err != nil {
				yield(kb.Draft{}, err)
				return
			}
			for i, p := range pages {
				rendered = true
				number := p.number + 1
				d := kb.Draft{Modality: kb.Image, Text: texts[p.number], Data: p.png, MIME: "image/png", Page: &number,
					Bands: p.bands, EmbedText: embed[p.number]}
				pages[i] = renderedPage{}
				if !yield(Clean(d), nil) {
					return
				}
			}
		}
		if !rendered {
			yield(kb.Draft{}, errorf("no page of the PDF could be rendered"))
		}
	}
}

func withPDF(ctx context.Context, src Source, fn func(pdfFile) error) error {
	r, err := src.open()
	if err != nil {
		return err
	}
	defer func() { _ = r.close() }()
	if r.size == 0 {
		return errorf("unreadable PDF: Failed to load document (PDFium: Data format error).")
	}
	err = pdfpool.Run(ctx, pdfCallTime, func(in pdfium.Pdfium) error {
		opened, err := in.OpenDocument(&requests.OpenDocument{FileReader: r, FileReaderSize: r.size})
		if err != nil {
			if pdfpool.Crashed(err) {
				return err
			}
			return errorf("unreadable PDF: Failed to load document (PDFium: %s).", openError(err))
		}
		return fn(pdfFile{in, opened.Document})
	})
	switch {
	case errors.Is(err, pdfpool.ErrTimeout):
		return errorf("rendering this PDF took over %.0fs", pdfCallTime.Seconds())
	case pdfpool.Crashed(err):
		return errorf("the PDF renderer crashed on this file")
	}
	return err
}

// openError is pypdfium2's name of the reason a document cannot be opened.
func openError(err error) string {
	switch {
	case errors.Is(err, pdferrors.ErrFile):
		return "File access error"
	case errors.Is(err, pdferrors.ErrFormat):
		return "Data format error"
	case errors.Is(err, pdferrors.ErrPassword):
		return "Incorrect password error"
	case errors.Is(err, pdferrors.ErrSecurity):
		return "Unsupported security scheme error"
	case errors.Is(err, pdferrors.ErrPage):
		return "Page not found or content error"
	}
	return "Unknown error"
}

func (f pdfFile) texts(maxPages int) ([]*string, error) {
	count, err := f.FPDF_GetPageCount(&requests.FPDF_GetPageCount{Document: f.doc})
	if err != nil {
		return nil, err
	}
	switch n := count.PageCount; {
	case n < 1:
		return nil, errorf("unreadable PDF: Failed to load document (PDFium: Success).")
	case n > maxPages:
		return nil, errorf("PDF has %d pages; the limit is %d", n, maxPages)
	}
	out := make([]*string, count.PageCount)
	size := 0
	for i := range out {
		s, err := f.text(i)
		if pdfpool.Crashed(err) {
			return nil, err
		}
		if err != nil || s == "" {
			continue
		}
		if size += len(s); size > pdfMaxText {
			return nil, errorf("the text of the PDF is larger than %d MB", pdfMaxText>>20)
		}
		out[i] = &s
	}
	return out, nil
}

func (f pdfFile) load(number int) (requests.Page, func(), error) {
	p, err := f.FPDF_LoadPage(&requests.FPDF_LoadPage{Document: f.doc, Index: number})
	if err != nil {
		return requests.Page{}, nil, err
	}
	return requests.Page{ByReference: &p.Page}, func() {
		_, _ = f.FPDF_ClosePage(&requests.FPDF_ClosePage{Page: p.Page})
	}, nil
}

func (f pdfFile) text(number int) (string, error) {
	page, closePage, err := f.load(number)
	if err != nil {
		return "", err
	}
	defer closePage()
	loaded, err := f.FPDFText_LoadPage(&requests.FPDFText_LoadPage{Page: page})
	if err != nil {
		return "", err
	}
	text := loaded.TextPage
	defer func() { _, _ = f.FPDFText_ClosePage(&requests.FPDFText_ClosePage{TextPage: text}) }()
	count, err := f.FPDFText_CountChars(&requests.FPDFText_CountChars{TextPage: text})
	if err != nil {
		return "", err
	}
	// PDFium reads past the range when it starts or ends with characters that are not in the text.
	first, last := 0, count.Count-1
	for _, end := range []struct {
		at   *int
		step int
	}{{&first, 1}, {&last, -1}} {
		for ; first <= last; *end.at += end.step {
			_, err := f.FPDFText_GetTextIndexFromCharIndex(&requests.FPDFText_GetTextIndexFromCharIndex{TextPage: text, NCharIndex: *end.at})
			if err == nil {
				break
			}
			if pdfpool.Crashed(err) {
				return "", err
			}
		}
	}
	if first > last {
		return "", nil
	}
	got, err := f.FPDFText_GetText(&requests.FPDFText_GetText{TextPage: text, StartIndex: first, Count: last - first + 1})
	if err != nil {
		return "", err
	}
	// PDFium marks a soft hyphen inside a word with U+FFFE.
	return strip(strings.ReplaceAll(got.Text, "\ufffe", "")), nil
}

// render draws the pages from start to end, and packs each while the next ones are drawn.
func (f pdfFile) render(start, end int, o PDFOptions) ([]renderedPage, error) {
	longest := o.PagePixels
	if o.Bands {
		longest = max(longest, pdfBandPixels)
	}
	pages := make([]renderedPage, end-start)
	packed := make([]bool, end-start)
	var wg sync.WaitGroup
	defer wg.Wait()
	slots := make(chan struct{}, pdfPackers)
	for i := range pages {
		slots <- struct{}{}
		sharp, err := f.picture(start+i, longest)
		if err != nil {
			<-slots
			if pdfpool.Crashed(err) {
				return nil, err
			}
			continue
		}
		wg.Go(func() {
			defer func() { <-slots }()
			var err error
			pages[i], err = encodePage(sharp, start+i, o)
			packed[i] = err == nil
			pixels.Put(&sharp.Pix)
		})
	}
	wg.Wait()
	out := pages[:0]
	for i, p := range pages {
		if packed[i] {
			out = append(out, p)
		}
	}
	return out, nil
}

func encodePage(sharp *image.NRGBA, number int, o PDFOptions) (renderedPage, error) {
	out := renderedPage{number: number}
	var err error
	if out.png, err = encodePNG(thumbnail(sharp, o.PagePixels)); err != nil || !o.Bands {
		return out, err
	}
	b := sharp.Bounds()
	for _, band := range pdfBands {
		rows := image.Rect(0, int(band[0]*float64(b.Dy())), b.Dx(), int(band[1]*float64(b.Dy())))
		data, err := encodePNG(sharp.SubImage(rows).(*image.NRGBA))
		if err != nil {
			return out, err
		}
		out.bands = append(out.bands, data)
	}
	return out, nil
}

var pixels sync.Pool

// blankPicture has pixels of any colour.
func blankPicture(width, height int) *image.NRGBA {
	n := 4 * width * height
	if p, ok := pixels.Get().(*[]uint8); ok && cap(*p) >= n {
		return &image.NRGBA{Pix: (*p)[:n], Stride: 4 * width, Rect: image.Rect(0, 0, width, height)}
	}
	return image.NewNRGBA(image.Rect(0, 0, width, height))
}

// picture is a page on white, its longest side as many pixels.
func (f pdfFile) picture(number, longest int) (*image.NRGBA, error) {
	page, closePage, err := f.load(number)
	if err != nil {
		return nil, err
	}
	defer closePage()
	w, err := f.FPDF_GetPageWidthF(&requests.FPDF_GetPageWidthF{Page: page})
	if err != nil {
		return nil, err
	}
	h, err := f.FPDF_GetPageHeightF(&requests.FPDF_GetPageHeightF{Page: page})
	if err != nil {
		return nil, err
	}
	pageWidth, pageHeight := float64(w.PageWidth), float64(h.PageHeight)
	scale := float64(longest) / max(pageWidth, pageHeight, 1)
	width, height := int(math.Ceil(pageWidth*scale)), int(math.Ceil(pageHeight*scale))
	if width < 1 || height < 1 {
		return nil, errors.New("the page has no size")
	}
	created, err := f.FPDFBitmap_CreateEx(&requests.FPDFBitmap_CreateEx{Width: width, Height: height, Format: enums.FPDF_BITMAP_FORMAT_BGR, Pointer: uint64(0)})
	if err != nil {
		return nil, err
	}
	bitmap := created.Bitmap
	defer func() { _, _ = f.FPDFBitmap_Destroy(&requests.FPDFBitmap_Destroy{Bitmap: bitmap}) }()
	stride, err := f.FPDFBitmap_GetStride(&requests.FPDFBitmap_GetStride{Bitmap: bitmap})
	if err != nil {
		return nil, err
	}
	if stride.Stride < 3*width {
		return nil, errors.New("no memory for the picture of the page")
	}
	// The buffer is a view of the module's memory, which moves when it grows: it is asked for again
	// after the page is drawn.
	paper, err := f.FPDFBitmap_GetBuffer(&requests.FPDFBitmap_GetBuffer{Bitmap: bitmap})
	if err != nil {
		return nil, err
	}
	for i := range paper.Buffer {
		paper.Buffer[i] = 0xff
	}
	if _, err := f.FPDF_RenderPageBitmap(&requests.FPDF_RenderPageBitmap{Bitmap: bitmap, Page: page, SizeX: width, SizeY: height, Flags: enums.FPDF_RENDER_FLAG_ANNOT}); err != nil {
		return nil, err
	}
	buffer, err := f.FPDFBitmap_GetBuffer(&requests.FPDFBitmap_GetBuffer{Bitmap: bitmap})
	if err != nil {
		return nil, err
	}
	out := blankPicture(width, height)
	for y := range height {
		row := buffer.Buffer[y*stride.Stride:][:3*width]
		to := out.Pix[y*out.Stride:][:4*width]
		for len(row) >= 3 && len(to) >= 4 {
			to[0], to[1], to[2], to[3] = row[2], row[1], row[0], 0xff
			row, to = row[3:], to[4:]
		}
	}
	return out, nil
}
