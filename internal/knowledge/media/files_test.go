package media

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"image"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/nkopylov/hindsight-go-port/internal/knowledge/kb"
)

type recorded struct {
	Pixels int
	Bands  bool
	Error  string
	Judged bool
	Query  bool
	Drafts []struct {
		Text  *string
		Embed *string `json:"embed_text"`
		MIME  *string
		Page  *int
		Same  bool
	}
}

func splitFile(path string, r recorded) ([]kb.Draft, error) {
	src := Source{Path: path}
	switch Classify("", path) {
	case KindPDF:
		var out []kb.Draft
		for d, err := range SplitPDF(context.Background(), src, PDFOptions{PagePixels: r.Pixels, MaxPages: 1000, Bands: r.Bands}) {
			if err != nil {
				return out, err
			}
			out = append(out, d)
		}
		return out, nil
	case KindImage:
		return SplitImage(src, MaxMegapixels)
	}
	text, err := ReadText(context.Background(), src, filepath.Base(path))
	return []kb.Draft{{Modality: kb.Text, Text: &text}}, err
}

// difference is the mean and the largest difference of the channels of two pictures.
func difference(got, want []byte) (float64, int, error) {
	a, err := rgbPicture(got)
	if err != nil {
		return 0, 0, err
	}
	b, err := rgbPicture(want)
	if err != nil {
		return 0, 0, err
	}
	if a.Rect.Size() != b.Rect.Size() {
		return 0, 0, fmt.Errorf("size %v, want %v", a.Rect.Size(), b.Rect.Size())
	}
	sum, worst := 0, 0
	for i, v := range a.Pix {
		d := int(v) - int(b.Pix[i])
		d = max(d, -d)
		sum += d
		worst = max(worst, d)
	}
	return float64(sum) / float64(len(a.Pix)/4*3), worst, nil
}

// tolerance is the mean difference a picture may have. The decoders and encoders of JPEG round in their own
// ways, and PDFium draws a font that is not embedded with one of the system, when there is one.
func tolerance(name string) float64 {
	switch {
	case strings.HasSuffix(name, ".judge.jpg"), strings.HasSuffix(name, ".query.jpg"):
		return 1.5
	case strings.Contains(name, ".jpg."), strings.Contains(name, ".jpeg."):
		return 0.1
	case strings.Contains(name, ".pdf."):
		return 4
	}
	return 0
}

// HS_MEDIA_FILES and HS_MEDIA_WANT name other directories, filled by tools/knowledgemedia/record.py.
func TestFilesAsRecorded(t *testing.T) {
	files, want := cmp.Or(os.Getenv("HS_MEDIA_FILES"), "testdata/files"), cmp.Or(os.Getenv("HS_MEDIA_WANT"), "testdata/want")
	entries, err := os.ReadDir(files)
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range entries {
		t.Run(e.Name(), func(t *testing.T) {
			data, err := os.ReadFile(filepath.Join(want, e.Name()+".json"))
			if err != nil {
				t.Fatal(err)
			}
			var r recorded
			if err := json.Unmarshal(data, &r); err != nil {
				t.Fatal(err)
			}
			got, err := splitFile(filepath.Join(files, e.Name()), r)
			if err != nil || r.Error != "" {
				var refused *kb.MediaError
				if (err == nil) != (r.Error == "") || !errors.As(err, &refused) {
					t.Fatalf("err = %v, want %q", err, r.Error)
				}
				t.Logf("got %v\nwant %s", err, r.Error)
				return
			}
			if len(got) != len(r.Drafts) {
				t.Fatalf("%d drafts, want %d", len(got), len(r.Drafts))
			}
			original, err := os.ReadFile(filepath.Join(files, e.Name()))
			if err != nil {
				t.Fatal(err)
			}
			compare := func(name string, data []byte) {
				w, err := os.ReadFile(filepath.Join(want, name))
				if err != nil {
					t.Fatal(err)
				}
				mean, worst, err := difference(data, w)
				if err != nil {
					t.Fatalf("%s: %v", name, err)
				}
				t.Logf("DIFF %s mean %.4f worst %d", name, mean, worst)
				if limit := tolerance(name); mean > limit {
					t.Errorf("%s: mean difference %.4f, want at most %.4f", name, mean, limit)
				}
			}
			for n, w := range r.Drafts {
				d := Clean(got[n])
				if g, w := pretty([]*string{d.Text, d.EmbedText}), pretty([]*string{w.Text, w.Embed}); g != w {
					t.Errorf("draft %d: text\ngot  %s\nwant %s", n, g, w)
				}
				if w.MIME == nil {
					continue
				}
				if d.MIME != *w.MIME || *d.Page != *w.Page || bytes.Equal(d.Data, original) != w.Same {
					t.Fatalf("draft %d: %s, page %d, the file itself: %v; want %s, %d, %v", n, d.MIME, *d.Page,
						bytes.Equal(d.Data, original), *w.MIME, *w.Page, w.Same)
				}
				if !w.Same {
					compare(fmt.Sprintf("%s.%d.png", e.Name(), n), d.Data)
				}
				for b, band := range d.Bands {
					compare(fmt.Sprintf("%s.%d.b%d.png", e.Name(), n, b), band)
				}
			}
			if r.Judged {
				judged, err := JudgePicture(original)
				if err != nil {
					t.Fatal(err)
				}
				compare(e.Name()+".judge.jpg", judged)
				query, err := QueryPicture(original, 400, 1500)
				if err != nil || (query != nil) != r.Query {
					t.Fatalf("a query picture: %v, %v; want %v", query != nil, err, r.Query)
				}
				if r.Query {
					compare(e.Name()+".query.jpg", query)
				}
			}
		})
	}
}

func size(t *testing.T, data []byte) image.Point {
	t.Helper()
	img, err := rgbPicture(data)
	if err != nil {
		t.Fatal(err)
	}
	return img.Rect.Size()
}
