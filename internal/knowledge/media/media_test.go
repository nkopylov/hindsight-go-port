package media

import (
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"hash/crc32"
	"image"
	"image/color"
	"image/png"
	"os"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	"golang.org/x/image/bmp"

	"github.com/nkopylov/hindsight-go-port/internal/knowledge/kb"
)

func refused(t *testing.T, err error, want string) {
	t.Helper()
	var m *kb.MediaError
	if !errors.As(err, &m) || !strings.Contains(m.Msg, want) {
		t.Fatalf("err = %v, want a MediaError with %q", err, want)
	}
}

func pngOf(t testing.TB, w, h int, c color.Color) []byte {
	t.Helper()
	img := image.NewNRGBA(image.Rect(0, 0, w, h))
	for y := range h {
		for x := range w {
			img.Set(x, y, c)
		}
	}
	data, err := encodePNG(img)
	if err != nil {
		t.Fatal(err)
	}
	return data
}

// pdfOf has a page of size w by h for each text.
func pdfOf(w, h int, texts ...string) []byte {
	var out bytes.Buffer
	var at []int
	object := func(s string) {
		at = append(at, out.Len())
		fmt.Fprintf(&out, "%d 0 obj\n%s\nendobj\n", len(at), s)
	}
	out.WriteString("%PDF-1.4\n")
	object("<< /Type /Catalog /Pages 2 0 R >>")
	var kids strings.Builder
	for i := range texts {
		fmt.Fprintf(&kids, "%d 0 R ", 4+2*i)
	}
	object(fmt.Sprintf("<< /Type /Pages /Kids [%s] /Count %d >>", kids.String(), len(texts)))
	object("<< /Type /Font /Subtype /Type1 /BaseFont /Helvetica >>")
	for i, s := range texts {
		object(fmt.Sprintf("<< /Type /Page /Parent 2 0 R /MediaBox [0 0 %d %d] /Contents %d 0 R /Resources << /Font << /F1 3 0 R >> >> >>", w, h, 5+2*i))
		s = "BT /F1 24 Tf 40 700 Td (" + strings.ReplaceAll(s, "\n", ") Tj 0 -30 Td (") + ") Tj ET"
		object(fmt.Sprintf("<< /Length %d >>stream\n%s\nendstream", len(s), s))
	}
	xref := out.Len()
	fmt.Fprintf(&out, "xref\n0 %d\n0000000000 65535 f \n", len(at)+1)
	for _, o := range at {
		fmt.Fprintf(&out, "%010d 00000 n \n", o)
	}
	fmt.Fprintf(&out, "trailer << /Size %d /Root 1 0 R >>\nstartxref\n%d\n%%%%EOF", len(at)+1, xref)
	return out.Bytes()
}

func pagesOf(ctx context.Context, data []byte, o PDFOptions) ([]kb.Draft, error) {
	var out []kb.Draft
	for d, err := range SplitPDF(ctx, Source{Data: data}, o) {
		if err != nil {
			return out, err
		}
		out = append(out, d)
	}
	return out, nil
}

func TestClassifyUsesExtensionThenContentType(t *testing.T) {
	for _, c := range []struct {
		contentType, filename string
		kind                  Kind
		mediaType             kb.MediaType
	}{
		{"application/octet-stream", "manual.PDF", KindPDF, kb.MediaDocument},
		{"application/octet-stream", "photo.jpeg", KindImage, kb.MediaImage},
		{"audio/mpeg", "", KindAudio, kb.MediaAudio},
		{"application/octet-stream", "talk.mov", KindVideo, kb.MediaVideo},
		{"text/plain", "notes", KindText, kb.MediaText},
		{"application/octet-stream", "spec.docx", KindText, kb.MediaDocument},
		{"application/json", "", KindText, kb.MediaText},
		{" Text/HTML; charset=utf-8", "page", KindText, kb.MediaText},
		{"application/zip", "archive.zip", "", ""},
	} {
		got := Classify(c.contentType, c.filename)
		if got != c.kind {
			t.Errorf("Classify(%q, %q) = %q, want %q", c.contentType, c.filename, got, c.kind)
		}
		if got != "" && MediaTypeOf(got, c.filename) != c.mediaType {
			t.Errorf("MediaTypeOf(%q, %q) = %q, want %q", got, c.filename, MediaTypeOf(got, c.filename), c.mediaType)
		}
	}
}

func TestPDFLimitsAndPlainPages(t *testing.T) {
	ctx := context.Background()
	data := pdfOf(612, 792, "Invoices are emailed monthly", "And paid")
	pages, err := pagesOf(ctx, data, PDFOptions{PagePixels: 256, MaxPages: 2})
	if err != nil || len(pages) != 2 {
		t.Fatalf("%d pages, %v", len(pages), err)
	}
	if p := pages[0]; *p.Text != "Invoices are emailed monthly" || p.Modality != kb.Image || *p.Page != 1 || p.MIME != "image/png" || p.Bands != nil {
		t.Errorf("page 1 = %+v", p)
	}
	if s := size(t, pages[0].Data); s != (image.Point{198, 256}) {
		t.Errorf("size = %v", s)
	}
	_, err = pagesOf(ctx, data, PDFOptions{PagePixels: 256, MaxPages: 1})
	refused(t, err, "PDF has 2 pages; the limit is 1")
	_, err = pagesOf(ctx, nil, PDFOptions{PagePixels: 256, MaxPages: 1})
	refused(t, err, "unreadable PDF")
}

func TestPDFTakingTooLongIsRefusedAndTheNextRenders(t *testing.T) {
	ctx := context.Background()
	data := pdfOf(612, 792, strings.Repeat("many words\n", 2000))
	old := pdfCallTime
	pdfCallTime = time.Millisecond
	_, err := pagesOf(ctx, data, PDFOptions{PagePixels: 256, MaxPages: 9})
	pdfCallTime = old
	refused(t, err, "rendering this PDF took over")
	if pages, err := pagesOf(ctx, data, PDFOptions{PagePixels: 256, MaxPages: 9}); err != nil || len(pages) != 1 {
		t.Fatalf("%d pages, %v", len(pages), err)
	}
	ended, cancel := context.WithCancel(ctx)
	cancel()
	if _, err := pagesOf(ended, data, PDFOptions{PagePixels: 256, MaxPages: 9}); !errors.Is(err, context.Canceled) {
		t.Errorf("err = %v, want a cancelled context", err)
	}
}

func TestPDFsAreSplitAtTheSameTimeAndCanBeAbandoned(t *testing.T) {
	data := pdfOf(612, 792, strings.Split(strings.Repeat("page ", 20), " ")...)
	var g sync.WaitGroup
	for range 8 {
		g.Go(func() {
			for d, err := range SplitPDF(context.Background(), Source{Data: data}, PDFOptions{PagePixels: 64, MaxPages: 100}) {
				if err != nil {
					t.Error(err)
				}
				if *d.Page == 3 {
					break
				}
			}
			if pages, err := pagesOf(context.Background(), data, PDFOptions{PagePixels: 64, MaxPages: 100}); err != nil || len(pages) != 21 {
				t.Errorf("%d pages, %v", len(pages), err)
			}
		})
	}
	g.Wait()
}

func TestHugePagesKeepTheirPictureSmall(t *testing.T) {
	for _, s := range [][2]int{{200_000, 200_000}, {1_000_000, 10}, {1, 1}, {2_000_000_000, 2_000_000_000}, {0, 0}} {
		pages, err := pagesOf(context.Background(), pdfOf(s[0], s[1], "x"), PDFOptions{PagePixels: 512, MaxPages: 9})
		if err != nil || len(pages) != 1 {
			t.Fatalf("%v: %d pages, %v", s, len(pages), err)
		}
		if got := size(t, pages[0].Data); max(got.X, got.Y) != 512 {
			t.Errorf("%v: size %v", s, got)
		}
	}
}

func TestImageIsKeptOrConverted(t *testing.T) {
	data := pngOf(t, 300, 300, color.NRGBA{0, 255, 0, 255})
	d, err := SplitImage(Source{Data: data}, MaxMegapixels)
	if err != nil || !bytes.Equal(d[0].Data, data) || d[0].MIME != "image/png" || *d[0].Page != 1 {
		t.Fatalf("%v, %v", d, err)
	}
	var b bytes.Buffer
	if err := bmp.Encode(&b, image.NewGray(image.Rect(0, 0, 8, 8))); err != nil {
		t.Fatal(err)
	}
	if d, err = SplitImage(Source{Data: b.Bytes()}, MaxMegapixels); err != nil || d[0].MIME != "image/png" || SniffImageMIME(d[0].Data) != "image/png" {
		t.Fatalf("%v, %v", d, err)
	}
	_, err = SplitImage(Source{Data: []byte("not an image")}, MaxMegapixels)
	refused(t, err, "unreadable image: cannot identify image file")
	_, err = SplitImage(Source{}, MaxMegapixels)
	refused(t, err, "unreadable image: cannot identify image file")
	_, err = SplitImage(Source{Data: append([]byte("\x00\x00\x00\x18ftypheic"), make([]byte, 90)...)}, MaxMegapixels)
	refused(t, err, "HEIC pictures are not supported")
}

func TestSpriteGoesOnAContrastingBackground(t *testing.T) {
	sprite := image.NewNRGBA(image.Rect(0, 0, 32, 32))
	for y := 8; y < 24; y++ {
		for x := 8; x < 24; x++ {
			sprite.SetNRGBA(x, y, color.NRGBA{250, 250, 250, 255})
		}
	}
	data, err := encodePNG(sprite)
	if err != nil {
		t.Fatal(err)
	}
	d, err := SplitImage(Source{Data: data}, MaxMegapixels)
	if err != nil {
		t.Fatal(err)
	}
	img, err := png.Decode(bytes.NewReader(d[0].Data))
	if err != nil {
		t.Fatal(err)
	}
	if img.Bounds().Dx() != 256 || color.NRGBAModel.Convert(img.At(0, 0)) != (color.NRGBA{32, 32, 32, 255}) {
		t.Errorf("%v, corner %v", img.Bounds(), img.At(0, 0))
	}
}

func TestSixteenBitGreyKeepsItsContent(t *testing.T) {
	img := image.NewGray16(image.Rect(0, 0, 256, 256))
	for i := range img.Pix {
		img.Pix[i] = uint8(i / 2 % 256) //nolint:gosec // a byte
	}
	var b bytes.Buffer
	if err := png.Encode(&b, img); err != nil {
		t.Fatal(err)
	}
	p, err := rgbPicture(b.Bytes())
	if err != nil {
		t.Fatal(err)
	}
	for x := range 256 {
		if got := p.NRGBAAt(x, 0); got != (color.NRGBA{uint8(x), uint8(x), uint8(x), 255}) { //nolint:gosec // a byte
			t.Fatalf("pixel %d = %v", x, got)
		}
	}
}

// pngHeader is a PNG that says it is w by h and has nearly no data.
func pngHeader(w, h uint32) []byte {
	chunk := func(name string, body []byte) []byte {
		b := binary.BigEndian.AppendUint32(nil, uint32(len(body))) //nolint:gosec // short
		part := append([]byte(name), body...)
		return binary.BigEndian.AppendUint32(append(b, part...), crc32.ChecksumIEEE(part))
	}
	head := binary.BigEndian.AppendUint32(binary.BigEndian.AppendUint32(nil, w), h)
	out := append([]byte("\x89PNG\r\n\x1a\n"), chunk("IHDR", append(head, 8, 2, 0, 0, 0))...)
	return append(append(out, chunk("IDAT", []byte{0x78, 0x9c})...), chunk("IEND", nil)...)
}

func TestImageOverThePixelLimitIsRefusedBeforeItIsDecoded(t *testing.T) {
	big := pngOf(t, 2000, 1000, color.NRGBA{10, 20, 30, 255})
	_, err := SplitImage(Source{Data: big}, 1)
	refused(t, err, "image is 2000x1000 (2 MP); the limit is 1 MP (HINDSIGHT_API_KB_MAX_IMAGE_MEGAPIXELS)")
	if _, err := SplitImage(Source{Data: big}, 2); err != nil {
		t.Error(err)
	}
	var before, after runtime.MemStats
	runtime.ReadMemStats(&before)
	_, err = SplitImage(Source{Data: pngHeader(100_000, 100_000)}, MaxMegapixels)
	refused(t, err, "the limit is 178 MP")
	_, err = JudgePicture(pngHeader(100_000, 100_000))
	refused(t, err, "the limit is 178 MP")
	// Enlarged to a short side of 256 pixels, these would pass the limit.
	_, err = SplitImage(Source{Data: pngOf(t, 100_000, 1, color.Black)}, MaxMegapixels)
	refused(t, err, "the limit is 178 MP")
	runtime.ReadMemStats(&after)
	if used := after.TotalAlloc - before.TotalAlloc; used > 32<<20 {
		t.Errorf("used %d MB", used>>20)
	}
}

func TestDamagedImagesAreRefused(t *testing.T) {
	entries, err := os.ReadDir("testdata/files")
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range entries {
		if Classify("", e.Name()) != KindImage {
			continue
		}
		data, err := os.ReadFile("testdata/files/" + e.Name())
		if err != nil {
			t.Fatal(err)
		}
		for i := 0; i < len(data); i += 1 + len(data)/40 {
			for _, damaged := range [][]byte{data[:i], append(append(bytes.Clone(data[:i]), data[i]^0xa5), data[i+1:]...)} {
				var m *kb.MediaError
				if _, err := SplitImage(Source{Data: damaged}, 4); err != nil && !errors.As(err, &m) {
					t.Fatalf("%s, byte %d: %v", e.Name(), i, err)
				}
			}
		}
	}
}

func TestTextWindows(t *testing.T) {
	enc := encoding(t)
	var paragraphs []string
	for i := range 30 {
		paragraphs = append(paragraphs, fmt.Sprintf("Paragraph %d. ", i)+strings.Repeat("word ", 80))
	}
	drafts := SplitText(enc, strings.Join(paragraphs, "\n\n"), 128)
	windows := map[string]bool{}
	for _, d := range drafts {
		if d.WindowText == nil || !strings.Contains(*d.WindowText, *d.Text) {
			t.Fatalf("%q is not in its window", *d.Text)
		}
		windows[*d.WindowText] = true
	}
	if len(windows) < 2 || len(windows) >= len(drafts) {
		t.Errorf("%d windows of %d passages", len(windows), len(drafts))
	}
	if d := SplitText(enc, "one short note", 128); len(d) != 1 || d[0].WindowText != nil {
		t.Errorf("%+v", d)
	}
}

func TestHeadingWaitsForItsContent(t *testing.T) {
	enc := encoding(t)
	chunks := SplitIntoPassages(enc, "## Observations\n\n### Recent\n\n"+strings.Repeat("The worker retried the batch. ", 40), 64)
	if !strings.HasPrefix(chunks[0], "## Observations\n\n### Recent\n\nThe worker") {
		t.Errorf("%q", chunks[0])
	}
	for _, c := range chunks {
		if enc.Count(c) > 64 {
			t.Errorf("%d tokens", enc.Count(c))
		}
	}
}

func TestTableOfCapitalsIsCut(t *testing.T) {
	enc := encoding(t)
	var rows []string
	for n := range 3000 {
		rows = append(rows, fmt.Sprintf("| TOWN%05d | GA |", n))
	}
	text := strings.Join(rows, "\n")
	passages := SplitIntoPassages(enc, text, 64)
	if strings.Join(passages, "\n") != text {
		t.Error("the passages are not the text")
	}
	for _, p := range passages {
		if enc.Count(p) > 64 {
			t.Errorf("%d tokens", enc.Count(p))
		}
	}
}

func TestRunningHeadersAreStripped(t *testing.T) {
	topics := []string{"Entropy", "Spin", "Lasers", "Relativity", "Chaos"}
	var pages []*string
	for i, topic := range topics {
		s := fmt.Sprintf("Physics for everyone - 2024-2025 %d\n%s explained\n%d", i+1, topic, i+1)
		pages = append(pages, &s)
	}
	got := StripRepeatedLines(append(pages, nil))
	for i, topic := range topics {
		if *got[i] != topic+" explained" {
			t.Errorf("page %d = %q", i+1, *got[i])
		}
	}
	if got[5] != nil {
		t.Errorf("a page without text = %q", *got[5])
	}
}

func TestSentences(t *testing.T) {
	enc := encoding(t)
	text := "Employment rose sharply in 2023 across the EU.\nThe share of tempo-\nrary contracts fell to 12.6% (from 15.9%).\nShort.\nAnother sentence follows with enough words to stand alone."
	want := []string{
		"Employment rose sharply in 2023 across the EU.",
		"The share of temporary contracts fell to 12.6% (from 15.9%).",
		"Short. Another sentence follows with enough words to stand alone.",
	}
	if got := Sentences(enc, text); pretty(got) != pretty(want) {
		t.Errorf("%q", got)
	}
	var labels []string
	for n := range 5000 {
		labels = append(labels, fmt.Sprintf("label%d", n))
	}
	pieces := Sentences(enc, strings.Join(labels, " "))
	if len(pieces) < 2 || strings.Join(pieces, " ") != strings.Join(labels, " ") {
		t.Errorf("%d pieces", len(pieces))
	}
}
